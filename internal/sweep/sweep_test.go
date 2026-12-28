// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
	_ "modernc.org/sqlite"
)

// TestSweepWarnsOnReservationDriftAndKeepsNumbers: a sweep that finds the reservation counter out of
// step with the uploads says so, and leaves the number alone for `selfcloud admin recount-usage`.
func TestSweepWarnsOnReservationDriftAndKeepsNumbers(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: store.Now(), UpdatedAt: store.Now()}
	if err := st.Write(ctx, func(tx *store.Tx) error { return tx.InsertAccount(ctx, acc) }); err != nil {
		t.Fatal(err)
	}
	// A reservation with no upload behind it: the drift the check must notice.
	if err := st.Write(ctx, func(tx *store.Tx) error {
		fo := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Docs", NameKey: "docs",
			CreatedAt: store.Now(), UpdatedAt: store.Now()}
		if err := tx.InsertFolder(ctx, fo, "usr_test"); err != nil {
			return err
		}
		return tx.AdjustUsage(ctx, acc.ID, fo.ID, store.UsageChange{Reserved: 7})
	}); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	sw := New(Options{Store: st, Blobs: blobs, DeleteGrace: time.Hour, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if _, err := sw.Once(ctx, store.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "recount-usage") {
		t.Errorf("sweep did not warn about the drift; log:\n%s", logs.String())
	}
	a, err := st.Account(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.ReservedBytes != 7 {
		t.Errorf("sweep changed the reserved counter to %d; it must only report", a.ReservedBytes)
	}
}

// TestSweepWarnsWhenAccountDisagreesWithItsFolders: an account whose counters differ from the sum of its folders'
// is reported by the sweep, and the sweep leaves the numbers as they are (repair is `admin recount-usage`).
func TestSweepWarnsWhenAccountDisagreesWithItsFolders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "selfcloud.db")
	st, err := store.Open(ctx, store.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: store.Now(), UpdatedAt: store.Now()}
	if err := st.Write(ctx, func(tx *store.Tx) error { return tx.InsertAccount(ctx, acc) }); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.Tx) error {
		fo := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Docs", NameKey: "docs",
			CreatedAt: store.Now(), UpdatedAt: store.Now()}
		return tx.InsertFolder(ctx, fo, "usr_test")
	}); err != nil {
		t.Fatal(err)
	}
	// The account's byte counter moves without its folders: the drift the check must notice.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE accounts SET used_bytes = used_bytes + 5 WHERE id = ?", acc.ID); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	sw := New(Options{Store: st, Blobs: blobs, DeleteGrace: time.Hour, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if _, err := sw.Once(ctx, store.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "disagree with their folders") {
		t.Errorf("sweep did not report the account against its folders; log:\n%s", logs.String())
	}
	a, err := st.Account(ctx, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.UsedBytes != 5 {
		t.Errorf("sweep changed used_bytes to %d; it must only report", a.UsedBytes)
	}
}

// TestReliefFreesEveryOldOrphan: an account near its share loses every orphan older than 24 hours, not only enough to
// cover an excess; a blob orphaned less than 24 hours ago is never taken.
func TestReliefFreesEveryOldOrphan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: store.Now(), UpdatedAt: store.Now()}
	now := store.Now()
	grace := 7 * 24 * time.Hour
	orphan := func(name string, size int64, age time.Duration) *store.Blob {
		after := now.Add(grace - age)
		return &store.Blob{ID: id.New("blb"), AccountID: acc.ID, Size: size, SHA256: name, State: store.BlobOrphan,
			DeleteAfter: &after, CreatedAt: now}
	}
	older, newer, fresh := orphan("a", 10, 72*time.Hour), orphan("b", 10, 48*time.Hour), orphan("c", 10, time.Hour)
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		for _, b := range []*store.Blob{newer, fresh, older} {
			if err := tx.InsertBlob(ctx, b); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sw := New(Options{Store: st, Blobs: blobs, DeleteGrace: grace, Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		OverShare: func(context.Context, []string) (map[string]int64, error) { return map[string]int64{acc.ID: 1}, nil }})
	res, err := sw.Once(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 2 {
		t.Errorf("removed = %d, want 2", res.Removed)
	}
	left, err := st.EarlyOrphans(ctx, acc.ID, now.Add(grace), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].ID != fresh.ID {
		t.Fatalf("orphans left = %v, want only the 1 h one", left)
	}
}

// TestReliefSkipsTheShareCheckWithoutAnEarlyOrphan: with no orphan old enough to free anywhere, relief does not ask
// which accounts are near their share; with one, it asks for exactly that account.
func TestReliefSkipsTheShareCheckWithoutAnEarlyOrphan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	grace := 72 * time.Hour
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now}
	insert := func(name string, after time.Time) {
		t.Helper()
		b := &store.Blob{ID: id.New("blb"), AccountID: acc.ID, Size: 10, SHA256: name, State: store.BlobOrphan,
			DeleteAfter: &after, CreatedAt: now}
		if err := st.Write(ctx, func(tx *store.Tx) error { return tx.InsertBlob(ctx, b) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Write(ctx, func(tx *store.Tx) error { return tx.InsertAccount(ctx, acc) }); err != nil {
		t.Fatal(err)
	}
	var asked [][]string
	sw := New(Options{Store: st, Blobs: blobs, DeleteGrace: grace, Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		OverShare: func(_ context.Context, accounts []string) (map[string]int64, error) {
			asked = append(asked, accounts)
			return nil, nil
		}})
	insert("fresh", now.Add(grace)) // orphaned just now: its grace is whole
	if _, err := sw.Once(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Fatalf("OverShare was called %d times with no early orphan, want 0", len(asked))
	}
	insert("older", now.Add(time.Hour)) // orphaned over 24 h ago
	if _, err := sw.Once(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || len(asked[0]) != 1 || asked[0][0] != acc.ID {
		t.Fatalf("OverShare calls = %v, want one call for %s", asked, acc.ID)
	}
}
