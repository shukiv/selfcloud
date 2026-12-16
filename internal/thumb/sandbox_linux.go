// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"debug/elf"
	"golang.org/x/sys/unix"
	"os"
)

// errNoLandlock is returned when the kernel has no Landlock. The child then runs with no_new_privs and its limits only.
var errNoLandlock = errors.New("landlock is not available")

// LandlockABI returns the Landlock ABI version of the running kernel, or 0 when it has none. It restricts nothing, so
// the server can call it to report what the decoder will run under.
func LandlockABI() int {
	abi, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(abi)
}

// fsRights returns the file-system rights a ruleset of the given ABI can handle. The kernel refuses a bit it does
// not know, so only the bits of this ABI are set. Every handled right is denied, since no rule allows any.
func fsRights(abi int) uint64 {
	r := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		r |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		r |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		r |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return r
}

// landlockAttr is struct landlock_ruleset_attr: the rights handled by the ruleset. From ABI 4 it has the network
// rights too; the size passed to the kernel says whether it is there.
type landlockAttr struct {
	fs     uint64
	net    uint64
	scoped uint64
}

// setNoNewPrivs sets no_new_privs on the calling thread. No exec of a set-id file can then gain privileges, and
// Landlock may be applied. It is a refusal when it fails: the child does not decode without it.
func setNoNewPrivs() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	return nil
}

func setDumpable(dumpable bool) error {
	value := uintptr(0)
	if dumpable {
		value = 1
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, value, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_DUMPABLE): %w", err)
	}
	return nil
}

func isNamespaceStartError(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EUSERS)
}

// restrictFiles applies a Landlock ruleset to the calling thread: it handles every file-system right and, from ABI 4,
// the TCP bind and connect rights, and it has no rule. Afterwards the thread can open no file and connect to no
// address. It returns the ABI applied, or errNoLandlock when the kernel has none. Descriptors already open keep
// working: Landlock checks a path when it is opened, so this runs after the input and output descriptors are open.
func restrictFiles() (int, error) {
	abi := LandlockABI()
	if abi == 0 {
		return 0, errNoLandlock
	}
	attr := landlockAttr{fs: fsRights(abi)}
	size := uintptr(8)
	if abi >= 4 {
		attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		size = 16
	}
	if abi >= 6 {
		attr.scoped = unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
		size = 24
	}
	fd, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return 0, fmt.Errorf("landlock ruleset: %w", errno)
	}
	defer syscall.Close(int(fd))
	if _, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return 0, fmt.Errorf("landlock restrict: %w", errno)
	}
	return abi, nil
}

// restrictVideoFiles grants execute access to each exact codec and trampoline file, plus the dynamic loader files needed by them.
func restrictVideoFiles(binaries ...string) (int, error) {
	abi := LandlockABI()
	if abi == 0 {
		return 0, errNoLandlock
	}
	attr := landlockAttr{fs: fsRights(abi)}
	size := uintptr(8)
	if abi >= 4 {
		attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		size = 16
	}
	if abi >= 6 {
		attr.scoped = unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
		size = 24
	}
	fd, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return 0, fmt.Errorf("landlock ruleset: %w", errno)
	}
	defer syscall.Close(int(fd))
	read := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	for _, binary := range binaries {
		if binary == "" {
			return 0, errors.New("empty video binary path")
		}
		f, err := os.Open(binary)
		if err != nil {
			return 0, fmt.Errorf("open video binary: %w", err)
		}
		rights := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_EXECUTE)
		if err := addPathRule(int(fd), int(f.Fd()), rights); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	dynamic := false
	for _, binary := range binaries {
		if f, err := elf.Open(binary); err == nil {
			libs, _ := f.ImportedLibraries()
			dynamic = dynamic || len(libs) > 0
			for _, p := range f.Progs {
				if p.Type == elf.PT_INTERP {
					dynamic = true
					break
				}
			}
			f.Close()
		}
	}
	loaderPaths := []string{}
	loaders := []string{}
	if dynamic {
		loaderPaths = []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64"}
	}
	for _, binary := range binaries {
		f, err := elf.Open(binary)
		if err != nil {
			continue
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				if data, err := io.ReadAll(p.Open()); err == nil {
					loader := strings.TrimRight(string(data), "\x00")
					if loader != "" {
						loaders = append(loaders, loader)
					}
				}
			}
		}
		f.Close()
	}
	for _, loader := range loaders {
		// The kernel executes PT_INTERP before the binary entry point. Allow that exact loader to execute;
		// its containing directories and all other shared libraries remain read-only.
		resolved, err := filepath.EvalSymlinks(loader)
		if err != nil {
			resolved = loader
		}
		f, err := os.Open(resolved)
		if err != nil {
			return 0, fmt.Errorf("open dynamic loader: %w", err)
		}
		if err := addPathRule(int(fd), int(f.Fd()), unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_EXECUTE); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	for _, p := range loaderPaths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return 0, fmt.Errorf("open loader path: %w", err)
		}
		if err := addPathRule(int(fd), int(f.Fd()), read); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	if dynamic {
		if f, err := os.Open("/etc/ld.so.cache"); err == nil {
			if err := addPathRule(int(fd), int(f.Fd()), unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil {
				f.Close()
				return 0, err
			}
			f.Close()
		}
	}
	if _, _, errno = syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return 0, fmt.Errorf("landlock restrict: %w", errno)
	}
	return abi, nil
}

