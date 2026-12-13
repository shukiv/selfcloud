// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestTrampolineRefusals(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing-codec")
	cases := []struct {
		name string
		args []string
	}{
		{"bad as", []string{"-as=0", "-ready-fd=3", "--", self}},
		{"missing separator", []string{"-as=1048576", "-ready-fd=3", self}},
		{"relative path", []string{"-as=1048576", "-ready-fd=3", "--", "./codec"}},
		{"missing file", []string{"-as=1048576", "-ready-fd=3", "--", missing}},
		{"wrong ready fd", []string{"-as=1048576", "-ready-fd=4", "--", self}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(self, append([]string{"thumb-exec"}, tc.args...)...)
			err := cmd.Run()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 126 {
				t.Fatalf("exit = %v, want 126", err)
			}
		})
	}
}

// This guards the single-P window against regressions, but passed before the fix too, so it does not prove the fix.
// CI saw the real-ffmpeg crash about once in five runs; it was not reproduced locally.
func TestTrampolineAddressSpaceLimitWithBusyRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("runs 300 subprocesses to exercise trampoline runtime scheduling")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	memory := int64(1 << 30)
	if underRace {
		memory = 1 << 60
	}
	const runs = 300
	failures := 0
	for i := 0; i < runs; i++ {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "trampoline-stress-helper", "-as="+strconv.FormatInt(memory, 10), "-ready-fd=3", "--", codec)
		cmd.Env = []string{"GODEBUG=asyncpreemptoff=1"}
		cmd.ExtraFiles = []*os.File{writer}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			_ = reader.Close()
			_ = writer.Close()
			t.Fatal(err)
		}
		_ = writer.Close()
		if err := cmd.Wait(); err != nil {
			failures++
			t.Logf("run %d: %v; stderr %q", i+1, err, stderr.String())
		}
		_ = reader.Close()
	}
	if failures != 0 {
		t.Fatalf("trampoline failed %d of %d stress runs", failures, runs)
	}
}

func trampolineStressHelper() int {
	runtime.GOMAXPROCS(4)
	started := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		go func() {
			obj := new(byte)
			runtime.SetFinalizer(obj, func(*byte) {})
			runtime.GC()
			started <- struct{}{}
			for {
				obj := new(byte)
				runtime.SetFinalizer(obj, func(*byte) {})
				_ = make([]byte, 4096)
				runtime.GC()
				runtime.Gosched()
			}
		}()
	}
	for i := 0; i < 4; i++ {
		<-started
	}
	return Trampoline(os.Args[2:])
}

func TestRunVideoCommandMapsTrampolineRefusalToCodecStart(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing-codec")
	cmd := &exec.Cmd{Path: missing, Args: []string{missing}}
	if err := runVideoCommand(cmd, 1<<30, self); !isCodecStartError(err) {
		t.Fatalf("runVideoCommand error = %v, want codec start", err)
	}
}

func TestRunVideoCommandKeepsCodecEnvironmentEmpty(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(t.TempDir(), "vth-fake-empty-env")
	if err := os.Link(self, tool); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tool)
	if err := runVideoCommand(cmd, trampolineTestMemory(), self); err != nil {
		t.Fatalf("codec received a nonempty environment: %v", err)
	}
}

