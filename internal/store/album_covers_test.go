// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TestAlbumCoversStore covers the row's life: one row per key, oldest first, and the pending, ready, none, retry and
// reopen transitions (decision 257).
func TestAlbumCoversStore(t *testing.T) {
	t.Parallel()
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
			got, err = tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: key, AccountID: "acc_test", Artist: artist,
				Album: album, CreatedAt: at})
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
		_, err := tx.MarkAlbumCoverReady(ctx, first.AccountID, first.Key, "11111111-1111-1111-1111-111111111111",
			"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 10, base.Add(2*time.Second))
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
		_, err := tx.MarkAlbumCoverNone(ctx, "acc_test", "key2", base.Add(time.Hour), base.Add(4*time.Second))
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
		reopened, err = tx.ReopenAlbumCover(ctx, "acc_test", "key2", base.Add(30*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if reopened {
		t.Fatal("a none whose retry time has not passed reopened")
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		reopened, err = tx.ReopenAlbumCover(ctx, "acc_test", "key2", base.Add(2*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !reopened {
		t.Fatal("a none whose retry time has passed did not reopen")
	}

	// A transient retry waits for its time and keeps its attempt count.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.RetryAlbumCover(ctx, "acc_test", "key2", 2, base.Add(3*time.Hour), base.Add(2*time.Hour))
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

// TestAlbumCoverMigrationKeepsRows fails before migration 0067 because the composite primary key does not exist.
func TestAlbumCoverMigrationKeepsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "album-covers-v66.db")
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", dsn(path, []string{"busy_timeout(10000)", "foreign_keys(1)", "journal_mode(WAL)"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := old.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	for _, m := range migs[:66] {
		exec(m.sql)
		exec("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)", m.version, m.name)
	}
	exec(`INSERT INTO album_covers (key, account_id, artist, album, state, attempts, created_at, updated_at)
		VALUES ('pair-key', 'acc_first', 'Artist', 'Album', 'none', 0, 10, 20)`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	row, err := s.AlbumCoverByKey(ctx, "acc_first", "pair-key")
	if err != nil || row.State != AlbumCoverNone || row.AccountID != "acc_first" {
		t.Fatalf("migrated row = %+v, %v", row, err)
	}
	if _, err := s.AlbumCoverByKey(ctx, "acc_other", "pair-key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other account lookup = %v, want ErrNotFound", err)
	}
}

// TestDeleteAccountRemovesAlbumCovers fails before the explicit deletion because album_covers has no account foreign key.
func TestDeleteAccountRemovesAlbumCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "album-covers-delete.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, accountID := range []string{"acc_delete", "acc_keep"} {
			if _, err := tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: "same-pair", AccountID: accountID,
				Artist: "Artist", Album: "Album", CreatedAt: Now()}); err != nil {
				return err
			}
		}
		return tx.DeleteAccount(ctx, "acc_delete")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AlbumCoverByKey(ctx, "acc_delete", "same-pair"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted account cover row = %v, want ErrNotFound", err)
	}
	if _, err := s.AlbumCoverByKey(ctx, "acc_keep", "same-pair"); err != nil {
		t.Fatalf("other account cover row was removed: %v", err)
	}
}

func TestAlbumCoverQueueCaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "covers-caps.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	seed := func(account string, count int) {
		t.Helper()
		if _, err := s.w.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO album_covers (key, account_id, artist, album, state, attempts, created_at, updated_at)
			SELECT printf('seed-%s-%04d', ?, i), ?, 'Demo Artist', printf('Demo Album %d', i), 'pending', 0, i, i FROM n`,
			count, account, account); err != nil {
			t.Fatal(err)
		}
	}

	seed("acc_one", AlbumCoverAccountPendingLimit)
	if full, err := s.AlbumCoverQueueFull(ctx, "acc_one", "account-over-cap"); err != nil || !full {
		t.Fatalf("account preflight = %v, %v; want full", full, err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: "account-over-cap", AccountID: "acc_one",
			Artist: "Demo Artist", Album: "Demo Album", CreatedAt: Now()})
		return err
	}); !errors.Is(err, ErrAlbumCoverQueueFull) {
		t.Fatalf("account cap error = %v, want ErrAlbumCoverQueueFull", err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		inserted, err := tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: "seed-acc_one-0001", AccountID: "acc_one",
			Artist: "Demo Artist", Album: "Demo Album", CreatedAt: Now()})
		if err == nil && inserted {
			t.Error("existing key was reported inserted while the queue was full")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seed("acc_many", AlbumCoverPendingLimit-AlbumCoverAccountPendingLimit)
	if full, err := s.AlbumCoverQueueFull(ctx, "acc_other", "total-over-cap"); err != nil || !full {
		t.Fatalf("global preflight = %v, %v; want full", full, err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertAlbumCoverPending(ctx, &AlbumCover{Key: "total-over-cap", AccountID: "acc_other",
			Artist: "Demo Artist", Album: "Demo Album", CreatedAt: Now()})
		return err
	}); !errors.Is(err, ErrAlbumCoverQueueFull) {
		t.Fatalf("total cap error = %v, want ErrAlbumCoverQueueFull", err)
	}
	if _, err := s.w.ExecContext(ctx, `INSERT INTO album_covers
		(key, account_id, artist, album, state, sha256, attempts, created_at, updated_at)
		VALUES ('bad-sha', 'acc_other', 'Demo Artist', 'Demo Album', 'ready', 'not-a-sha256', 0, 1, 1)`); err == nil {
		t.Fatal("migration accepted an invalid SHA-256")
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
