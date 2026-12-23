// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
)

// The gate runs this test under -race beside the whole suite, so the waits leave room for a loaded box.
const (
	stepWait    = 45 * time.Second
	programWait = 150 * time.Second
)

// lockedBuffer is a writer the program renders into while the test reads its screen back.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestProgramEndToEnd drives the real Bubble Tea program with real key bytes against a live loopback server: it waits
// for the home folder's listing, downloads a file with F5, makes a folder with F7, and quits with F10.
func TestProgramEndToEnd(t *testing.T) {
	s := newLiveServer(t)
	token := s.deviceToken(t)
	t.Setenv("SELFCLOUD_TOKEN", token)
	c, err := files.Dial(conn.Global{URL: s.url, Timeout: time.Minute, ConnectTimeout: 5 * time.Second,
		HeaderTimeout: 30 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d := drive{conn: c}
	ctx := context.Background()
	home, err := d.Home(ctx)
	if err != nil || home == "" {
		t.Fatalf("home = %q, %v", home, err)
	}

	data := make([]byte, 128<<10)
	rand.New(rand.NewSource(1)).Read(data)
	seed := t.TempDir()
	seedPath := filepath.Join(seed, "hello.txt")
	if err := os.WriteFile(seedPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	liveUpload(t, d, home, "/", seedPath, false)

	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local-ready.txt"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newModel(d, local{}, localDir, 100, 30)
	defer m.cancel()

	pr, pw := io.Pipe()
	var out lockedBuffer
	runCtx, cancel := context.WithTimeout(context.Background(), programWait)
	defer cancel()
	errs := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		errs <- runProgram(m,
			tea.WithInput(pr),
			tea.WithOutput(&out),
			tea.WithContext(runCtx),
			tea.WithoutSignalHandler(),
			tea.WithWindowSize(100, 30),
		)
		close(done)
	}()
	// Registered after localDir := t.TempDir(), so it runs before the TempDir cleanups: t.Cleanup runs the last
	// registered first.
	t.Cleanup(func() {
		cancel()
		_ = pw.Close()
		_ = pr.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("the program did not end within 10s of the cleanup")
		}
	})

	screen := func() string { return stripANSI(out.String()) }
	// tail is what the program drew last: screen() is the whole history, so its start is the first frame, not the end state.
	tail := func() string {
		s := screen()
		return s[max(0, len(s)-3000):]
	}
	write := func(keys string) {
		t.Helper()
		if _, err := pw.Write([]byte(keys)); err != nil {
			t.Fatalf("write %q: %v", keys, err)
		}
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(stepWait)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s within %s; last output:\n%s", what, stepWait, tail())
	}

	wait("the drive pane shows hello.txt", func() bool {
		return strings.Contains(screen(), "hello.txt")
	})

	// F5 before the local pane has listed its folder is refused ("Wait for the other pane to load"), so wait until the
	// local pane shows the marker file: its loaded frame differs from its loading frame.
	wait("the local pane shows local-ready.txt", func() bool {
		return strings.Contains(screen(), "local-ready.txt")
	})

	write("\t")
	write("\x1b[15~")
	want := append([]byte(nil), data...)
	wait("hello.txt arrives in the temp directory with the server's bytes", func() bool {
		got, err := os.ReadFile(filepath.Join(localDir, "hello.txt"))
		return err == nil && bytes.Equal(got, want)
	})
	wait("the download finishes", func() bool {
		return strings.Contains(screen(), "Copied hello.txt")
	})

	write("\x1b[18~")
	wait("the new folder dialog opens", func() bool {
		return strings.Contains(screen(), "New folder")
	})
	write("made-by-e2e")
	write("\r")
	wait("the server lists made-by-e2e", func() bool {
		items, err := d.List(ctx, home, "/")
		if err != nil {
			return false
		}
		for _, item := range items {
			if item.Name == "made-by-e2e" && item.Dir {
				return true
			}
		}
		return false
	})

	write("\x1b[21~")
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("runProgram: %v; last screen:\n%s", err, screen())
		}
	case <-time.After(stepWait):
		t.Fatalf("the program did not quit within %s; last screen:\n%s", stepWait, screen())
	}
}