func TestVideoChildMapsTrampolineExecFailureToCodecStart(t *testing.T) {
	if LandlockABI() == 0 {
		t.Skip("Landlock unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	codec := filepath.Join(dir, "vth-fake-probe")
	if err := os.Link(self, codec); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "not-an-executable")
	if err := os.WriteFile(input, []byte("not an executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := runFakeVideoChild(t, input, codec, input, "")
	if res.code != ExitCodecStart {
		t.Fatalf("exit %d, want ExitCodecStart; stderr %q", res.code, res.stderr)
	}
}

func TestTrampolinePidBoundSeccomp(t *testing.T) {
	for _, name := range []string{"vth-fake-pid-filter", "vth-fake-raise-as"} {
		runTrampolineFake(t, name)
	}
}

func TestTrampolineFcntlFilter(t *testing.T) {
	runTrampolineFake(t, "vth-fake-fcntl-filter")
}

func TestTrampolineProcessCreationFilter(t *testing.T) {
	runTrampolineFake(t, "vth-fake-process-filter")
}

func runTrampolineFake(t *testing.T, name string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(t.TempDir(), name)
	if err := os.Link(self, tool); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tool)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := runVideoCommand(cmd, trampolineTestMemory(), self); err != nil {
		t.Fatalf("%s: %v; stderr %q", name, err, stderr.String())
	}
}

func TestVideoChildReadyPipeMapsStartAndCodecErrors(t *testing.T) {
	abi := LandlockABI()
	if abi == 0 {
		t.Skip("Landlock unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, []byte("fake media"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(dir, "vth-fake-probe")
	if err := os.Link(self, probe); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		ready byte
		want  int
	}{
		{"eof", 0, ExitCodecStart}, {"exec error", 'e', ExitCodecStart}, {"exec then error", 'x', ExitCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := map[byte]string{0: "vth-fake-ready-none", 'e': "vth-fake-ready-e", 'x': "vth-fake-ready-x"}[tc.ready]
			trampoline := filepath.Join(dir, name)
			if err := os.Link(self, trampoline); err != nil {
				t.Fatal(err)
			}
			res := runFakeVideoChildWithTrampoline(t, input, probe, probe, "", trampoline)
			if res.code != tc.want {
				t.Fatalf("exit %d, want %d; stderr %q", res.code, tc.want, res.stderr)
			}
		})
	}
}

func TestTrampolineSeccompProgramStructure(t *testing.T) {
	program, err := trampolineSeccompProgram(auditArch())
	if err != nil {
		t.Fatal(err)
	}
	if len(program) < 10 {
		t.Fatalf("program has only %d instructions", len(program))
	}
	if program[0].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || program[0].K != 4 ||
		program[1].Code != unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K || program[1].K != auditArch() ||
		program[2].K != unix.SECCOMP_RET_KILL_PROCESS {
		t.Fatal("architecture check is not first")
	}
	pos := 3
	if program[pos].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || program[pos].K != 0 {
		t.Fatal("syscall number is not loaded after architecture check")
	}
	pos++
	if runtime.GOARCH == "amd64" {
		if program[pos].Code != unix.BPF_JMP|unix.BPF_JSET|unix.BPF_K || program[pos].K != 0x40000000 {
			t.Fatal("x32 check does not follow architecture check")
		}
		pos += 2
	}
	compared := 0
	fcntlBlockStart, fcntlBlockEnd := -1, -1
	cloneBlockStart, cloneBlockEnd := -1, -1
	for i, ins := range program {
		if ins.Code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && ins.K == unix.SYS_FCNTL && ins.Jt == 0 &&
			i+1 < len(program) && program[i+1].Code == unix.BPF_LD|unix.BPF_W|unix.BPF_ABS && program[i+1].K == 24 {
			fcntlBlockStart, fcntlBlockEnd = i, i+1+int(ins.Jf)
		}
		if ins.Code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && ins.K == unix.SYS_CLONE && ins.Jt == 0 &&
			i+2 < len(program) && program[i+1].Code == unix.BPF_LD|unix.BPF_W|unix.BPF_ABS && program[i+1].K == 16 &&
			program[i+2].Code == unix.BPF_JMP|unix.BPF_JSET|unix.BPF_K {
			cloneBlockStart, cloneBlockEnd = i, i+1+int(ins.Jf)
		}
	}
	if fcntlBlockStart < 0 || cloneBlockStart < 0 {
		t.Fatal("fcntl or clone argument block is missing")
	}
	for i, ins := range program {
		if ins.Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || ins.K < 16 || (ins.K-16)%8 != 0 {
			continue
		}
		if i > fcntlBlockStart && i < fcntlBlockEnd || i > cloneBlockStart && i < cloneBlockEnd {
			continue
		}
		if i < 2 || program[i-2].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || program[i-2].K != ins.K+4 {
			t.Errorf("argument low word at instruction %d has no preceding high-word check", i)
		}
		compared++
	}
	if compared == 0 {
		t.Fatal("no syscall arguments are compared")
	}
	argRules := []uint32{
		unix.SYS_KILL, unix.SYS_RT_SIGQUEUEINFO, unix.SYS_TGKILL, unix.SYS_RT_TGSIGQUEUEINFO, unix.SYS_TKILL,
		unix.SYS_PRLIMIT64, unix.SYS_SETPRIORITY, unix.SYS_SCHED_SETAFFINITY, unix.SYS_SCHED_SETSCHEDULER,
		unix.SYS_SCHED_SETPARAM, unix.SYS_SCHED_SETATTR, unix.SYS_IOPRIO_SET,
	}
	for _, nr := range argRules {
		found := false
		for i, ins := range program {
			if ins.Code != unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K || ins.K != nr || ins.Jt != 0 || ins.Jf == 0 {
				continue
			}
			found = true
			end := i + 1 + int(ins.Jf)
			if end < 2 || program[end-1].Code != unix.BPF_RET|unix.BPF_K || program[end-1].K != uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)) {
				t.Errorf("argument block for syscall %d does not end in RET ERRNO", nr)
				break
			}
			if program[end-2].Code != unix.BPF_RET|unix.BPF_K || program[end-2].K != unix.SECCOMP_RET_ALLOW {
				t.Errorf("argument block for syscall %d has no RET ALLOW before RET ERRNO", nr)
			}
			break
		}
		if !found {
			t.Errorf("syscall %d has no argument block", nr)
		}
	}
	for _, nr := range []uint32{unix.SYS_PIDFD_OPEN, unix.SYS_PIDFD_SEND_SIGNAL} {
		found := false
		for i, ins := range program {
			if ins.Code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && ins.K == nr && ins.Jt == 0 && ins.Jf == 1 {
				found = program[i+1].Code == unix.BPF_RET|unix.BPF_K && program[i+1].K == uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM))
				break
			}
		}
		if !found {
			t.Errorf("pidfd syscall %d is not an unconditional EPERM", nr)
		}
	}
	assertFcntlBlock(t, program, fcntlBlockStart)
	assertCloneBlock(t, program)
	assertUnconditionalReturn(t, program, unix.SYS_CLONE3, uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS)))
	for _, nr := range trampolineForkVforkSyscalls() {
		assertUnconditionalReturn(t, program, nr, uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)))
	}
	for i, ins := range program {
		if ins.Code == unix.BPF_RET|unix.BPF_K && ins.K != unix.SECCOMP_RET_ALLOW &&
			ins.K != uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)) &&
			ins.K != uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS)) && ins.K != unix.SECCOMP_RET_KILL_PROCESS {
			t.Errorf("instruction %d returns unexpected action %#x", i, ins.K)
		}
	}
	if last := program[len(program)-1]; last.Code != unix.BPF_RET|unix.BPF_K || last.K != unix.SECCOMP_RET_ALLOW {
		t.Fatal("program does not end in ALLOW")
	}
	assertEveryBPFPathReturns(t, program)
}

