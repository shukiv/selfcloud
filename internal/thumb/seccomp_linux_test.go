// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func seccompTestHelper() int {
	dir := os.Getenv("VTH_TMPDIR")
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		return 1
	}
	fd, err := unix.Open(path, unix.O_RDWR, 0)
	if err != nil {
		return 2
	}
	defer unix.Close(fd)
	if err := setNoNewPrivs(); err != nil {
		return 3
	}
	if err := installVideoSeccomp(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 4
	}
	check := func(name string, err error, want error) bool {
		if !errors.Is(err, want) {
			fmt.Fprintf(os.Stderr, "%s error = %v, want %v\n", name, err, want)
			return false
		}
		fmt.Fprintf(os.Stdout, "%s=denied\n", name)
		return true
	}
	if !check("truncate", unix.Truncate(path, 0), unix.EPERM) {
		return 5
	}
	if !check("ftruncate", unix.Ftruncate(fd, 0), unix.EPERM) {
		return 6
	}
	if !check("open-trunc", openWithTrunc(path), unix.EPERM) {
		return 7
	}
	if !check("openat-trunc", openatWithTrunc(path), unix.EPERM) {
		return 8
	}
	if runtime.GOARCH == "amd64" && !check("creat", checkCreat(path), unix.EPERM) {
		return 9
	}
	if !check("openat2", checkOpenat2(), unix.ENOSYS) {
		return 10
	}
	if !check("socket-inet", socketErr(unix.AF_INET, unix.SOCK_DGRAM), unix.EPERM) {
		return 11
	}
	if !check("socket-unix", socketErr(unix.AF_UNIX, unix.SOCK_STREAM), unix.EPERM) {
		return 12
	}
	if !check("socketpair", socketpairErr(), unix.EPERM) {
		return 13
	}
	if !check("io-uring", ioUringErr(), unix.EPERM) {
		return 14
	}
	if !check("ptrace", ptraceErr(), unix.EPERM) {
		return 26
	}
	if !check("process-vm-readv", processVMReadvErr(), unix.EPERM) {
		return 27
	}
	if !check("process-vm-writev", processVMWritevErr(), unix.EPERM) {
		return 28
	}
	if !check("pidfd-getfd", syscallErr3(unix.SYS_PIDFD_GETFD, 0, 0, 0), unix.EPERM) {
		return 29
	}
	if !check("process-madvise", syscallErr3(unix.SYS_PROCESS_MADVISE, 0, 0, 0), unix.EPERM) {
		return 30
	}
	if !check("kcmp", kcmpErr(), unix.EPERM) {
		return 31
	}
	if !check("setsid", setsidErr(), unix.EPERM) {
		return 32
	}
	if !check("setpgid", setpgidErr(), unix.EPERM) {
		return 33
	}
	if _, err := unix.Seek(fd, 0, 0); err != nil {
		return 15
	}
	if err := openPlain(path); err != nil {
		return 24
	}
	plainAtFD, err := unix.Openat(unix.AT_FDCWD, path, unix.O_RDONLY, 0)
	if err != nil {
		return 25
	}
	_ = unix.Close(plainAtFD)
	if _, err := unix.Write(fd, []byte("keep")); err != nil {
		return 16
	}
	if _, err := unix.Seek(fd, 0, 0); err != nil {
		return 17
	}
	buf := make([]byte, 4)
	if _, err := unix.Read(fd, buf); err != nil || string(buf) != "keep" {
		return 18
	}
	newPath := filepath.Join(dir, "new.txt")
	newFD, err := unix.Open(newPath, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0o600)
	if err != nil {
		return 19
	}
	_, err = unix.Write(newFD, []byte("new"))
	_ = unix.Close(newFD)
	if err != nil {
		return 20
	}
	pipe := [2]int{}
	if err := unix.Pipe2(pipe[:], 0); err != nil {
		return 21
	}
	defer unix.Close(pipe[0])
	defer unix.Close(pipe[1])
	if _, err := unix.Write(pipe[1], []byte("p")); err != nil {
		return 22
	}
	b := make([]byte, 1)
	if _, err := unix.Read(pipe[0], b); err != nil || string(b) != "p" {
		return 23
	}
	fmt.Fprintln(os.Stdout, "read-write-open-pipe=allowed")
	return 0
}

