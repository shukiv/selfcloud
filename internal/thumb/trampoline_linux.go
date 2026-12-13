// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

var trampolineReadyByte = byte('x')
var trampolineExecErrorByte = byte('e')

// Trampoline sets the codec's final limits and process filter, then replaces itself with the codec.
func Trampoline(args []string) int {
	if len(args) < 4 || !strings.HasPrefix(args[0], "-as=") || !strings.HasPrefix(args[1], "-ready-fd=") || args[2] != "--" {
		return 126
	}
	capBytes, err := strconv.ParseInt(strings.TrimPrefix(args[0], "-as="), 10, 64)
	if err != nil || capBytes <= 0 {
		return 126
	}
	readyFD, err := strconv.Atoi(strings.TrimPrefix(args[1], "-ready-fd="))
	if err != nil || readyFD != 3 {
		return 126
	}
	codec := args[3]
	if !filepath.IsAbs(codec) {
		return 126
	}
	st, err := os.Stat(codec)
	if err != nil || !st.Mode().IsRegular() {
		return 126
	}
	argv := append([]string(nil), args[3:]...)
	// Build every Go allocation before lowering RLIMIT_AS; new allocations may exceed the cap.
	argvBytes, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return 126
	}
	envpBytes, err := syscall.SlicePtrFromStrings([]string{})
	if err != nil {
		return 126
	}
	codecBytes, err := syscall.BytePtrFromString(codec)
	if err != nil {
		return 126
	}
	filters, err := trampolineSeccompProgram(auditArch())
	if err != nil {
		return 126
	}
	prog := unix.SockFprog{Len: uint16(len(filters)), Filter: &filters[0]}
	limit := unix.Rlimit{Cur: uint64(capBytes), Max: uint64(capBytes)}
	// The ready pipe (3) and every descriptor above it close at exec: the codec gets 0-2 and nothing else, even when
	// the process that started the trampoline holds a descriptor it inherited without close-on-exec.
	if err := closeVideoFDsOnExec(); err != nil {
		return 126
	}

	// Run pending finalizers while the address space is unrestricted.
	runtime.GC()
	runtime.GC()
	runtime.LockOSThread()
	// Keep all other goroutines off the only P between lowering RLIMIT_AS and execve.
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	_, _, errno := syscall.RawSyscall6(unix.SYS_PRLIMIT64, 0, unix.RLIMIT_AS, uintptr(unsafe.Pointer(&limit)), 0, 0, 0)
	if errno != 0 {
		_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 126, 0, 0)
		for {
		}
	}
	_, _, errno = syscall.RawSyscall6(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0)
	if errno != 0 {
		_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 126, 0, 0)
		for {
		}
	}
	_, _, errno = syscall.RawSyscall6(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&prog)), 0, 0, 0)
	if errno != 0 {
		_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 126, 0, 0)
		for {
		}
	}
	written, _, errno := syscall.RawSyscall(unix.SYS_WRITE, 3, uintptr(unsafe.Pointer(&trampolineReadyByte)), 1)
	if errno != 0 || written != 1 {
		_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 126, 0, 0)
		for {
		}
	}
	_, _, errno = syscall.RawSyscall6(unix.SYS_EXECVE, uintptr(unsafe.Pointer(codecBytes)), uintptr(unsafe.Pointer(&argvBytes[0])), uintptr(unsafe.Pointer(&envpBytes[0])), 0, 0, 0)
	if errno != 0 {
		_, _, _ = syscall.RawSyscall(unix.SYS_WRITE, 3, uintptr(unsafe.Pointer(&trampolineExecErrorByte)), 1)
	}
	_, _, _ = syscall.RawSyscall(unix.SYS_EXIT_GROUP, 126, 0, 0)
	for {
	}
}
