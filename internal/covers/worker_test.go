// SPDX-License-Identifier: AGPL-3.0-or-later

package covers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

type fakeLookup struct {
	mbid     string
	img      []byte
	findErr  error
	frontErr error
	finds    atomic.Int64
}

func (f *fakeLookup) Find(context.Context, string, string) (string, error) {
	f.finds.Add(1)
	return f.mbid, f.findErr
}

func (f *fakeLookup) Front(context.Context, string) ([]byte, error) {
	return f.img, f.frontErr
}

func fakeReencode(_ context.Context, _ *os.File, _ int, out io.Writer) error {
	_, err := io.WriteString(out, "jpegdata")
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
			Key: Key("Demo Artist", "Demo Album"), Artist: "Demo Artist", Album: "Demo Album", CreatedAt: now})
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
	got, err := s.AlbumCoverByKey(context.Background(), row.Key)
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
	sum := sha256.Sum256([]byte("jpegdata"))
	want := hex.EncodeToString(sum[:])
	if got.SHA256 != want {
		t.Fatalf("sha256 = %q, want %q", got.SHA256, want)
	}
	if b, err := os.ReadFile(filepath.Join(w.o.Dir, want+".jpg")); err != nil || string(b) != "jpegdata" {
		t.Fatalf("cover file = %q %v", b, err)
	}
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
