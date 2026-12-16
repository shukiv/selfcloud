// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

func fakeMediaChild(args []string) int {
	mode := ""
	marker := ""
	for _, arg := range args {
		if strings.HasPrefix(arg, "-mode=") {
			mode = strings.TrimPrefix(arg, "-mode=")
		}
		if strings.HasPrefix(arg, "-ffmpeg=") {
			marker = strings.TrimPrefix(arg, "-ffmpeg=")
		}
	}
	switch mode {
	case "media-probe":
		if _, err := os.Stat(marker + ".active"); err == nil {
			_ = os.WriteFile(marker+".probe-during", []byte("yes"), 0o600)
		}
		_, _ = os.Stdout.Write([]byte(`{"streams":[{"codec_type":"video"}],"chapters":[]}`))
	case "media-subtitles":
		if err := os.WriteFile(marker+".active", []byte("active"), 0o600); err != nil {
			return 1
		}
		time.Sleep(250 * time.Millisecond)
		_ = os.Remove(marker + ".active")
		f, err := os.OpenFile(marker+".done", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return 1
		}
		_, _ = f.Write([]byte("done\n"))
		_ = f.Close()
		_, _ = os.Stdout.Write([]byte("container"))
	default:
		return 1
	}
	return 0
}

func TestMediaQueuesSerializeExtractionAndLeaveProbeAvailable(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("test child alias requires Unix")
	}
	f := newFixture(t, 8)
	child, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "media-child-stub")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "media")
	p := f.newPool(func(o *Options) {
		o.Workers = 1
		o.Exe = alias
		o.FFmpeg = marker
		o.FFprobe = "unused"
		o.FFmpegAvailable = true
		o.FFmpegVersion = "test"
		o.VideoMaxSourceBytes = 1 << 20
		o.VideoMemoryBytes = 1 << 30
		o.VideoCPUSeconds = 10
	})
	firstBlob := f.putBlob(f.acc, []byte("first video"))
	secondBlob := f.putBlob(f.acc, []byte("second video"))
	probeBlob := f.putBlob(f.acc, []byte("probe video"))
	if _, err := p.RequestMediaContainer(f.ctx, f.acc, firstBlob, []int{0}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	active := marker + ".active"
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(active); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first extraction did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := p.RequestMediaContainer(f.ctx, f.acc, secondBlob, []int{0}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.RequestMediaProbe(f.ctx, f.acc, probeBlob, nil); err != nil {
		t.Fatal(err)
	}
	waitMediaState(t, func() (string, error) {
		a, err := p.PeekMediaProbe(f.ctx, f.acc, probeBlob)
		return a.State, err
	}, "ready")
	waitMediaState(t, func() (string, error) {
		a, err := p.PeekMediaContainer(f.ctx, f.acc, firstBlob)
		return a.State, err
	}, "ready")
	waitMediaState(t, func() (string, error) {
		a, err := p.PeekMediaContainer(f.ctx, f.acc, secondBlob)
		return a.State, err
	}, "ready")
	if _, err := os.Stat(marker + ".probe-during"); err != nil {
		t.Fatalf("probe did not complete while extraction was active: %v", err)
	}
	if _, err := os.Stat(marker + ".active"); !os.IsNotExist(err) {
		t.Fatalf("an extraction was still active after both completed: %v", err)
	}
	doneBytes, err := os.ReadFile(marker + ".done")
	if err != nil || strings.Count(string(doneBytes), "done\n") != 2 {
		t.Fatalf("extraction completions = %q, %v", doneBytes, err)
	}
}

func TestMediaProbeRetriesFailedRowsOnlyAfterRetryTime(t *testing.T) {
	f := newFixture(t, 8)
	p := f.newPool(func(o *Options) { o.Queue = 8 })
	futureBlob := f.putBlob(f.acc, []byte("future retry video"))
	pastBlob := f.putBlob(f.acc, []byte("past retry video"))
	markFailed := func(blobID string, retryAt time.Time) {
		t.Helper()
		row := &store.Derived{ID: id.New("drv"), AccountID: f.acc, BlobID: blobID, Kind: "media_subtitles",
			Converter: p.MediaConverter(), CreatedAt: time.Now()}
		if err := f.st.Write(f.ctx, func(tx *store.Tx) error {
			if _, err := tx.InsertDerivedPending(f.ctx, row); err != nil {
				return err
			}
			_, err := tx.FailDerived(f.ctx, f.acc, row.ID, "extraction failed", f.clock, 1, retryAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	markFailed(futureBlob, f.clock.Add(time.Hour))
	markFailed(pastBlob, f.clock.Add(-time.Minute))
	if ans, err := p.RequestMediaContainer(f.ctx, f.acc, futureBlob, []int{0}, nil); err != nil || ans.State != store.DerivedFailed || len(p.mediaQ.ready) != 0 {
		t.Fatalf("request before retry time = %+v, %v, queued %d", ans, err, len(p.mediaQ.ready))
	}
	if ans, err := p.RequestMediaContainer(f.ctx, f.acc, pastBlob, []int{0}, nil); err != nil || ans.State != store.DerivedPending || len(p.mediaQ.ready) != 1 {
		t.Fatalf("request after retry time = %+v, %v, queued %d", ans, err, len(p.mediaQ.ready))
	}
}

func waitMediaState(t *testing.T, state func() (string, error), want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := state()
		if err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, err := state()
	t.Fatalf("derived state = %q, %v; want %q", got, err, want)
}
