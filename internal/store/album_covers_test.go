// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TestAlbumCoversStore covers the row's life: one row per key, oldest first, and the pending, ready, none, retry and
// reopen transitions (decision 257).
func TestAlbumCoversStore(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "covers.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.UnixMilli(1_000_000)

	insert := func(key, artist, album string, at time.Time) bool {
		t.Helper()
		var got bool
		if err := s.Write(ctx, func(tx *Tx) error {
			var err error
			got, err = tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: key, Artist: artist, Album: album, CreatedAt: at})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	if !insert("key1", "Demo Artist", "Demo Album", base) {
		t.Fatal("the first insert of key1 reports false")
	}
	if insert("key1", "Demo Artist", "Demo Album", base) {
		t.Fatal("the second insert of key1 reports true")
	}
	if !insert("key2", "Demo Artist", "Second Album", base.Add(time.Second)) {
		t.Fatal("key2 was not inserted")
	}
	if n := countAlbumCovers(t, s); n != 2 {
		t.Fatalf("rows = %d, want 2", n)
	}

	first, err := s.ClaimDueAlbumCover(ctx, base.Add(2*time.Second))
	if err != nil || first.Key != "key1" {
		t.Fatalf("first claim = %+v %v, want key1", first, err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.MarkAlbumCoverReady(ctx, first.Key, "11111111-1111-1111-1111-111111111111", "aa", 10, base.Add(2*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimDueAlbumCover(ctx, base.Add(3*time.Second))
	if err != nil || second.Key != "key2" {
		t.Fatalf("second claim = %+v %v, want key2", second, err)
	}

	// none with a retry time in the future is not due, then reopens once that time passes.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.MarkAlbumCoverNone(ctx, "key2", base.Add(time.Hour), base.Add(4*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimDueAlbumCover(ctx, base.Add(4*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claim with nothing pending = %v, want ErrNotFound", err)
	}
	if _, err := s.ClaimDueAlbumCover(ctx, base.Add(5*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a fresh none was claimed: %v", err)
	}
	var reopened bool
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		reopened, err = tx.ReopenAlbumCover(ctx, "key2", base.Add(30*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if reopened {
		t.Fatal("a none whose retry time has not passed reopened")
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		reopened, err = tx.ReopenAlbumCover(ctx, "key2", base.Add(2*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !reopened {
		t.Fatal("a none whose retry time has passed did not reopen")
	}

	// A transient retry waits for its time and keeps its attempt count.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.RetryAlbumCover(ctx, "key2", 2, base.Add(3*time.Hour), base.Add(2*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimDueAlbumCover(ctx, base.Add(2*time.Hour+time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a retry before its time was claimed: %v", err)
	}
	third, err := s.ClaimDueAlbumCover(ctx, base.Add(3*time.Hour))
	if err != nil || third.Key != "key2" || third.Attempts != 2 {
		t.Fatalf("retry claim = %+v %v, want key2 with 2 attempts", third, err)
	}
}

func countAlbumCovers(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.r.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM album_covers").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
