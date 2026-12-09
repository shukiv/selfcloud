// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// A shutdown that stops a job in progress records nothing. The child is killed by the cancelled context, so it exits
// by a signal: that is the outcome a host condition would give, and it must not be written as a failure.
//
// The child is a script that blocks, not a real decode: a real decode can end on its own before the cancel arrives, by
// finishing or by reaching the child's memory limit, and then the shutdown is not what stopped it.
func TestShutdownDuringADecodeRecordsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 8)
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	exe := filepath.Join(dir, "decode.sh")
	script := fmt.Sprintf("#!/bin/sh\n: > %q\nexec /bin/sleep 30\n", started)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.pool = f.newPool(func(o *Options) { o.Exe = exe })
	bl := f.putBlob(f.acc, samplePNG(t, 64, 64))
	f.request(f.acc, bl, 256)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	// The child writes its marker before it blocks, so the cancel only comes once it is surely running. The poll has a
	// deadline so a child that never starts fails the test instead of hanging it.
	cancelled := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(started); err == nil {
				cancel()
				cancelled <- nil
				return
			}
			if time.Now().After(deadline) {
				cancel()
				cancelled <- errors.New("the child did not start")
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	<-f.pool.q.ready // the token that goes with the job, as a worker takes it
	j, ok := f.pool.q.pop()
	if !ok {
		t.Fatal("no job queued")
	}
	f.pool.safeProcess(ctx, j)
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	if d := f.stateOn(f.pool, f.acc, bl, 256); d != nil && d.State == store.DerivedFailed {
		t.Fatalf("a shutdown recorded a failure: %+v", d)
	}
	failed, err := f.st.DerivedCount(f.ctx, store.DerivedFailed)
	if err != nil {
		t.Fatal(err)
	}
	if failed != 0 {
		t.Fatalf("%d failed rows after a shutdown", failed)
	}
}

func TestTimeoutKillsTheChildProcessGroup(t *testing.T) {
	setChildSubreaper(t)
	f := newFixture(t, 8)
	dir := t.TempDir()
	started, childPID := filepath.Join(dir, "started"), filepath.Join(dir, "child-pid")
	exe := filepath.Join(dir, "decode.sh")
	script := fmt.Sprintf("#!/bin/sh\n/bin/sleep 30 &\necho $! > %q\n: > %q\nwait\n", childPID, started)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.newPool(func(o *Options) {
		o.Exe = exe
		o.Timeout = time.Second
		o.VideoMaxSourceBytes = 50 << 20
		o.VideoCPUSeconds = 30
		o.VideoMemoryBytes = 512 << 20
		o.FFmpeg = "/usr/bin/ffmpeg"
		o.FFprobe = "/usr/bin/ffprobe"
	})
	blobID := f.putBlob(f.acc, samplePNG(t, 64, 64))
	if _, err := p.RequestVideo(f.ctx, f.acc, blobID, 256, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("decoder did not start: %v", err)
	}
	d, err := f.cache.Lookup(f.ctx, f.acc, blobID, Kind(256), p.VideoConverter())
	if err != nil {
		t.Fatal(err)
	}
	if d == nil || d.State != store.DerivedFailed || d.Error != msgTimeout || d.Attempts != 1 || d.RetryAt.IsZero() {
		t.Fatalf("timeout row: %+v", d)
	}
	data, err := os.ReadFile(childPID)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		e := syscall.Kill(pid, 0)
		if errors.Is(e, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d remains after process-group timeout", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVideoTimeoutIsRetriedThenSticky(t *testing.T) {
	f := newFixture(t, 8)
	exe := filepath.Join(t.TempDir(), "decode.sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.newPool(func(o *Options) {
		o.Exe = exe
		o.Timeout = time.Second
		o.VideoMaxSourceBytes = 50 << 20
		o.VideoCPUSeconds = 30
		o.VideoMemoryBytes = 512 << 20
		o.FFmpeg = "/usr/bin/ffmpeg"
		o.FFprobe = "/usr/bin/ffprobe"
	})
	blobID := f.putBlob(f.acc, samplePNG(t, 64, 64))
	if _, err := p.RequestVideo(f.ctx, f.acc, blobID, 256, nil); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		f.runOn(p)
		d, err := f.cache.Lookup(f.ctx, f.acc, blobID, Kind(256), p.VideoConverter())
		if err != nil {
			t.Fatal(err)
		}
		if d == nil || d.State != store.DerivedFailed || d.Attempts != attempt {
			t.Fatalf("after timeout %d: %+v", attempt, d)
		}
		if attempt < maxAttempts {
			if d.Error != msgTimeout || d.RetryAt.IsZero() {
				t.Fatalf("after timeout %d, RetryAt is zero", attempt)
			}
			f.clock = d.RetryAt.Add(time.Second)
			if a, err := p.RequestVideo(f.ctx, f.acc, blobID, 256, nil); err != nil || a.State != store.DerivedPending || p.queuedJobs() != 1 {
				t.Fatalf("retry after timeout %d: %+v, %v, queued %d", attempt, a, err, p.queuedJobs())
			}
			continue
		}
		if !strings.Contains(d.Error, "gave up after 3 attempts") || !strings.Contains(d.Error, msgTimeout) || !d.RetryAt.IsZero() {
			t.Fatalf("after third timeout: %+v; want sticky failure", d)
		}
	}
}

func TestVideoCorruptChildIsStickyAfterOneRun(t *testing.T) {
	f := newFixture(t, 8)
	exe := filepath.Join(t.TempDir(), "decode.sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 65\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.newPool(func(o *Options) {
		o.Exe = exe
		o.Timeout = time.Second
		o.VideoMaxSourceBytes = 50 << 20
		o.VideoCPUSeconds = 30
		o.VideoMemoryBytes = 512 << 20
		o.FFmpeg = "/usr/bin/ffmpeg"
		o.FFprobe = "/usr/bin/ffprobe"
	})
	blobID := f.putBlob(f.acc, samplePNG(t, 64, 64))
	if _, err := p.RequestVideo(f.ctx, f.acc, blobID, 256, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	d, err := f.cache.Lookup(f.ctx, f.acc, blobID, Kind(256), p.VideoConverter())
	if err != nil {
		t.Fatal(err)
	}
	if d == nil || d.State != store.DerivedFailed || d.Error != msgCorrupt || d.Attempts != 1 || !d.RetryAt.IsZero() {
		t.Fatalf("corrupt child row: %+v; want sticky failure after one run", d)
	}
}

func TestRunArgsKillsSameGroupGrandchildAfterSuccess(t *testing.T) {
	setChildSubreaper(t)
	f := newFixture(t, 8)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child-pid")
	exe := filepath.Join(dir, "decode.sh")
	script := fmt.Sprintf("#!/bin/sh\n/bin/sleep 30 >/dev/null 2>&1 </dev/null &\necho $! > %q\nexit 0\n", pidFile)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.newPool(func(o *Options) {
		o.Exe = exe
		o.Timeout = 5 * time.Second
	})
	src, err := os.OpenFile(filepath.Join(dir, "input"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	code, err := p.runArgs(f.ctx, src, io.Discard, io.Discard, nil)
	if err != nil || code != thumb.ExitOK {
		t.Fatalf("successful child run returned code %d and error %v", code, err)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("grandchild %d still exists after successful runArgs: %v", pid, err)
	}
}
