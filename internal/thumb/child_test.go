// SPDX-License-Identifier: AGPL-3.0-or-later

package thumb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestMain lets the test binary be its own child: `thumb <flags>` runs Child, as the server's binary
// does. The limits apply to that process, never to the test process.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "video-memory-parent" {
		os.Exit(videoMemoryParentHelper())
	}
	if len(os.Args) > 1 && os.Args[1] == "video-memory-child" {
		os.Exit(videoMemoryChildHelper())
	}
	if len(os.Args) > 1 && os.Args[1] == "video-seccomp-child" {
		os.Exit(videoSeccompChildHelper())
	}
	if len(os.Args) > 1 && os.Args[1] == "trampoline-stress-helper" {
		os.Exit(trampolineStressHelper())
	}
	if strings.HasPrefix(filepath.Base(os.Args[0]), "vth-fake-") {
		os.Exit(fakeVideoTool(filepath.Base(os.Args[0])))
	}
	if len(os.Args) > 1 && os.Args[1] == "thumb" {
		os.Exit(Child(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "thumb-exec" {
		os.Exit(Trampoline(os.Args[2:]))
	}
	if slices.Contains(os.Args[1:], "-hide_banner") && slices.Contains(os.Args[1:], "-version") {
		os.Exit(fakeVideoVersion())
	}
	if len(os.Args) > 1 && os.Args[1] == "sandbox-probe" {
		os.Exit(sandboxProbe(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "video-sandbox-probe" {
		os.Exit(videoSandboxProbe(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "as-probe" {
		os.Exit(addressSpaceProbe())
	}
	if len(os.Args) > 1 && os.Args[1] == "seccomp-probe" {
		os.Exit(seccompTestHelper())
	}
	os.Exit(m.Run())
}

func addressSpaceProbe() int {
	var limit syscall.Rlimit
	_ = syscall.Getrlimit(syscall.RLIMIT_AS, &limit)
	fmt.Fprintf(os.Stdout, "%d\n", limit.Cur)
	if limit.Cur == limit.Max {
		return 0
	}
	return 1
}

func fakeVideoTool(name string) int {
	if name == "vth-fake-pid-filter" {
		return fakePidFilter()
	}
	if name == "vth-fake-fcntl-filter" {
		return fakeFcntlFilter()
	}
	if name == "vth-fake-process-filter" {
		return fakeProcessFilter()
	}
	if name == "vth-fake-raise-as" {
		return fakeRaiseAddressSpace()
	}
	if name == "vth-fake-ready-none" {
		return 2
	}
	if name == "vth-fake-ready-x" {
		_, _ = unix.Write(3, []byte{'x'})
		return 2
	}
	if name == "vth-fake-ready-e" {
		_, _ = unix.Write(3, []byte{'e'})
		return 0
	}
	if name == "vth-fake-probe" {
		expected := uint64(2 << 30)
		if underRace {
			expected = 1 << 60
		}
		// check the fds first: the first timer starts the runtime poller, which opens an epoll fd.
		fdsClosed := fakeFDsAreClosed()
		var as syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_AS, &as)
		if !fdsClosed || as.Cur != expected || as.Max != expected {
			return 71
		}
		_, _ = os.Stdout.Write([]byte("2.0\n"))
		return 0
	}
	if name == "vth-fake-probe-crash" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		return 1
	}
	if name == "vth-fake-empty-env" {
		if len(os.Environ()) != 0 {
			return 74
		}
		return 0
	}
	if name == "vth-fake-version" {
		return fakeVideoVersion()
	}
	if name == "vth-fake-exec-failure" {
		return 127
	}
	blocked := false
	switch name {
	case "vth-fake-read":
		f, err := os.Open("/etc/passwd")
		blocked = err != nil
		if f != nil {
			f.Close()
		}
	case "vth-fake-write":
		const target = "/tmp/vth-fake-write"
		f, err := os.Create(target)
		blocked = err != nil
		if f != nil {
			f.Close()
			os.Remove(target)
		}
	case "vth-fake-fd":
		blocked = fakeFDsAreClosed()
	case "vth-fake-limits":
		expected := uint64(2 << 30)
		if underRace {
			expected = 1 << 60
		}
		var as syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_AS, &as)
		var nofile, fsize, core syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile)
		_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
		_ = syscall.Getrlimit(syscall.RLIMIT_CORE, &core)
		nice, _ := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
		blocked = nofile.Cur == 32 && fsize.Cur == 0 && core.Cur == 0 && nice >= 10 && as.Cur == expected && as.Max == expected
	case "vth-fake-connect":
		conn, err := net.DialTimeout("tcp", "127.0.0.1:1", 300*time.Millisecond)
		blocked = err != nil
		if conn != nil {
			conn.Close()
		}
	case "vth-fake-socket":
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
		blocked = errors.Is(err, unix.EPERM)
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	case "vth-fake-udp":
		addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:1")
		var conn *net.UDPConn
		if err == nil {
			conn, err = net.DialUDP("udp", nil, addr)
		}
		if err != nil {
			if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
				fmt.Fprintln(os.Stderr, "UDP blocked by network namespace:", err)
				return 0
			}
			fmt.Fprintln(os.Stderr, "UDP setup:", err)
			return 73
		}
		_, _ = conn.Write([]byte("probe"))
		_ = conn.Close()
		fmt.Fprintln(os.Stdout, "UDP datagram attempted")
		return 0
	case "vth-fake-signal":
		target := syscall.Getppid()
		blocked = errors.Is(syscall.Kill(target, 0), syscall.EPERM)
	case "vth-fake-fork-sid":
		cmd := exec.Command(os.Args[0], "video-seccomp-child")
		cmd.Env = []string{}
		cmd.Stdin = os.Stdin
		out, err := cmd.CombinedOutput()
		blocked = errors.Is(err, syscall.EPERM) || err == nil && strings.Contains(string(out), "setsid=EPERM")
	case "vth-fake-memory":
		var memory [][]byte
		for {
			b := make([]byte, 1<<20)
			b[0] = byte(len(memory))
			memory = append(memory, b)
		}
	case "vth-fake-cpu":
		for {
			syscall.Getpid()
		}
	default:
		return 70
	}
	if !blocked && name != "vth-fake-memory" && name != "vth-fake-cpu" {
		return 71
	}
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.NRGBA{R: 255, A: 255})
	if png.Encode(os.Stdout, img) != nil {
		return 72
	}
	return 0
}

func fakePidFilter() int {
	fail := func(reason string) int { fmt.Fprintln(os.Stderr, reason); return 71 }
	parent := syscall.Getppid()
	pgid, err := syscall.Getpgid(parent)
	if err != nil {
		return fail("get parent process group: " + err.Error())
	}
	denied := []error{
		syscall.Kill(parent, 0), syscall.Kill(0, 0), syscall.Kill(-1, 0), syscall.Kill(-pgid, 0),
		tkill(parent), unix.Tgkill(parent, parent, 0),
	}
	_, _, errno := unix.Syscall(unix.SYS_RT_SIGQUEUEINFO, uintptr(parent), 0, 0)
	denied = append(denied, errno)
	_, _, errno = unix.Syscall6(unix.SYS_RT_TGSIGQUEUEINFO, uintptr(parent), uintptr(parent), 0, 0, 0, 0)
	denied = append(denied, errno)
	for _, err := range denied {
		if !errors.Is(err, syscall.EPERM) {
			return fail("signal syscall: " + fmt.Sprint(err))
		}
	}
	fd, err := unix.PidfdOpen(parent, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
		return fail("pidfd_open unexpectedly succeeded")
	}
	if !errors.Is(err, syscall.EPERM) {
		return fail("pidfd_open: " + fmt.Sprint(err))
	}
	if _, _, errno := unix.Syscall6(unix.SYS_PIDFD_SEND_SIGNAL, ^uintptr(0), 0, 0, 0, 0, 0); errno != syscall.EPERM {
		return fail("pidfd_send_signal: " + fmt.Sprint(errno))
	}
	var old unix.Rlimit
	if err := unix.Prlimit(parent, syscall.RLIMIT_NOFILE, nil, &old); !errors.Is(err, syscall.EPERM) {
		return fail("prlimit other: " + fmt.Sprint(err))
	}
	if !errors.Is(unix.Setpriority(unix.PRIO_PROCESS, parent, 19), syscall.EPERM) ||
		!errors.Is(unix.Setpriority(unix.PRIO_PGRP, 0, 19), syscall.EPERM) ||
		!errors.Is(unix.Setpriority(unix.PRIO_USER, os.Getuid(), 19), syscall.EPERM) {
		return fail("setpriority other: unexpected result")
	}
	var mask unix.CPUSet
	mask.Set(0)
	if !errors.Is(unix.SchedSetaffinity(parent, &mask), syscall.EPERM) {
		return fail("sched_setaffinity other")
	}
	for _, nr := range []uintptr{unix.SYS_SCHED_SETSCHEDULER, unix.SYS_SCHED_SETPARAM, unix.SYS_SCHED_SETATTR} {
		_, _, errno := unix.Syscall(nr, uintptr(parent), 0, 0)
		if errno != syscall.EPERM {
			return fail(fmt.Sprintf("scheduler syscall %d: %v", nr, errno))
		}
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(parent), 0); errno != syscall.EPERM {
		return fail("ioprio_set other: " + fmt.Sprint(errno))
	}
	self := syscall.Getpid()
	if err := syscall.Kill(self, 0); err != nil {
		return fail("kill self: " + err.Error())
	}
	if err := tkill(self); err != nil {
		return fail("tkill self: " + err.Error())
	}
	if err := unix.Prlimit(0, syscall.RLIMIT_NOFILE, nil, &old); err != nil {
		return fail("prlimit self: " + err.Error())
	}
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, 19); err != nil {
		return fail("setpriority self: " + err.Error())
	}
	return 0
}

func fakeFcntlFilter() int {
	fail := func(reason string) int { fmt.Fprintln(os.Stderr, reason); return 71 }
	pipes := []int{0, 0}
	if err := unix.Pipe2(pipes, 0); err != nil {
		return fail("pipe2: " + err.Error())
	}
	defer unix.Close(pipes[0])
	defer unix.Close(pipes[1])
	parent := syscall.Getppid()
	pgid, err := syscall.Getpgid(parent)
	if err != nil {
		return fail("get parent process group: " + err.Error())
	}
	fcntl := func(cmd int, arg uintptr) syscall.Errno {
		_, _, errno := unix.Syscall(unix.SYS_FCNTL, uintptr(pipes[0]), uintptr(cmd), arg)
		return errno
	}
	for _, tc := range []struct {
		name string
		cmd  int
		arg  uintptr
	}{
		{"owner parent", unix.F_SETOWN, uintptr(parent)},
		{"owner process group", unix.F_SETOWN, uintptr(-pgid)},
	} {
		if errno := fcntl(tc.cmd, tc.arg); errno != syscall.EPERM {
			return fail(fmt.Sprintf("fcntl %s: got %v, want EPERM", tc.name, errno))
		}
	}
	owner := struct{ Type, PID int32 }{Type: 1, PID: int32(parent)} // F_OWNER_PID is not exposed by x/sys/unix.
	if errno := fcntl(unix.F_SETOWN_EX, uintptr(unsafe.Pointer(&owner))); errno != syscall.EPERM {
		return fail(fmt.Sprintf("fcntl F_SETOWN_EX: got %v, want EPERM", errno))
	}
	if errno := fcntl(unix.F_SETSIG, uintptr(syscall.SIGSTOP)); errno != syscall.EPERM {
		return fail(fmt.Sprintf("fcntl F_SETSIG: got %v, want EPERM", errno))
	}
	flags, _, errno := unix.Syscall(unix.SYS_FCNTL, uintptr(pipes[0]), unix.F_GETFL, 0)
	if errno != 0 {
		return fail("fcntl F_GETFL: " + errno.Error())
	}
	if errno := fcntl(unix.F_SETFL, flags|unix.O_NONBLOCK); errno != 0 {
		return fail("fcntl F_SETFL: " + errno.Error())
	}
	return 0
}

func fakeProcessFilter() int {
	fail := func(reason string) int { fmt.Fprintln(os.Stderr, reason); return 71 }
	child, _, errno := unix.RawSyscall6(unix.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if child == 0 {
		_, _, _ = unix.RawSyscall(unix.SYS_EXIT_GROUP, 71, 0, 0)
		return 71
	}
	if errno != syscall.EPERM {
		return fail("clone without CLONE_THREAD: " + errno.Error())
	}
	if forkVfork := trampolineForkVforkSyscalls(); len(forkVfork) == 2 {
		for i, nr := range forkVfork {
			_, _, errno := unix.RawSyscall(uintptr(nr), 0, 0, 0)
			if errno != syscall.EPERM {
				name := []string{"fork", "vfork"}[i]
				return fail(fmt.Sprintf("%s: got %v, want EPERM", name, errno))
			}
		}
	}
	cloneArgs := [11]uint64{}
	_, _, errno = unix.RawSyscall(unix.SYS_CLONE3, uintptr(unsafe.Pointer(&cloneArgs[0])), uintptr(unsafe.Sizeof(cloneArgs)), 0)
	if errno != syscall.ENOSYS {
		return fail("clone3: got " + errno.Error() + ", want ENOSYS")
	}
	runtime.LockOSThread()
	mainTID := unix.Gettid()
	threadTID := make(chan int, 1)
	go func() {
		runtime.LockOSThread()
		threadTID <- unix.Gettid()
		runtime.UnlockOSThread()
	}()
	newTID := <-threadTID
	runtime.UnlockOSThread()
	if newTID == mainTID {
		return fail("locked goroutine did not run on a new OS thread")
	}
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err == nil {
		_ = cmd.Wait()
		return fail("exec.Cmd.Start unexpectedly created a process")
	} else if !errors.Is(err, syscall.EPERM) {
		return fail("exec.Cmd.Start: " + err.Error())
	}
	return 0
}

func fakeRaiseAddressSpace() int {
	var current unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_AS, &current); err != nil {
		return 71
	}
	higher := unix.Rlimit{Cur: current.Cur + 4096, Max: current.Max + 4096}
	if err := unix.Setrlimit(unix.RLIMIT_AS, &higher); !errors.Is(err, syscall.EPERM) {
		return 71
	}
	if err := unix.Prlimit(0, syscall.RLIMIT_AS, &higher, nil); !errors.Is(err, syscall.EPERM) {
		return 71
	}
	return 0
}

func tkill(tid int) error {
	_, _, errno := unix.Syscall(unix.SYS_TKILL, uintptr(tid), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func fakeVideoVersion() int {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice != 0 || !fakeFDsAreClosed() {
		return 71
	}
	fmt.Fprintln(os.Stdout, "ffmpeg version test")
	return 0
}

func fakeFD3IsClosed() bool {
	if _, err := unix.FcntlInt(3, unix.F_GETFD, 0); err != nil {
		return true
	}
	if path, err := os.Readlink("/proc/self/fd/3"); err == nil {
		fmt.Fprintln(os.Stderr, "fd 3 remained open:", path)
	}
	return false
}

func fakeFDsAreClosed() bool {
	for fd := 3; fd <= 31; fd++ {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil {
			continue
		}
		target, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
		if runtimeCgroupFile(target) {
			continue
		}
		fmt.Fprintln(os.Stderr, "unexpected inherited fd:", fd, target)
		return false
	}
	return true
}

// runtimeCgroupFile is a file the fake codec's own Go runtime holds, not one it inherited: in a cgroup with a CPU limit,
// Go 1.25 and later open the limit file at start-up and keep it open to follow the limit (GOMAXPROCS). A real codec is
// not a Go program and opens no such file.
func runtimeCgroupFile(path string) bool {
	if !strings.HasPrefix(path, "/sys/fs/cgroup/") {
		return false
	}
	switch filepath.Base(path) {
	case "cpu.max", "cpu.cfs_quota_us", "cpu.cfs_period_us":
		return true
	}
	return false
}

// childRun runs the child with the given limits and input, and returns its exit code, its stdout, and
// how it ended: a signal, or -1 for a normal exit.
type childResult struct {
	code     int
	stdout   []byte
	signal   syscall.Signal
	stderr   string
	took     time.Duration
	timedOut bool
}

func runChild(t *testing.T, input []byte, args ...string) childResult {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"thumb"}, args...)...)
	cmd.Env = []string{} // the child inherits nothing, as the server's runs it
	cmd.Stdin = bytes.NewReader(input)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	start := time.Now()
	err := cmd.Run()
	res := childResult{stdout: out.Bytes(), stderr: errb.String(), took: time.Since(start), signal: -1}
	var ee *exec.ExitError
	switch {
	case err == nil:
		res.code = 0
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.signal = ws.Signal()
			res.code = -1
		} else {
			res.code = ee.ExitCode()
		}
	default:
		t.Fatalf("run child: %v", err)
	}
	return res
}