func assertFcntlBlock(t *testing.T, program []unix.SockFilter, start int) {
	t.Helper()
	block := program[start:]
	want := []uint32{unix.F_SETOWN, unix.F_SETSIG, unix.F_SETOWN_EX}
	if len(block) < 7 || block[1].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || block[1].K != 24 {
		t.Fatal("fcntl block must load only args[1]'s low word at offset 24")
	}
	for i, cmd := range want {
		ins := block[i+2]
		if ins.Code != unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K || ins.K != cmd || ins.Jt != uint8(3-i) {
			t.Errorf("fcntl cmd block %d = %+v, want command %d with EPERM branch", i, ins, cmd)
		}
	}
	if block[5].Code != unix.BPF_RET|unix.BPF_K || block[5].K != unix.SECCOMP_RET_ALLOW ||
		block[6].Code != unix.BPF_RET|unix.BPF_K || block[6].K != uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)) {
		t.Fatal("fcntl block does not end in RET ALLOW and RET EPERM")
	}
}

func assertCloneBlock(t *testing.T, program []unix.SockFilter) {
	t.Helper()
	for i, ins := range program {
		if ins.Code != unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K || ins.K != unix.SYS_CLONE || ins.Jt != 0 || ins.Jf == 0 {
			continue
		}
		block := program[i:]
		if len(block) < 5 || block[1].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || block[1].K != 16 ||
			block[2].Code != unix.BPF_JMP|unix.BPF_JSET|unix.BPF_K || block[2].K != unix.CLONE_THREAD || block[2].Jt != 1 {
			t.Fatal("clone block must use JSET on args[0]'s low word for CLONE_THREAD")
		}
		if block[3].Code != unix.BPF_RET|unix.BPF_K || block[3].K != uint32(unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)) ||
			block[4].Code != unix.BPF_RET|unix.BPF_K || block[4].K != unix.SECCOMP_RET_ALLOW {
			t.Fatal("clone block does not end in RET EPERM and RET ALLOW")
		}
		return
	}
	t.Fatal("clone block is missing")
}