func addPathRule(ruleset, pathfd int, rights uint64) error {
	rule := landlockPathBeneath{allowed: rights, parent: int32(pathfd)}
	if _, _, errno := syscall.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("landlock path rule: %w", errno)
	}
	runtime.KeepAlive(&rule)
	return nil
}

type landlockPathBeneath struct {
	allowed uint64
	parent  int32
	_       uint32
}

func lowerNice() error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, 10); err != nil {
		return fmt.Errorf("nice: %w", err)
	}
	return nil
}

func lowerMediaPriority() error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, 19); err != nil {
		return fmt.Errorf("set media nice value: %w", err)
	}
	const ioprioClassIdle = 3
	priority := uintptr(ioprioClassIdle << 13)
	if _, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, 1, 0, priority); errno != 0 {
		return fmt.Errorf("set media I/O priority: %w", errno)
	}
	nice, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err != nil {
		return fmt.Errorf("read media nice value: %w", err)
	}
	if nice != 1 { // Linux getpriority returns 20 minus the process's nice value.
		return fmt.Errorf("media nice value is %d, want 19", 20-nice)
	}
	got, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, 1, 0, 0)
	if errno != 0 {
		return fmt.Errorf("read media I/O priority: %w", errno)
	}
	if got != priority {
		return fmt.Errorf("media I/O priority is %d, want %d", got, priority)
	}
	return nil
}

// Landlock before ABI 3 cannot deny truncate by path, before ABI 4 cannot deny TCP, and never covers UDP; this filter closes those gaps for a compromised decoder.
func videoSeccompProgram(arch uint32) []unix.SockFilter {
	program := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: arch},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
	}
	if runtime.GOARCH == "amd64" {
		program = append(program,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jf: 1, K: 0x40000000},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		)
	}
	program = append(program, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: unix.SYS_OPENAT2}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)})
	program = append(program, openSyscallFilters()...)
	for _, nr := range []uint32{
		unix.SYS_TRUNCATE, unix.SYS_FTRUNCATE, unix.SYS_SOCKET, unix.SYS_SOCKETPAIR,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
		unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD,
		unix.SYS_PROCESS_MADVISE, unix.SYS_KCMP, unix.SYS_SETSID, unix.SYS_SETPGID,
	} {
		program = append(program,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: nr},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		)
	}
	program = append(program, openFlagsFilter(unix.SYS_OPENAT, 32)...)
	return append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
}

func openFlagsFilter(number uint32, offset uint32) []unix.SockFilter {
	return []unix.SockFilter{
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 5, K: number},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: offset},
		{Code: unix.BPF_ALU | unix.BPF_AND | unix.BPF_K, K: unix.O_TRUNC},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: 0},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
	}
}

func installVideoSeccomp() error {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return fmt.Errorf("seccomp filter has no audit architecture for %s", runtime.GOARCH)
	}
	filters := videoSeccompProgram(arch)
	program := unix.SockFprog{Len: uint16(len(filters)), Filter: &filters[0]}
	r1, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(&filters)
	runtime.KeepAlive(&program)
	if errno != 0 {
		return fmt.Errorf("install seccomp filter: %w", errno)
	}
	if r1 != 0 {
		return fmt.Errorf("install seccomp filter: thread %d could not be synchronized", r1)
	}
	return nil
}

func videoChildAttr(netns bool) *syscall.SysProcAttr {
	// Do not set Setpgid, Setsid or Foreground here: the Go child forks the codec after filtering, and the codec must
	// stay in the job's group so the parent can kill the whole job.
	a := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if netns {
		a.Cloneflags = unix.CLONE_NEWUSER | unix.CLONE_NEWNET
	}
	return a
}

// closeVideoFDsOnExec keeps descriptors inherited by the server out of ffprobe and ffmpeg. Their only inherited input
// is fd 0; no server-side file or socket may reach either parser.
func closeVideoFDsOnExec() error {
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); errors.Is(err, unix.ENOSYS) {
		for fd := 3; fd <= 1023; fd++ {
			unix.CloseOnExec(fd)
		}
		return nil
	} else if err != nil {
		return fmt.Errorf("close inherited descriptors: %w", err)
	}
	return nil
}