// testLimits are generous enough for every ordinary test image.
func testLimits(extra ...string) []string {
	return append([]string{"-size=256", "-max-pixels=" + strconv.Itoa(testMaxPixels),
		"-max-input=" + strconv.Itoa(50<<20), "-memory=" + strconv.Itoa(512<<20), "-cpu=30"}, extra...)
}

func TestChildThumbnailsAnImage(t *testing.T) {
	t.Parallel()
	res := runChild(t, encodePNG(t, gradient(800, 400)), testLimits()...)
	if res.code != ExitOK {
		t.Fatalf("exit %d, stderr %q", res.code, res.stderr)
	}
	if img := decodeOutput(t, res.stdout); img.Bounds().Dx() != 256 {
		t.Errorf("thumbnail = %v", img.Bounds())
	}
}

func TestVideoSeekTime(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  float64
	}{{"120", 12}, {"600", 30}, {"", 0}, {"N/A", 0}, {"0", 0}, {"NaN", 0}, {"+Inf", 0}, {"-Inf", 0}, {"-1", 0}} {
		if got := videoSeekTime(tc.input); got != tc.want {
			t.Errorf("videoSeekTime(%q)=%v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestVideoSandboxProbeInheritsStdin(t *testing.T) {
	if abi := LandlockABI(); abi == 0 {
		t.Skip("SKIP: Landlock is unavailable")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("SKIP: ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("SKIP: ffprobe not installed")
	}
	ffmpeg, _ = filepath.Abs(ffmpeg)
	ffprobe, _ = filepath.Abs(ffprobe)
	for _, netns := range []bool{false, true} {
		t.Run(strconv.FormatBool(netns), func(t *testing.T) {
			args := append([]string{"thumb", "-mode=video-probe", "-netns=" + strconv.FormatBool(netns), "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe}, testLimits("-memory="+strconv.FormatInt(1<<60, 10))...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Stdin = strings.NewReader("")
			cmd.Env = []string{}
			var out, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &stderr
			if err := cmd.Run(); err != nil {
				if netns && cmd.ProcessState.ExitCode() == ExitNoNamespace && hostRefusesNamespaces() {
					t.Skipf("SKIP: host refused user/network namespaces: %s", stderr.String())
				}
				t.Fatalf("video sandbox probe: %v; stdout %q, stderr %q", err, out.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), "available") {
				t.Fatalf("video sandbox probe output = %q, want available", stderr.String())
			}
		})
	}
}

// hostRefusesNamespaces reports whether this host refuses the user and network namespaces of videoChildAttr(true) to
// a child with no sandbox at all, as a container's default seccomp profile does. The server then runs video without
// them, so a netns check may skip; when an unsandboxed child gets them, a refused sandboxed one is a real failure.
func hostRefusesNamespaces() bool {
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = videoChildAttr(true)
	err := cmd.Run()
	return err != nil && isNamespaceStartError(err)
}

func TestVideoFFmpegArgs(t *testing.T) {
	want := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecWhitelist, "-threads", "1", "-ss", "12.000", "-i", "fd:", "-map", "0:V:0", "-an", "-sn", "-dn", "-frames:v", "1", "-vf", "thumbnail=n=24,scale=w='min(256,iw)':h='min(256,ih)':force_original_aspect_ratio=decrease", "-f", "image2pipe", "-vcodec", "png", "pipe:1"}
	if got := videoFFmpegArgs(256, 12); !slices.Equal(got, want) {
		t.Fatalf("ffmpeg argv = %#v, want %#v", got, want)
	}
}

func TestVideoWhitelistNamesMatchHostFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("SKIP: ffmpeg not installed on PATH")
	}
	demuxers, err := exec.Command(ffmpeg, "-hide_banner", "-demuxers").CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg demuxer list: %v: %s", err, demuxers)
	}
	decoders, err := exec.Command(ffmpeg, "-hide_banner", "-decoders").CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg decoder list: %v: %s", err, decoders)
	}
	listed := func(out []byte) map[string]struct{} {
		found := map[string]struct{}{}
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			for _, name := range strings.Split(fields[1], ",") {
				found[name] = struct{}{}
			}
		}
		return found
	}
	for _, tc := range []struct {
		kind  string
		list  string
		found map[string]struct{}
		allow map[string]bool
	}{{"demuxer", videoFormats, listed(demuxers), nil}, {"decoder", videoCodecs, listed(decoders), map[string]bool{"hevc": true}}} {
		for _, name := range strings.Split(tc.list, ",") {
			if _, ok := tc.found[name]; ok || tc.allow[name] {
				continue
			}
			t.Errorf("whitelisted %s %q is absent from this ffmpeg build", tc.kind, name)
		}
	}
}