func socketErr(domain, typ int) error {
	fd, err := unix.Socket(domain, typ, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}

func openatWithTrunc(path string) error {
	fd, err := unix.Openat(unix.AT_FDCWD, path, unix.O_WRONLY|unix.O_TRUNC, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}

func socketpairErr() error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
	}
	return err
}
func ioUringErr() error {
	_, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
func checkOpenat2() error {
	_, _, errno := unix.Syscall6(unix.SYS_OPENAT2, ^uintptr(0), 0, 0, 0, 0, 0)
	return errno
}

func syscallErr3(number, a, b, c uintptr) error {
	r1, _, errno := unix.Syscall(number, a, b, c)
	_ = r1
	if errno != 0 {
		return errno
	}
	return nil
}

func kcmpErr() error {
	_, _, errno := unix.Syscall6(unix.SYS_KCMP, uintptr(os.Getpid()), uintptr(os.Getpid()), 0, 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func setsidErr() error {
	_, err := unix.Setsid()
	return err
}

func setpgidErr() error { return unix.Setpgid(0, 0) }

func ptraceErr() error {
	_, _, errno := unix.Syscall(unix.SYS_PTRACE, unix.PTRACE_TRACEME, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func processVMReadvErr() error {
	local := []byte{0}
	localIov := []unix.Iovec{{Base: &local[0], Len: 1}}
	remoteIov := []unix.RemoteIovec{{Base: uintptr(unsafe.Pointer(&local[0])), Len: 1}}
	_, err := unix.ProcessVMReadv(os.Getpid(), localIov, remoteIov, 0)
	return err
}

func processVMWritevErr() error {
	local := []byte{0}
	localIov := []unix.Iovec{{Base: &local[0], Len: 1}}
	remoteIov := []unix.RemoteIovec{{Base: uintptr(unsafe.Pointer(&local[0])), Len: 1}}
	_, err := unix.ProcessVMWritev(os.Getpid(), localIov, remoteIov, 0)
	return err
}

func TestVideoSeccompFilterBlocksDangerousSyscalls(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("SKIP: no seccomp audit architecture for %s", runtime.GOARCH)
	}
	cmd := exec.Command(os.Args[0], "seccomp-probe")
	cmd.Env = []string{"VTH_TMPDIR=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("seccomp helper: %v, output %s", err, out)
	}
	names := []string{"truncate", "ftruncate", "open-trunc", "openat-trunc", "openat2", "socket-inet", "socket-unix", "socketpair", "io-uring", "ptrace", "process-vm-readv", "process-vm-writev", "pidfd-getfd", "process-madvise", "kcmp", "setsid", "setpgid", "read-write-open-pipe=allowed"}
	if runtime.GOARCH == "amd64" {
		names = append(names, "creat")
	}
	for _, name := range names {
		if !strings.Contains(string(out), name) {
			t.Errorf("filter helper output misses %q: %s", name, out)
		}
	}
	data, err := os.ReadFile(filepath.Join(cmd.Env[0][len("VTH_TMPDIR="):], "keep.txt"))
	if err != nil || string(data) != "keep" {
		t.Errorf("truncation changed file: %q, %v", data, err)
	}
}

func TestVideoDumpableBlocksProcessMemoryAccess(t *testing.T) {
	if LandlockABI() == 0 {
		t.Skip("SKIP: Landlock is unavailable")
	}
	for _, mode := range []string{"dumpable-only", "full", "netns"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "video-memory-parent")
			cmd.Env = []string{"VTH_MEM_MODE=" + mode}
			var output strings.Builder
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Run(); err != nil {
				if mode == "netns" && strings.Contains(output.String(), "libc.so.6: cannot open shared object file: Operation not permitted") {
					t.Skipf("SKIP: namespace helper's dynamic loader was denied: %s", output.String())
				}
				if mode == "netns" && hostRefusesNamespaces() {
					t.Skipf("SKIP: host refused user/network namespaces: %s", output.String())
				}
				t.Fatalf("memory-protection helper: %v; output %s", err, output.String())
			}
			if !strings.Contains(output.String(), "pid=EPERM tid=EPERM") {
				t.Fatalf("memory-protection output = %q", output.String())
			}
		})
	}
}

var memoryProbeByte byte = 0x5a

func videoMemoryParentHelper() int {
	runtime.LockOSThread()
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 40
	}
	mode := os.Getenv("VTH_MEM_MODE")
	netns := mode == "netns"
	if mode == "dumpable-only" {
		if err := setNoNewPrivs(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 41
		}
		if err := closeVideoFDsOnExec(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 42
		}
		if _, err := restrictVideoFiles(exe); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 43
		}
		if err := setDumpable(false); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 44
		}
	} else {
		limits := Limits{Size: 32, MaxPixels: 4096, MemoryBytes: 1 << 60, CPUSeconds: 30}
		if err := hardenMode(limits, ModeVideo, netns, exe); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 45
		}
	}
	if !netns {
		dumpable, _, errno := unix.RawSyscall6(unix.SYS_PRCTL, unix.PR_GET_DUMPABLE, 0, 0, 0, 0, 0)
		if errno != 0 || dumpable != 0 {
			fmt.Fprintf(os.Stderr, "PR_GET_DUMPABLE=%d errno=%v\n", dumpable, errno)
			return 46
		}
	}
	pid, tid := os.Getpid(), unix.Gettid()
	addr := uintptr(unsafe.Pointer(&memoryProbeByte))
	cmd := exec.Command(exe, "video-memory-child")
	cmd.Env = []string{"VTH_MEM_PID=" + strconv.Itoa(pid), "VTH_MEM_TID=" + strconv.Itoa(tid), "VTH_MEM_ADDR=" + strconv.FormatUint(uint64(addr), 10)}
	cmd.Stdin = os.Stdin
	cmd.SysProcAttr = videoChildAttr(netns)
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err, output.String())
		return 47
	}
	fmt.Fprint(os.Stdout, output.String())
	return 0
}

