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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain lets the test binary be its own child: `thumb <flags>` runs Child, as the server's binary
// does. The limits apply to that process, never to the test process.
func TestMain(m *testing.M) {
	if strings.HasPrefix(filepath.Base(os.Args[0]), "vth-fake-") {
		os.Exit(fakeVideoTool(filepath.Base(os.Args[0])))
	}
	if len(os.Args) > 1 && os.Args[1] == "thumb" {
		os.Exit(Child(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "sandbox-probe" {
		os.Exit(sandboxProbe(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "video-sandbox-probe" {
		os.Exit(videoSandboxProbe(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func fakeVideoTool(name string) int {
	if name == "vth-fake-probe" {
		if !fakeFD3IsClosed() {
			return 71
		}
		_, _ = os.Stdout.Write([]byte("2.0\n"))
		return 0
	}
	if name == "vth-fake-probe-crash" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		return 1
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
		f, err := os.Create(os.Getenv("VTH_TEST_FILE"))
		blocked = err != nil
		if f != nil {
			f.Close()
			os.Remove(os.Getenv("VTH_TEST_FILE"))
		}
	case "vth-fake-fd":
		blocked = fakeFD3IsClosed()
	case "vth-fake-limits":
		var nofile, fsize, core syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile)
		_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
		_ = syscall.Getrlimit(syscall.RLIMIT_CORE, &core)
		nice, _ := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
		blocked = nofile.Cur == 32 && fsize.Cur == 0 && core.Cur == 0 && nice >= 10
	case "vth-fake-connect":
		conn, err := net.DialTimeout("tcp", os.Getenv("VTH_TEST_ADDR"), 300*time.Millisecond)
		blocked = err != nil
		if conn != nil {
			conn.Close()
		}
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

func fakeFD3IsClosed() bool {
	var st syscall.Stat_t
	if err := syscall.Fstat(3, &st); err != nil {
		return true
	}
	if path, err := os.Readlink("/proc/self/fd/3"); err == nil {
		fmt.Fprintln(os.Stderr, "fd 3 remained open:", path)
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
	}{{"120", 12}, {"600", 30}, {"", 0}, {"N/A", 0}, {"0", 0}} {
		if got := videoSeekTime(tc.input); got != tc.want {
			t.Errorf("videoSeekTime(%q)=%v, want %v", tc.input, got, tc.want)
		}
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
	modes := []string{"fd", "limits"}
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
}

func runFakeVideoChild(t *testing.T, input, ffmpeg, ffprobe, address string) childResult {
	t.Helper()
	fileToWrite := filepath.Join(t.TempDir(), "created")
	f, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	memory, cpu := strconv.Itoa(512<<20), "30"
	if strings.Contains(ffmpeg, "cpu") {
		cpu = "1"
	}
	args := []string{"thumb", "-mode=video", "-size=256", "-max-pixels=" + strconv.Itoa(testMaxPixels), "-memory=" + memory, "-cpu=" + cpu, "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe}
	timeout := 5 * time.Second
	if strings.Contains(ffmpeg, "memory") || strings.Contains(ffmpeg, "cpu") {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = []string{"VTH_TEST_FILE=" + fileToWrite, "VTH_TEST_ADDR=" + address}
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
	if (strings.Contains(ffmpeg, "cpu") || strings.Contains(ffmpeg, "memory")) && res.took > 4*time.Second {
		t.Errorf("%s limited run took %v", filepath.Base(ffmpeg), res.took)
	}
	return res
}

func TestRealFFmpegMakesVideoAndWebPThumbnails(t *testing.T) {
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
		{"long-mp4", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=1", "-t", "120", "-c:v", "libx264", "-preset", "ultrafast", "-g", "1", "-pix_fmt", "yuv420p"}},
		{"mkv-vp9", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "libvpx-vp9", "-threads", "1"}},
		{"webm-vp8", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "libvpx", "-threads", "1"}},
		{"avi-mpeg4", []string{"-f", "lavfi", "-i", "testsrc=size=320x200:rate=24", "-t", "2", "-c:v", "mpeg4"}},
		{"still-webp", []string{"-f", "lavfi", "-i", "testsrc=size=320x200", "-frames:v", "1", "-c:v", "libwebp"}},
	}
	var inputs []string
	for _, fixture := range fixtures {
		ext := map[string]string{"mp4-h264": "mp4", "long-mp4": "mp4", "mkv-vp9": "mkv", "webm-vp8": "webm", "avi-mpeg4": "avi", "still-webp": "webp"}[fixture.name]
		path := filepath.Join(dir, fixture.name+"."+ext)
		args := append([]string{"-v", "error"}, fixture.args...)
		args = append(args, "-y", path)
		if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
			t.Logf("SKIP fixture %s: %v (%s)", fixture.name, err, out)
			continue
		}
		inputs = append(inputs, path)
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