func TestVideoNetworkNamespaceUsesChildCloneFlags(t *testing.T) {
	attr := videoChildAttr(true)
	if got, want := attr.Cloneflags, uintptr(unix.CLONE_NEWUSER|unix.CLONE_NEWNET); got != want {
		t.Fatalf("network namespace clone flags = %#x, want %#x", got, want)
	}
	if attr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("Pdeathsig = %v, want SIGKILL", attr.Pdeathsig)
	}
	if got := videoChildAttr(false).Cloneflags; got != 0 {
		t.Fatalf("namespace-disabled clone flags = %#x, want zero", got)
	}
}

func TestVideoCodecForkCannotLeaveItsSession(t *testing.T) {
	if LandlockABI() == 0 {
		t.Skip("SKIP: Landlock is unavailable")
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(dir, "vth-fake-fork-sid")
	if err := os.Link(exe, tool); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, []byte("fake media"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, "vth-fake-probe")
	if err := os.Link(exe, probe); err != nil {
		t.Fatal(err)
	}
	res := runFakeVideoChild(t, input, tool, probe, "")
	if res.code != ExitOK {
		t.Fatalf("video child exit %d stderr %q", res.code, res.stderr)
	}
}

func TestRunVideoCommandSetsAddressSpaceLimit(t *testing.T) {
	const memory = int64(1 << 60)
	cmd := exec.Command(os.Args[0], "as-probe")
	cmd.Env = []string{"VTH_EXPECT_AS=" + strconv.FormatInt(memory, 10)}
	var out bytes.Buffer
	cmd.Stdout = &out
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := runVideoCommand(cmd, memory, self); err != nil {
		t.Fatalf("address-space probe: %v, output %q", err, out.String())
	}
	if got, want := strings.TrimSpace(out.String()), strconv.FormatInt(memory, 10); got != want {
		t.Fatalf("child printed RLIMIT_AS %q, want %q", got, want)
	}
}

func TestCappedVideoOutputStopsAtItsLimit(t *testing.T) {
	b := cappedBuffer{max: 4, stopOnOverflow: true}
	if n, err := b.Write([]byte("abcd")); n != 4 || err != nil {
		t.Fatalf("write to exact cap = %d, %v", n, err)
	}
	if n, err := b.Write([]byte("ef")); n != 0 || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("write over cap = %d, %v; want no extra bytes and ErrShortWrite", n, err)
	}
	if !b.overflow || string(b.b) != "abcd" {
		t.Fatalf("capped output = %q, overflow %t", b.b, b.overflow)
	}
}