func videoMemoryChildHelper() int {
	pid, _ := strconv.Atoi(os.Getenv("VTH_MEM_PID"))
	tid, _ := strconv.Atoi(os.Getenv("VTH_MEM_TID"))
	addr, _ := strconv.ParseUint(os.Getenv("VTH_MEM_ADDR"), 10, 64)
	for _, target := range []int{pid, tid} {
		local := []byte{0}
		localIov := []unix.Iovec{{Base: &local[0], Len: 1}}
		remoteIov := []unix.RemoteIovec{{Base: uintptr(addr), Len: 1}}
		_, err := unix.ProcessVMReadv(target, localIov, remoteIov, 0)
		if !errors.Is(err, unix.EPERM) {
			fmt.Fprintf(os.Stderr, "process_vm_readv target %d error = %v, want EPERM\n", target, err)
			return 48
		}
	}
	fmt.Fprintln(os.Stdout, "pid=EPERM tid=EPERM")
	return 0
}

func videoSeccompChildHelper() int {
	if _, err := unix.Setsid(); !errors.Is(err, unix.EPERM) {
		fmt.Fprintf(os.Stderr, "setsid error = %v, want EPERM\n", err)
		return 49
	}
	fmt.Fprintln(os.Stdout, "setsid=EPERM")
	time.Sleep(100 * time.Millisecond)
	return 0
}

func TestVideoSeccompProgramStartsWithArchCheck(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("SKIP: no seccomp audit architecture for %s", runtime.GOARCH)
	}
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	wantLen := 53
	if runtime.GOARCH == "arm64" {
		arch, wantLen = unix.AUDIT_ARCH_AARCH64, 44
	}
	program := videoSeccompProgram(arch)
	if len(program) != wantLen {
		t.Fatalf("BPF instruction count = %d, want %d", len(program), wantLen)
	}
	if program[0].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || program[0].K != 4 || program[1].K != arch || program[2].K != unix.SECCOMP_RET_KILL_PROCESS {
		t.Fatalf("BPF program does not check architecture first: %#v", program[:3])
	}
}
