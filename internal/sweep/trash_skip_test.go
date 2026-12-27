// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// trashSkipFixture opens a store with three trash roots past the retention, oldest first, and returns
// the sweeper, the roots' ids in that order and the database path.
func trashSkipFixture(t *testing.T) (*Sweeper, *store.Store, string, []string, time.Time) {
	t.Helper()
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
	folder := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Docs", NameKey: "docs",
		CreatedAt: store.Now(), UpdatedAt: store.Now()}
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		return tx.InsertFolder(ctx, folder, "usr_test")
	}); err != nil {
		t.Fatal(err)
	}
	root, err := st.RootNode(ctx, acc.ID, folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	var ids []string
	for i, name := range []string{"a.txt", "b.txt", "c.txt"} {
		trashed := now.Add(-time.Duration(60-i) * 24 * time.Hour) // a is the oldest
		n := &store.Node{ID: id.New("nod"), AccountID: acc.ID, FolderID: folder.ID, ParentID: root.ID, Name: name, NameKey: name,
			Kind: store.KindFile, CreatedAt: trashed, ModifiedAt: trashed, CreatedBy: "usr_test", ModifiedBy: "usr_test"}
		if err := st.Write(ctx, func(tx *store.Tx) error {
			if err := tx.InsertNode(ctx, n); err != nil {
				return err
			}
			return tx.TrashNode(ctx, acc.ID, n.ID, "usr_test", trashed)
		}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, n.ID)
	}
	sw := New(Options{Store: st, Blobs: blobs, TrashRetention: 30 * 24 * time.Hour})
	return sw, st, path, ids, now
}

// refuseAuditFor makes the purge of one node fail: a trigger, made through a second connection to the same
// database file, aborts the audit entry that the node's purge writes, so its transaction rolls back.
func refuseAuditFor(t *testing.T, path, nodeID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// SQLite takes no bound parameter inside a trigger body, so the trigger reads the ids from a table.
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS refuse_purge(target TEXT PRIMARY KEY)`,
		`CREATE TRIGGER IF NOT EXISTS refuse_purge_audit BEFORE INSERT ON audit_log
			WHEN NEW.target IN (SELECT target FROM refuse_purge)
			BEGIN SELECT RAISE(ABORT, 'forced purge failure'); END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO refuse_purge(target) VALUES (?)`, nodeID); err != nil {
		t.Fatal(err)
	}
}

func nodeGone(t *testing.T, st *store.Store, acc, nodeID string) bool {
	t.Helper()
	_, err := st.Node(context.Background(), acc, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return errors.Is(err, store.ErrNotFound)
}

// TestPurgeTrashGoesOnPastARootThatFails: the middle of three expired roots cannot be purged. The other two
// are purged, the failure is counted, and the pass returns no error.
func TestPurgeTrashGoesOnPastARootThatFails(t *testing.T) {
	ctx := context.Background()
	sw, st, path, ids, now := trashSkipFixture(t)
	due, err := st.ExpiredTrash(ctx, now.Add(-30*24*time.Hour), 10)
	if err != nil || len(due) != 3 {
		t.Fatalf("listing = %d roots, %v", len(due), err)
	}
	acc := due[0].AccountID
	refuseAuditFor(t, path, ids[1])

	purged, failed, err := sw.purgeTrash(ctx, now)
	if err != nil || purged != 2 || failed != 1 {
		t.Fatalf("purgeTrash = %d purged, %d failed, %v; want 2, 1, nil", purged, failed, err)
	}
	if !nodeGone(t, st, acc, ids[0]) || !nodeGone(t, st, acc, ids[2]) {
		t.Error("a root around the failing one was not purged")
	}
	if nodeGone(t, st, acc, ids[1]) {
		t.Error("the failing root was purged")
	}
}

// TestPurgeTrashStopsOnACancelledContext: a cancelled context ends the pass with its error.
func TestPurgeTrashStopsOnACancelledContext(t *testing.T) {
	sw, _, _, _, now := trashSkipFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	purged, failed, err := sw.purgeTrash(ctx, now)
	if !errors.Is(err, context.Canceled) || purged != 0 || failed != 0 {
		t.Fatalf("purgeTrash = %d, %d, %v; want 0, 0, context.Canceled", purged, failed, err)
	}
}

// TestPurgeTrashNotFoundIsNotAFailure: a root restored after the listing is skipped without a count.
func TestPurgeTrashNotFoundIsNotAFailure(t *testing.T) {
	ctx := context.Background()
	sw, st, _, ids, now := trashSkipFixture(t)
	due, err := st.ExpiredTrash(ctx, now.Add(-30*24*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.Tx) error { return tx.Untrash(ctx, due[0].AccountID, ids[1]) }); err != nil {
		t.Fatal(err)
	}
	purged, failed, err := sw.purgeTrash(ctx, now)
	if err != nil || purged != 2 || failed != 0 {
		t.Fatalf("purgeTrash = %d purged, %d failed, %v; want 2, 0, nil", purged, failed, err)
	}
}