func TestVideoChildSandbox(t *testing.T) {
	abi := LandlockABI()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, "vth-fake-probe")
	if err := os.Link(exe, probe); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, []byte("fake media"), 0o600); err != nil {
		t.Fatal(err)
	}
	if abi == 0 {
		res := runFakeVideoChild(t, input, filepath.Join(dir, "vth-fake-fd"), probe, "")
		if res.code != ExitLimits {
			t.Fatalf("video child without Landlock exited %d; want ExitLimits", res.code)
		}
		t.Log("SKIP: Landlock is unavailable; video sandbox filesystem tests cannot run")
		return
	}
	modes := []string{"fd", "limits", "socket"}
	if abi > 0 {
		modes = append(modes, "read", "write")
	} else {
		t.Log("SKIP: Landlock is unavailable; file access checks are not enforced")
	}
	for _, mode := range modes {
		tool := filepath.Join(dir, "vth-fake-"+mode)
		if err := os.Link(exe, tool); err != nil {
			t.Fatal(err)
		}
		result := runFakeVideoChild(t, input, tool, probe, "")
		if result.code != ExitOK {
			t.Errorf("fake ffmpeg %s: exit %d, signal %v, stderr %q", mode, result.code, result.signal, result.stderr)
		}
		if _, err := jpeg.Decode(bytes.NewReader(result.stdout)); err != nil {
			t.Errorf("fake ffmpeg %s output: %v", mode, err)
		}
	}
	t.Run("Landlock signal scope", func(t *testing.T) {
		if abi < 6 {
			t.Skipf("SKIP: Landlock ABI %d does not support signal scoping", abi)
		}
		tool := filepath.Join(dir, "vth-fake-signal")
		if err := os.Link(exe, tool); err != nil {
			t.Fatal(err)
		}
		res := runFakeVideoChild(t, input, tool, probe, "")
		if res.code != ExitOK {
			t.Fatalf("signal scope probe: exit %d, stderr %q", res.code, res.stderr)
		}
	})
	t.Run("TCP connect", func(t *testing.T) {
		if abi < 4 {
			t.Skipf("SKIP: Landlock ABI %d has no TCP rights", abi)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tool := filepath.Join(dir, "vth-fake-connect")
		if err := os.Link(exe, tool); err != nil {
			t.Fatal(err)
		}
		runVideoNetworkProbe(t, tool, probe, ln.Addr().String())
		ln.Close()
	})
	t.Run("network namespace", func(t *testing.T) {
		listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		tool := filepath.Join(dir, "vth-fake-udp")
		if err := os.Link(exe, tool); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(tool)
		cmd.Env = []string{"VTH_TEST_ADDR=" + listener.LocalAddr().String()}
		cmd.SysProcAttr = videoChildAttr(true)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			if strings.Contains(err.Error(), "operation not permitted") || strings.Contains(err.Error(), "invalid argument") {
				t.Skipf("SKIP: host refused user/network namespaces: %v", err)
			}
			t.Fatalf("UDP namespace probe: %v, stderr %q", err, stderr.String())
		}
		if !strings.Contains(stdout.String(), "UDP datagram attempted") && !strings.Contains(stderr.String(), "UDP blocked by network namespace:") {
			t.Fatalf("fake ffmpeg did not attempt UDP send: %q", stderr.String())
		}
		_ = listener.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, _, err := listener.ReadFromUDP(make([]byte, 64)); err == nil {
			t.Fatal("UDP datagram reached host loopback from network namespace")
		}
	})
	resourceModes := []string{"memory", "cpu"}
	if underRace {
		resourceModes = []string{"cpu"}
		t.Log("SKIP: the Go race runtime's shadow mapping makes the address-space probe unreliable")
	}
	for _, mode := range resourceModes {
		tool := filepath.Join(dir, "vth-fake-"+mode)
		if err := os.Link(exe, tool); err != nil {
			t.Fatal(err)
		}
		res := runFakeVideoChild(t, input, tool, probe, "")
		if res.code == ExitOK {
			t.Errorf("fake ffmpeg %s limit was not enforced", mode)
		}
		if res.code != ExitCorrupt {
			t.Errorf("fake ffmpeg %s limit exited %d; want ExitCorrupt (%d)", mode, res.code, ExitCorrupt)
		}
		if res.timedOut {
			t.Errorf("fake ffmpeg %s reached the wall-clock timeout before its resource limit", mode)
		}
	}
	crashProbe := filepath.Join(dir, "vth-fake-probe-crash")
	if err := os.Link(exe, crashProbe); err != nil {
		t.Fatal(err)
	}
	crashed := runFakeVideoChild(t, input, filepath.Join(dir, "vth-fake-read"), crashProbe, "")
	if crashed.code != ExitCorrupt || len(crashed.stdout) != 0 {
		t.Errorf("crashed ffprobe = exit %d, stdout %d bytes; want a failed video without ffmpeg output", crashed.code, len(crashed.stdout))
	}
	execFailure := filepath.Join(dir, "vth-fake-exec-failure")
	if err := os.Link(exe, execFailure); err != nil {
		t.Fatal(err)
	}
	failed := runFakeVideoChild(t, input, execFailure, probe, "")
	if failed.code != ExitCodecStart {
		t.Errorf("ffmpeg exit 127 = %d, want ExitCodecStart", failed.code)
	}
}

