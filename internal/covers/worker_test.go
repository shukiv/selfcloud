// SPDX-License-Identifier: AGPL-3.0-or-later

package covers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/store"
)

type fakeLookup struct {
	mbid      string
	img       []byte
	findErr   error
	frontErr  error
	finds     atomic.Int64
	fronts    atomic.Int64
	afterFind func()
}

func (f *fakeLookup) Find(context.Context, string, string) (string, error) {
	f.finds.Add(1)
	if f.afterFind != nil {
		f.afterFind()
	}
	return f.mbid, f.findErr
}

func (f *fakeLookup) Front(context.Context, string) ([]byte, error) {
	f.fronts.Add(1)
	return f.img, f.frontErr
}

func fakeReencode(_ context.Context, src *os.File, _ int, out io.Writer) error {
	_, err := io.Copy(out, src)
	return err
}

func workerFixture(t *testing.T, lookup Lookup) (*Worker, *store.Store, time.Time) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	s, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "covers.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.UnixMilli(2_000_000)
	w := NewWorker(WorkerOptions{Store: s, Dir: filepath.Join(dir, "album-covers"), Enabled: func() bool { return true },
		Lookup: lookup, Reencode: fakeReencode, Now: func() time.Time { return now }})
	return w, s, now
}

func insertCover(t *testing.T, s *store.Store, now time.Time) {
	t.Helper()
	if err := s.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.InsertAlbumCoverPending(context.Background(), &store.AlbumCover{
			Key: Key("Demo Artist", "Demo Album"), AccountID: "acc_test", Artist: "Demo Artist", Album: "Demo Album", CreatedAt: now})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func processOne(t *testing.T, w *Worker, s *store.Store, now time.Time) *store.AlbumCover {
	t.Helper()
	row, err := s.ClaimDueAlbumCover(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	w.process(context.Background(), row)
	got, err := s.AlbumCoverByKey(context.Background(), row.AccountID, row.Key)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestWorkerFindsACover(t *testing.T) {
	t.Parallel()
	lookup := &fakeLookup{mbid: "11111111-1111-1111-1111-111111111111", img: []byte("image")}
	w, s, now := workerFixture(t, lookup)
	insertCover(t, s, now)
	got := processOne(t, w, s, now)
	if got.State != store.AlbumCoverReady || got.MBID != lookup.mbid {
		t.Fatalf("row = %+v, want ready with the mbid", got)
	}
	sum := sha256.Sum256([]byte("image"))
	want := hex.EncodeToString(sum[:])
	if got.SHA256 != want {
		t.Fatalf("sha256 = %q, want %q", got.SHA256, want)
	}
	if b, err := os.ReadFile(filepath.Join(w.o.Dir, want+".jpg")); err != nil || string(b) != "image" {
		t.Fatalf("cover file = %q %v", b, err)
	}
}

func TestWorkerLogsDoNotContainSearchTextOrMBID(t *testing.T) {
	t.Parallel()
	const mbid = "11111111-1111-1111-1111-111111111111"
	allowed := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	t.Run("failed search", func(t *testing.T) {
		var logs bytes.Buffer
		client := NewClient(Options{MusicBrainzURL: closedURL, CoverArtURL: closedURL,
			AllowHTTP: true, Allow: allowed, Every: time.Millisecond})
		w, s, now := workerFixture(t, client)
		w.o.Log = slog.New(slog.NewTextHandler(&logs, nil))
		insertCover(t, s, now)
		processOne(t, w, s, now)
		if got := logs.String(); strings.Contains(got, "Demo Artist") || strings.Contains(got, "Demo Album") || strings.Contains(got, mbid) {
			t.Fatalf("worker log contains search data: %s", got)
		}
	})

	t.Run("failed front lookup", func(t *testing.T) {
		music := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"release-groups":[{"id":"`+mbid+`","score":99}]}`)
		}))
		defer music.Close()
		var logs bytes.Buffer
		client := NewClient(Options{MusicBrainzURL: music.URL, CoverArtURL: closedURL,
			AllowHTTP: true, Allow: allowed, Every: time.Millisecond})
		w, s, now := workerFixture(t, client)
		w.o.Log = slog.New(slog.NewTextHandler(&logs, nil))
		insertCover(t, s, now)
		processOne(t, w, s, now)
		if got := logs.String(); strings.Contains(got, "Demo Artist") || strings.Contains(got, "Demo Album") || strings.Contains(got, mbid) {
			t.Fatalf("worker log contains search data: %s", got)
		}
	})
}

func TestWorkerMisses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		lookup *fakeLookup
	}{
		{"not found", &fakeLookup{findErr: ErrNotFound}},
		{"unusable", &fakeLookup{mbid: "11111111-1111-1111-1111-111111111111", frontErr: ErrUnusable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, s, now := workerFixture(t, tc.lookup)
			insertCover(t, s, now)
			got := processOne(t, w, s, now)
			if got.State != store.AlbumCoverNone {
				t.Fatalf("state = %q, want none", got.State)
			}
			if want := now.Add(30 * 24 * time.Hour); !got.RetryAt.Equal(want) {
				t.Fatalf("retry_at = %v, want %v", got.RetryAt, want)
			}
		})
	}
}

func TestWorkerReencodeTimeoutRetriesButUnusableDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		state string
		wait  time.Duration
	}{
		{name: "timeout", err: derived.ErrReencodeTimeout, state: store.AlbumCoverPending, wait: time.Minute},
		{name: "unusable", err: derived.ErrUnusableReencode, state: store.AlbumCoverNone, wait: 30 * 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookup := &fakeLookup{mbid: "11111111-1111-1111-1111-111111111111", img: []byte("image")}
			w, s, now := workerFixture(t, lookup)
			w.o.Reencode = func(context.Context, *os.File, int, io.Writer) error { return tc.err }
			insertCover(t, s, now)
			got := processOne(t, w, s, now)
			if got.State != tc.state || !got.RetryAt.Equal(now.Add(tc.wait)) {
				t.Fatalf("row = %+v, want %s with retry after %v", got, tc.state, tc.wait)
			}
			if tc.state == store.AlbumCoverPending && got.Attempts != 1 {
				t.Errorf("attempts = %d, want 1", got.Attempts)
			}
		})
	}
}

func TestWorkerRetriesThenGivesUp(t *testing.T) {
	t.Parallel()
	lookup := &fakeLookup{findErr: errors.New("the service is down")}
	w, s, now := workerFixture(t, lookup)
	insertCover(t, s, now)
	got := processOne(t, w, s, now)
	if got.State != store.AlbumCoverPending || got.Attempts != 1 || !got.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("first failure = %+v, want pending, 1 attempt, one minute", got)
	}

	// The next process runs at the retry time, and the fifth failure gives up.
	for i := 2; i <= 4; i++ {
		if got.State != store.AlbumCoverPending {
			t.Fatalf("attempt %d: state = %q", i, got.State)
		}
		got = processOne(t, w, s, got.RetryAt)
		if got.Attempts != i {
			t.Fatalf("attempt %d: attempts = %d", i, got.Attempts)
		}
	}
	got = processOne(t, w, s, got.RetryAt)
	if got.State != store.AlbumCoverNone || !got.RetryAt.Equal(got.UpdatedAt.Add(24*time.Hour)) {
		t.Fatalf("fifth failure = %+v, want none for a day", got)
	}
}

func TestWorkerDoesNothingWhileOff(t *testing.T) {
	t.Parallel()
	lookup := &fakeLookup{}
	w, _, _ := workerFixture(t, lookup)
	w.o.Enabled = func() bool { return false }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	w.Run(ctx)
	if n := lookup.finds.Load(); n != 0 {
		t.Fatalf("Lookup called %d times while the setting is off", n)
	}
}

func TestWorkerSettingOffBetweenLookupsSkipsFront(t *testing.T) {
	t.Parallel()
	enabled := true
	lookup := &fakeLookup{mbid: "11111111-1111-1111-1111-111111111111", afterFind: func() { enabled = false }}
	w, s, now := workerFixture(t, lookup)
	w.o.Enabled = func() bool { return enabled }
	insertCover(t, s, now)
	got := processOne(t, w, s, now)
	if lookup.fronts.Load() != 0 || got.State != store.AlbumCoverPending {
		t.Fatalf("front calls = %d, row = %+v; want no front lookup and pending row", lookup.fronts.Load(), got)
	}
}

func TestWorkerRejectsNilReencoder(t *testing.T) {
	t.Parallel()
	lookup := &fakeLookup{mbid: "11111111-1111-1111-1111-111111111111", img: []byte("image")}
	w, s, now := workerFixture(t, lookup)
	w.o.Reencode = nil
	insertCover(t, s, now)
	got := processOne(t, w, s, now)
	if got.State != store.AlbumCoverPending || got.Attempts != 1 {
		t.Fatalf("row after missing re-encoder = %+v, want transient retry", got)
	}
	files, err := filepath.Glob(filepath.Join(w.o.Dir, "*.jpg"))
	if err != nil || len(files) != 0 {
		t.Fatalf("fetched image was stored without re-encoding: files=%v err=%v", files, err)
	}
}

func TestWorkerCleansTemporaryFilesAtStart(t *testing.T) {
	t.Parallel()
	w, _, _ := workerFixture(t, &fakeLookup{})
	w.o.Enabled = func() bool { return false }
	tmp := filepath.Join(w.o.Dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(tmp, "src-abandoned.img"):        "partial",
		filepath.Join(w.o.Dir, ".cover-abandoned.jpg"): "partial",
		filepath.Join(w.o.Dir, "kept.jpg"):             "complete",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.Run(ctx)
	for _, path := range []string{filepath.Join(tmp, "src-abandoned.img"), filepath.Join(w.o.Dir, ".cover-abandoned.jpg")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("temporary file remains at %s: %v", path, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(w.o.Dir, "kept.jpg")); err != nil || string(b) != "complete" {
		t.Fatalf("complete cover was removed: %q %v", b, err)
	}
}