func auditArch() uint32 {
	if runtime.GOARCH == "amd64" {
		return unix.AUDIT_ARCH_X86_64
	}
	if runtime.GOARCH == "arm64" {
		return unix.AUDIT_ARCH_AARCH64
	}
	return 0
}

// trampolineSeccompProgram restricts process-control syscalls to this process. The inherited filter remains stacked.
func trampolineSeccompProgram(arch uint32) ([]unix.SockFilter, error) {
	if arch == 0 {
		return nil, syscall.ENOTSUP
	}
	const deny = uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	program := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: arch},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
	}
	if runtime.GOARCH == "amd64" {
		program = append(program,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jf: 1, K: 0x40000000},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny})
	}
	type check struct {
		arg    uint32
		values []uint32
	}
	type rule struct {
		nr        uint32
		checks    []check
		forbidden bool
	}
	pidOnly := func(nr uint32, arg uint32, values ...uint32) rule {
		return rule{nr: nr, checks: []check{{arg: arg, values: values}}}
	}
	pidBoth := func(nr uint32, a uint32, av []uint32, b uint32, bv []uint32) rule {
		return rule{nr: nr, checks: []check{{a, av}, {b, bv}}}
	}
	p := uint32(syscall.Getpid())
	own := []uint32{p}
	self := []uint32{0, p}
	rules := []rule{
		pidOnly(unix.SYS_KILL, 0, own...), pidOnly(unix.SYS_RT_SIGQUEUEINFO, 0, own...),
		pidOnly(unix.SYS_TGKILL, 0, own...), pidOnly(unix.SYS_RT_TGSIGQUEUEINFO, 0, own...), pidOnly(unix.SYS_TKILL, 0, own...),
		{nr: unix.SYS_PIDFD_OPEN, forbidden: true}, {nr: unix.SYS_PIDFD_SEND_SIGNAL, forbidden: true},
		pidOnly(unix.SYS_PRLIMIT64, 0, self...),
		pidBoth(unix.SYS_SETPRIORITY, 0, []uint32{uint32(unix.PRIO_PROCESS)}, 1, self),
		pidOnly(unix.SYS_SCHED_SETAFFINITY, 0, self...), pidOnly(unix.SYS_SCHED_SETSCHEDULER, 0, self...),
		pidOnly(unix.SYS_SCHED_SETPARAM, 0, self...), pidOnly(unix.SYS_SCHED_SETATTR, 0, self...),
		pidBoth(unix.SYS_IOPRIO_SET, 0, []uint32{1}, 1, self),
	}
	for _, r := range rules {
		start := len(program)
		program = append(program, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: r.nr})
		if r.forbidden {
			program[start].Jf = 1
			program = append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny})
			continue
		}
		checksStart := len(program)
		checkStarts := make([]int, len(r.checks))
		for ci, c := range r.checks {
			checkStarts[ci] = len(program)
			offset := uint32(16 + c.arg*8)
			program = append(program,
				unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: offset + 4},
				unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: 0},
				unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: offset},
			)
			for _, value := range c.values {
				program = append(program, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: value})
			}
		}
		allow := len(program)
		program = append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
		bad := len(program)
		program = append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny})
		// Patch dispatch to skip this entire block; each high/low check either proceeds, skips an alternative,
		// or lands on the allow/deny return at the end.
		program[start].Jf = uint8(len(program) - start - 1)
		idx := checksStart
		for ci, c := range r.checks {
			high := idx + 1
			program[high].Jf = uint8(bad - high - 1)
			idx += 3
			success := allow
			if ci+1 < len(checkStarts) {
				success = checkStarts[ci+1]
			}
			for i := range c.values {
				cmp := idx
				program[cmp].Jt = uint8(success - cmp - 1)
				if i+1 < len(c.values) {
					program[cmp].Jf = 0
					idx++
				} else {
					program[cmp].Jf = uint8(bad - cmp - 1)
					idx++
				}
			}
		}
	}
	fcntlStart := len(program)
	program = append(program,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_FCNTL},
		unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 24},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.F_SETOWN},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.F_SETSIG},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.F_SETOWN_EX},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny},
	)
	program[fcntlStart].Jf = 6
	program[fcntlStart+2].Jt = 3
	program[fcntlStart+3].Jt = 2
	program[fcntlStart+4].Jt = 1

	for _, nr := range trampolineForkVforkSyscalls() {
		start := len(program)
		program = append(program,
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: nr},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny},
		)
		program[start].Jf = 1
	}
	cloneStart := len(program)
	program = append(program,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_CLONE},
		unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: unix.CLONE_THREAD},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	)
	program[cloneStart].Jf = 4
	program[cloneStart+2].Jt = 1
	clone3Start := len(program)
	program = append(program,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_CLONE3},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS))},
	)
	program[clone3Start].Jf = 1
	program = append(program, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	return program, nil
}