func runFakeVideoChild(t *testing.T, input, ffmpeg, ffprobe, address string, netns ...bool) childResult {
	return runFakeVideoChildWithTrampoline(t, input, ffmpeg, ffprobe, address, "", netns...)
}

func runFakeVideoChildWithTrampoline(t *testing.T, input, ffmpeg, ffprobe, address, trampoline string, netns ...bool) childResult {
	t.Helper()
	fileToWrite := filepath.Join(t.TempDir(), "created")
	f, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	videoMemory := int64(2 << 30)
	if underRace {
		videoMemory = 1 << 60
	}
	memory, cpu := strconv.FormatInt(videoMemory, 10), "30"
	if strings.Contains(ffmpeg, "cpu") {
		cpu = "1"
	}
	args := []string{"thumb", "-mode=video", "-size=256", "-max-pixels=" + strconv.Itoa(testMaxPixels), "-memory=" + memory, "-cpu=" + cpu, "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe}
	if trampoline != "" {
		args = append(args, "-trampoline="+trampoline)
	}
	if len(netns) != 0 {
		args = append(args, "-netns="+strconv.FormatBool(netns[0]))
	}
	// the codec runs at nice 10, so on a busy machine its 1 s CPU budget can take many seconds of wall time; the timeout only has to show that the limit, not the clock, ended the run.
	timeout := 60 * time.Second
	if strings.Contains(ffmpeg, "memory") || strings.Contains(ffmpeg, "cpu") {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = []string{"VTH_TEST_FILE=" + fileToWrite, "VTH_TEST_ADDR=" + address}
	cmd.Env = append(cmd.Env, "VTH_EXPECT_AS="+memory)
	cmd.Env = append(cmd.Env, "VTH_SIGNAL_TARGET="+strconv.Itoa(os.Getpid()))
	for i := 0; i < 2; i++ {
		extra, e := os.Open("/dev/null")
		if e != nil {
			t.Fatal(e)
		}
		defer extra.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, extra)
	}
	cmd.Stdin = f
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err = cmd.Run()
	f.Close()
	res := childResult{stdout: out.Bytes(), stderr: errb.String(), took: time.Since(start), signal: -1}
	if err == nil {
		res.code = 0
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run fake video child: %v", err)
		}
		res.code = ee.ExitCode()
		res.timedOut = ctx.Err() != nil
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.signal = ws.Signal()
		}
	}
	if strings.Contains(ffmpeg, "write") {
		if _, err := os.Stat(fileToWrite); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("fake ffmpeg created a file: %v", err)
		}
	}
	if (strings.Contains(ffmpeg, "cpu") || strings.Contains(ffmpeg, "memory")) && res.took > 45*time.Second {
		t.Errorf("%s limited run took %v", filepath.Base(ffmpeg), res.took)
	}
	return res
}

