// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// withoutModified drops the one field a second upload of the same name changes, the server's modification time.
func withoutModified(out string) string {
	var kept []string
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "modified_at=") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func TestPutAndGetShowProgressOnStandardError(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	data := randomBytes(t, 2*mib)
	local := writeLocal(t, "progress.bin", data)

	off := l.run(Put, local, "--folder", l.folder)
	l.wantCode(off, 0)

	var bar bytes.Buffer
	old := newProgress
	newProgress = func(stderr io.Writer, g conn.Global, tf transferFlags, name string, total int64) progress.Sink {
		return progress.NewBar(&bar, name, total, progress.Options{Width: func() int { return 80 }})
	}
	t.Cleanup(func() { newProgress = old })

	on := l.run(Put, local, "--folder", l.folder, "--replace")
	l.wantCode(on, 0)
	if withoutModified(on.stdout) != withoutModified(off.stdout) {
		t.Errorf("put's stdout changed with progress on:\n off %q\n  on %q", off.stdout, on.stdout)
	}
	if !strings.Contains(bar.String(), "progress.bin") || !strings.HasSuffix(bar.String(), ")\n") {
		t.Errorf("the upload's stderr does not end with a finish line naming the file: %q", bar.String())
	}

	newProgress = old
	dest := t.TempDir()
	nodeID := valueOfLine(t, on.stdout, "id=")
	gotOff := l.run(Get, nodeID, dest)
	l.wantCode(gotOff, 0)

	bar.Reset()
	newProgress = func(stderr io.Writer, g conn.Global, tf transferFlags, name string, total int64) progress.Sink {
		return progress.NewBar(&bar, name, total, progress.Options{Width: func() int { return 80 }})
	}
	gotOn := l.run(Get, nodeID, dest, "--overwrite")
	l.wantCode(gotOn, 0)
	if gotOn.stdout != gotOff.stdout {
		t.Errorf("get's stdout changed with progress on:\n off %q\n  on %q", gotOff.stdout, gotOn.stdout)
	}
	if !strings.Contains(bar.String(), "progress.bin") || !strings.HasSuffix(bar.String(), ")\n") {
		t.Errorf("the download's stderr does not end with a finish line naming the file: %q", bar.String())
	}
}

func TestProgressIsOffWithoutATerminalOrWithJSONOrQuiet(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	data := randomBytes(t, mib)
	local := writeLocal(t, "quiet.bin", data)

	oldTerm := IsTerminal
	t.Cleanup(func() { IsTerminal = oldTerm })

	IsTerminal = func(io.Reader) bool { return false }
	plain := l.run(Put, local, "--folder", l.folder)
	l.wantCode(plain, 0)
	if strings.Contains(plain.stderr, "\r") {
		t.Errorf("a stream that is not a terminal got a progress line: %q", plain.stderr)
	}

	IsTerminal = func(io.Reader) bool { return true }
	asJSON := l.run(Put, local, "--folder", l.folder, "--replace", "--json")
	l.wantCode(asJSON, 0)
	if strings.Contains(asJSON.stderr, "\r") {
		t.Errorf("--json got a progress line: %q", asJSON.stderr)
	}
	quiet := l.run(Put, local, "--folder", l.folder, "--replace", "--quiet")
	l.wantCode(quiet, 0)
	if strings.Contains(quiet.stderr, "\r") {
		t.Errorf("--quiet got a progress line: %q", quiet.stderr)
	}

	dest := t.TempDir()
	nodeID := valueOfLine(t, plain.stdout, "id=")
	getJSON := l.run(Get, nodeID, dest, "--json")
	l.wantCode(getJSON, 0)
	if strings.Contains(getJSON.stderr, "\r") {
		t.Errorf("get --json got a progress line: %q", getJSON.stderr)
	}
	getQuiet := l.run(Get, nodeID, dest, "--overwrite", "--quiet")
	l.wantCode(getQuiet, 0)
	if strings.Contains(getQuiet.stderr, "\r") {
		t.Errorf("get --quiet got a progress line: %q", getQuiet.stderr)
	}
}