func assertUnconditionalReturn(t *testing.T, program []unix.SockFilter, nr, action uint32) {
	t.Helper()
	for i, ins := range program {
		if ins.Code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && ins.K == nr && ins.Jt == 0 && ins.Jf == 1 {
			if i+1 >= len(program) || program[i+1].Code != unix.BPF_RET|unix.BPF_K || program[i+1].K != action {
				t.Errorf("syscall %d has no unconditional return %#x", nr, action)
			}
			return
		}
	}
	t.Errorf("syscall %d block is missing", nr)
}

func assertEveryBPFPathReturns(t *testing.T, program []unix.SockFilter) {
	t.Helper()
	visiting := make(map[int]bool)
	returned := make(map[int]bool)
	var visit func(int)
	visit = func(pc int) {
		if pc < 0 || pc >= len(program) {
			t.Errorf("BPF path falls outside program at instruction %d", pc)
			return
		}
		if returned[pc] || visiting[pc] {
			return
		}
		ins := program[pc]
		if ins.Code&0x07 == unix.BPF_RET {
			returned[pc] = true
			return
		}
		visiting[pc] = true
		if ins.Code&0x07 == unix.BPF_JMP {
			if ins.Code&0xf0 == unix.BPF_JA {
				visit(pc + 1 + int(ins.K))
			} else {
				visit(pc + 1 + int(ins.Jt))
				visit(pc + 1 + int(ins.Jf))
			}
		} else {
			visit(pc + 1)
		}
		delete(visiting, pc)
	}
	visit(0)
}

func TestTrampolineProductionCapExecsCodec(t *testing.T) {
	if testing.Short() {
		t.Skip("requires the real production address-space cap")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ffmpeg, "-version")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.Stdin = os.Stdin
	cmd.SysProcAttr = videoChildAttr(false)
	if err := runVideoCommand(cmd, 1<<30, self); err != nil {
		t.Fatalf("ffmpeg through production cap: %v", err)
	}
}

func TestTrampolineReadyPipeClosesInCodec(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(t.TempDir(), "vth-fake-fd")
	if err := os.Link(self, tool); err != nil {
		t.Fatal(err)
	}
	// A descriptor without close-on-exec, as a server can inherit one from whatever started it: os/exec passes it on,
	// and the trampoline must keep it from the codec. The test is not parallel, so no other test's child inherits it.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := unix.FcntlInt(r.Fd(), unix.F_SETFD, 0); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tool)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	if err := runVideoCommand(cmd, trampolineTestMemory(), self); err != nil {
		t.Fatalf("%v (inherited fd %d; codec said: %s)", err, r.Fd(), stderr.String())
	}
}

func trampolineTestMemory() int64 {
	if underRace {
		return 1 << 60
	}
	return 2 << 30
}