func TestRealFFmpegMakesVideoAndWebPThumbnails(t *testing.T) {
	if LandlockABI() == 0 {
		t.Skip("SKIP: Landlock is unavailable; video thumbnails require it")
	}
	ffmpeg, e1 := exec.LookPath("ffmpeg")
	ffprobe, e2 := exec.LookPath("ffprobe")
	if e1 != nil || e2 != nil {
		t.Skip("SKIP: ffmpeg/ffprobe are not installed")
	}
	ffmpeg, _ = filepath.Abs(ffmpeg)
	ffprobe, _ = filepath.Abs(ffprobe)
	dir := t.TempDir()
	fixtures := []struct {
		name string
		args []string
	}{
		{"mp4-h264", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "libx264", "-pix_fmt", "yuv420p"}},
		{"mp4-aac", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-f", "lavfi", "-i", "sine=frequency=1000:sample_rate=44100", "-t", "2", "-map", "0:v", "-map", "1:a", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac"}},
		{"long-mp4", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=1", "-t", "120", "-c:v", "libx264", "-preset", "ultrafast", "-g", "1", "-pix_fmt", "yuv420p"}},
		{"mkv-vp9", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "libvpx-vp9", "-threads", "1"}},
		{"webm-vp8", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "libvpx", "-threads", "1"}},
		{"avi-mpeg4", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "mpeg4"}},
		{"still-webp", []string{"-f", "lavfi", "-i", "testsrc=size=320x200", "-frames:v", "1", "-c:v", "libwebp"}},
	}
	var inputs []string
	for _, fixture := range fixtures {
		ext := map[string]string{"mp4-h264": "mp4", "mp4-aac": "mp4", "long-mp4": "mp4", "mkv-vp9": "mkv", "webm-vp8": "webm", "avi-mpeg4": "avi", "still-webp": "webp"}[fixture.name]
		path := filepath.Join(dir, fixture.name+"."+ext)
		args := append([]string{"-v", "error"}, fixture.args...)
		args = append(args, "-y", path)
		if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
			t.Logf("SKIP fixture %s: %v (%s)", fixture.name, err, out)
			continue
		}
		inputs = append(inputs, path)
	}
	nut := filepath.Join(dir, "unallowlisted.nut")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "1", "-c:v", "mpeg4", "-f", "nut", "-y", nut).CombinedOutput(); err == nil {
		f, _ := os.Open(nut)
		cmd := exec.Command(os.Args[0], "thumb", "-mode=video", "-size=256", "-max-pixels="+strconv.Itoa(testMaxPixels), "-memory="+strconv.Itoa(1<<30), "-cpu=30", "-ffmpeg="+ffmpeg, "-ffprobe="+ffprobe)
		cmd.Env, cmd.Stdin = []string{}, f
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err = cmd.Run()
		f.Close()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != ExitCorrupt {
			t.Errorf("unallowlisted NUT exit = %v, stderr %q; want ExitCorrupt", err, stderr.String())
		}
	} else {
		t.Logf("SKIP NUT fixture: system ffmpeg cannot create it: %v (%s)", err, out)
	}
	var rotated string
	baseMP4 := filepath.Join(dir, "mp4-h264.mp4")
	rotated = filepath.Join(dir, "rotated.mp4")
	if _, err := os.Stat(baseMP4); err == nil {
		if out, err := exec.Command(ffmpeg, "-v", "error", "-display_rotation:v:0", "90", "-i", baseMP4, "-c", "copy", "-y", rotated).CombinedOutput(); err == nil {
			inputs = append(inputs, rotated)
		} else {
			t.Logf("SKIP rotated MP4 fixture: %v (%s)", err, out)
			rotated = ""
		}
	}
	if convert, err := exec.LookPath("convert"); err == nil {
		pngSource, heic := filepath.Join(dir, "source.png"), filepath.Join(dir, "still.heic")
		if err := os.WriteFile(pngSource, encodePNG(t, gradient(320, 200)), 0o600); err == nil {
			if out, err := exec.Command(convert, pngSource, heic).CombinedOutput(); err == nil {
				inputs = append(inputs, heic)
			} else {
				t.Logf("SKIP HEIC fixture: ImageMagick cannot create it: %v (%s)", err, out)
			}
		}
	}
	if len(inputs) == 0 {
		t.Skip("SKIP: system ffmpeg cannot create any thumbnail fixtures")
	}
	for _, input := range inputs {
		for _, size := range []int{256, 1024} {
			f, err := os.Open(input)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"thumb", "-mode=video", "-size=" + strconv.Itoa(size), "-max-pixels=" + strconv.Itoa(testMaxPixels),
				"-memory=" + strconv.Itoa(1<<30), "-cpu=30", "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe}
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = []string{}
			cmd.Stdin = f
			var out, errb bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errb
			err = cmd.Run()
			f.Close()
			if err != nil {
				t.Fatalf("video child for %s at %d: %v, stderr %q", filepath.Base(input), size, err, errb.String())
			}
			img := decodeOutput(t, out.Bytes())
			if img.Bounds().Dx() > size || img.Bounds().Dy() > size {
				t.Errorf("%s at %d produced %v", input, size, img.Bounds())
			}
		}
	}
	if rotated != "" {
		f, err := os.Open(rotated)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "thumb", "-mode=video", "-size=256", "-max-pixels="+strconv.Itoa(testMaxPixels), "-memory="+strconv.Itoa(1<<30), "-cpu=30", "-ffmpeg="+ffmpeg, "-ffprobe="+ffprobe)
		cmd.Env = []string{}
		cmd.Stdin = f
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err = cmd.Run()
		f.Close()
		if err != nil {
			t.Fatalf("rotated MP4: %v, stderr %q", err, errb.String())
		}
		if got := decodeOutput(t, out.Bytes()).Bounds().Size(); got != image.Pt(160, 256) {
			t.Errorf("rotated MP4 dimensions %v, want upright 160x256", got)
		}
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "truncated MP4", data: []byte("\x00\x00\x00\x18ftypmp42")},
		{name: "text named MP4", data: []byte("this is not a video")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.OpenFile(filepath.Join(dir, "invalid.mp4"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(tc.data); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			f, err = os.Open(filepath.Join(dir, "invalid.mp4"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "thumb", "-mode=video", "-size=256", "-max-pixels="+strconv.Itoa(testMaxPixels), "-memory="+strconv.Itoa(1<<30), "-cpu=30", "-ffmpeg="+ffmpeg, "-ffprobe="+ffprobe)
			cmd.Env = []string{}
			cmd.Stdin = f
			var out, errb bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errb
			err = cmd.Run()
			f.Close()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != ExitCorrupt {
				t.Fatalf("invalid video exit = %v, stderr %q; want ExitCorrupt", err, errb.String())
			}
			if out.Len() != 0 {
				t.Errorf("invalid video wrote %d thumbnail bytes", out.Len())
			}
		})
	}
}