// cancelAfterSink is a progress sink that stops the transfer once more than limit bytes have moved.
type cancelAfterSink struct {
	mu       sync.Mutex
	added    int64
	limit    int64
	cancel   context.CancelFunc
	stopped  bool
	finished bool
}

func (s *cancelAfterSink) Set(int64) {}

func (s *cancelAfterSink) Add(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added += n
	if s.cancel != nil && s.added > s.limit {
		s.cancel()
		s.cancel = nil
	}
}

func (s *cancelAfterSink) Finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = true
}

func (s *cancelAfterSink) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
}

func TestCtrlCStopsAnUploadAndResumeFinishes(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	data := randomBytes(t, 3*mib)
	local := writeLocal(t, "interrupted.bin", data)

	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	oldProgress := newProgress
	sink := &cancelAfterSink{limit: mib, cancel: cancel}
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	newProgress = func(io.Writer, conn.Global, transferFlags, string, int64) progress.Sink { return sink }
	t.Cleanup(func() {
		notifyContext = oldNotify
		newProgress = oldProgress
		cancel()
	})

	res := l.run(Put, local, "--folder", l.folder, "--piece-size", "1MiB")
	l.wantCode(res, 130)
	if !strings.Contains(res.stderr, "stopped") || !strings.Contains(res.stderr, "put --resume upl_") {
		t.Fatalf("the stopped upload does not say it stopped and how to go on: %q", res.stderr)
	}
	upl := uploadIDIn(t, res.stderr)
	rec, err := loadUploadRecord(upl)
	if err != nil {
		t.Fatalf("the stopped upload's record was not kept: %v", err)
	}
	if rec.Sent < mib {
		t.Errorf("the kept record says %d bytes, want at least %d", rec.Sent, mib)
	}
	if !sink.stopped {
		t.Error("the progress sink's Stop was not called")
	}

	notifyContext = func() (context.Context, context.CancelFunc) {
		return context.WithCancel(context.Background())
	}
	newProgress = oldProgress
	resumed := l.run(Put, "--resume", upl, "--piece-size", "1MiB")
	l.wantCode(resumed, 0)
	if got := l.content(valueOfLine(t, resumed.stdout, "id=")); sha(got) != sha(data) {
		t.Fatal("the resumed upload differs from the local file")
	}
}

func TestCtrlCDownloadKeepsThePartAndGetFinishes(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	data := randomBytes(t, 3*mib)
	nodeID := l.upload("/", "interrupted.bin", data, "fail")
	dest := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	oldProgress := newProgress
	sink := &cancelAfterSink{limit: mib, cancel: cancel}
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	newProgress = func(io.Writer, conn.Global, transferFlags, string, int64) progress.Sink { return sink }
	t.Cleanup(func() {
		notifyContext = oldNotify
		newProgress = oldProgress
		cancel()
	})

	res := l.run(Get, nodeID, dest, "--piece-size", "1MiB")
	l.wantCode(res, 130)
	if !strings.Contains(res.stderr, "stopped") || !strings.Contains(res.stderr, "the part file is kept") {
		t.Fatalf("the stopped download does not say it stopped and kept the part: %q", res.stderr)
	}
	part := filepath.Join(dest, "interrupted.bin.part")
	if fi, err := os.Stat(part); err != nil || fi.Size() == 0 {
		t.Fatalf("the part file was not kept: %v", err)
	}
	if records := downloadRecords(t); len(records) != 1 {
		t.Fatalf("the download's record was not kept: %v", records)
	}
	if !sink.stopped {
		t.Error("the progress sink's Stop was not called")
	}

	notifyContext = func() (context.Context, context.CancelFunc) {
		return context.WithCancel(context.Background())
	}
	newProgress = oldProgress
	again := l.run(Get, nodeID, dest, "--piece-size", "1MiB")
	l.wantCode(again, 0)
	got, err := os.ReadFile(filepath.Join(dest, "interrupted.bin"))
	if err != nil || sha(got) != sha(data) {
		t.Fatalf("the finished download differs from the server's bytes: %v", err)
	}
}
