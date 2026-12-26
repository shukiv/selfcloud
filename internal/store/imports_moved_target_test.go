// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// movedTargetStore opens a store with two folders, fld_a and fld_b (each with a root), a directory nod_d in fld_a, a third
// folder fld_c, and a paused import into nod_d. The import has a staging folder with one staged file, an archive
// reservation of 100 bytes and an entry reservation of 50, both held against the staging folder.
func movedTargetStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "moved.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	setup := []string{
		`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_a', 'A', 'active', 0, 0)`,
		`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_a', 'acc_a', 'A', 'a', 0, 0)`,
		`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_b', 'acc_a', 'B', 'b', 0, 0)`,
		`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_c', 'acc_a', 'C', 'c', 0, 0)`,
		`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_ra', 'acc_a', 'fld_a', NULL, '', '', 'dir', 0, 0)`,
		`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_rb', 'acc_a', 'fld_b', NULL, '', '', 'dir', 0, 0)`,
		`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_rc', 'acc_a', 'fld_c', NULL, '', '', 'dir', 0, 0)`,
		`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_d', 'acc_a', 'fld_a', 'nod_ra', 'D', 'd', 'dir', 0, 0)`,
	}
	for _, q := range setup {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	err = s.Write(ctx, func(tx *Tx) error {
		now := time.Unix(1000, 0)
		if err := tx.CreateStagingFolder(ctx, "acc_a", "fld_stg", "nod_stg", now); err != nil {
			return err
		}
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_staged', 'acc_a', 'fld_stg', 'nod_stg', 'x', 'x', 'dir', 0, 0)`); err != nil {
			return err
		}
		if err := tx.InsertImport(ctx, &Import{ID: "imp_1", JobID: "job_1", AccountID: "acc_a", UserID: "usr_1", Source: SourceArchive,
			FolderID: "fld_a", ParentID: "nod_d", OnConflict: "rename", State: ImportPaused, Phase: ImportPhaseStage,
			StagingFolderID: "fld_stg", StagingRootID: "nod_stg", ArchiveReserved: 100, ReservedBytes: 50,
			CreatedAt: now, UpdatedAt: now}); err != nil {
			return err
		}
		return tx.AdjustFolders(ctx, "acc_a", FolderChange{FolderID: "fld_stg", Change: UsageChange{Reserved: 150}})
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func deleteFolder(t *testing.T, s *Store, ctx context.Context, id string) {
	t.Helper()
	if err := s.Write(ctx, func(tx *Tx) error { return tx.DeleteFolder(ctx, "acc_a", id) }); err != nil {
		t.Fatalf("delete %s: %v", id, err)
	}
}

func moveD(t *testing.T, s *Store, ctx context.Context) {
	t.Helper()
	// The caller sets the moved directory's own fields first (MoveSubtree's contract): here its parent is fld_b's root.
	if err := s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.q.ExecContext(ctx, `UPDATE nodes SET parent_id = 'nod_rb' WHERE id = 'nod_d'`); err != nil {
			return err
		}
		return tx.MoveSubtree(ctx, "acc_a", "nod_d", "fld_a", "fld_b")
	}); err != nil {
		t.Fatalf("move: %v", err)
	}
}

// assertImportEnded checks that the import ended as a cancelled one does: no row, no staging, no reservation left.
func assertImportEnded(t *testing.T, s *Store) {
	t.Helper()
	if n := count(t, s, `SELECT COUNT(*) FROM import_jobs WHERE phase <> 'done'`); n != 0 {
		t.Fatalf("%d unfinished imports are left", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM folders WHERE id = 'fld_stg'`); n != 0 {
		t.Fatal("the staging folder is left")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM nodes WHERE folder_id = 'fld_stg'`); n != 0 {
		t.Fatalf("%d staged nodes are left", n)
	}
	if n := count(t, s, `SELECT reserved_bytes FROM accounts WHERE id = 'acc_a'`); n != 0 {
		t.Fatalf("the account still holds %d reserved bytes", n)
	}
}

// An import into a directory that moved to another folder ends when that folder is deleted (the leak this fixes).
func TestImportIntoMovedTargetEndsWithTheNewFolder(t *testing.T) {
	t.Parallel()
	s, ctx := movedTargetStore(t)
	moveD(t, s, ctx)
	deleteFolder(t, s, ctx, "fld_b")
	assertImportEnded(t, s)
}

// Unmoved: deleting the target's folder ends the import; deleting an unrelated folder ends nothing.
func TestImportEndsWithUnmovedFolderOnly(t *testing.T) {
	t.Parallel()
	s, ctx := movedTargetStore(t)
	deleteFolder(t, s, ctx, "fld_c")
	if n := count(t, s, `SELECT COUNT(*) FROM import_jobs WHERE phase <> 'done'`); n != 1 {
		t.Fatalf("deleting an unrelated folder left %d unfinished imports, want 1", n)
	}
	deleteFolder(t, s, ctx, "fld_a")
	assertImportEnded(t, s)
}

// After the move, deleting the old folder (which holds the import's row) still ends it: a moved target fails at publish.
func TestImportEndsWithTheOldFolderAfterMove(t *testing.T) {
	t.Parallel()
	s, ctx := movedTargetStore(t)
	moveD(t, s, ctx)
	deleteFolder(t, s, ctx, "fld_a")
	assertImportEnded(t, s)
}