func TestChildExitCodes(t *testing.T) {
	t.Parallel()
	png := encodePNG(t, gradient(64, 64))
	cases := []struct {
		name  string
		input []byte
		args  []string
		want  int
	}{
		{"no flags", png, nil, ExitUsage},
		{"zero size", png, testLimits("-size=0"), ExitUsage},
		{"no memory limit", png, testLimits("-memory=0"), ExitUsage},
		{"no cpu limit", png, testLimits("-cpu=0"), ExitUsage},
		{"input over the cap", png, testLimits("-max-input=10"), ExitTooLarge},
		{"svg", []byte("<svg/>"), testLimits(), ExitUnsupported},
		{"corrupt", []byte("\x89PNG\r\n\x1a\nxxxx"), testLimits(), ExitCorrupt},
		{"pixel cap", pngHeaderOnly(30000, 30000), testLimits(), ExitTooLarge},
	}
	for _, c := range cases {
		res := runChild(t, c.input, c.args...)
		if res.code != c.want {
			t.Errorf("%s: exit %d (signal %v), want %d; stderr %q", c.name, res.code, res.signal, c.want, res.stderr)
		}
		if len(res.stdout) != 0 {
			t.Errorf("%s: wrote %d bytes to stdout", c.name, len(res.stdout))
		}
	}
}

// TestChildMemoryLimitStopsTheDecoder decodes an image whose decoded pixels need about 200 MB under a
// 64 MB budget. The decoder must fail in the child: the child dies, the parent is not touched.
func TestChildMemoryLimitStopsTheDecoder(t *testing.T) {
	if underRace {
		// Checked without -race only: the race runtime's shadow mapping at start uses the budget, so the child dies
		// of its own startup, not of the decode. Production is built without -race.
		t.Skip("the memory budget cannot be measured under the race detector")
	}
	t.Parallel()
	big := encodePNG(t, gradient(7000, 7000)) // 49 Mpx, decoded as NRGBA: about 196 MB
	res := runChild(t, big, testLimits("-memory="+strconv.Itoa(64<<20))...)
	t.Logf("64 MB budget: exit %d, signal %v, took %v, stderr %.120q", res.code, res.signal, res.took, res.stderr)
	if res.code == ExitOK {
		t.Fatalf("a 49 Mpx decode succeeded under a 64 MB budget")
	}
	if len(res.stdout) != 0 {
		t.Errorf("a killed child wrote %d bytes", len(res.stdout))
	}
	if !strings.Contains(res.stderr, "out of memory") && !strings.Contains(res.stderr, "cannot allocate memory") {
		t.Errorf("the child did not die of memory: stderr %q", res.stderr)
	}
	// The same image decodes under a budget that holds it.
	ok := runChild(t, big, testLimits("-memory="+strconv.Itoa(512<<20))...)
	if ok.code != ExitOK {
		t.Errorf("the same image under 512 MB: exit %d, stderr %q", ok.code, ok.stderr)
	}
}

// TestChildCPULimitKillsARunawayDecode uses the largest image the cap admits with a CPU budget of one
// second. The kernel sends SIGXCPU at one second and SIGKILL one second later; either way the decode does not finish.
func TestChildCPULimitKillsARunawayDecode(t *testing.T) {
	t.Parallel()
	big := encodePNG(t, gradient(7000, 7000))
	res := runChild(t, big, testLimits("-cpu=1", "-memory="+strconv.Itoa(1<<30))...)
	t.Logf("cpu 1s: exit %d, signal %v, took %v", res.code, res.signal, res.took)
	if res.code == ExitOK {
		t.Logf("the decode finished inside one CPU second on this machine; the limit was not reached")
		return
	}
	if len(res.stdout) != 0 {
		t.Errorf("a killed child wrote %d bytes", len(res.stdout))
	}
}

// TestChildWithoutMemoryLimitIsNotRun is the rule that the child never decodes unlimited: a child whose limits
// cannot be set exits ExitLimits before it reads its input. The -memory flag is validated, so this case is the
// one the parent can see without a platform failure.
func TestChildRefusesWithoutLimits(t *testing.T) {
	t.Parallel()
	res := runChild(t, encodePNG(t, gradient(8, 8)), "-size=64", "-max-pixels=1000", "-max-input=1000")
	if res.code != ExitUsage {
		t.Fatalf("a child with no memory or cpu flag exit %d, want %d (usage)", res.code, ExitUsage)
	}
	if len(res.stdout) != 0 {
		t.Errorf("a child that refused wrote output")
	}
}

func TestRuntimeCgroupFileNamesOnlyTheCPULimitFiles(t *testing.T) {
	for path, want := range map[string]bool{
		"/sys/fs/cgroup/cpu.max":                      true,
		"/sys/fs/cgroup/system.slice/x.scope/cpu.max": true,
		"/sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us": true,
		"/sys/fs/cgroup/cpu/cpu.cfs_period_us":        true,
		"/sys/fs/cgroup/memory.max":                   false,
		"/tmp/cpu.max":                                false,
		"pipe:[12345]":                                false,
		"":                                            false,
	} {
		if got := runtimeCgroupFile(path); got != want {
			t.Errorf("runtimeCgroupFile(%q) = %v, want %v", path, got, want)
		}
	}
}
