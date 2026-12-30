// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
)

func heldOf(ctx context.Context, t *testing.T, s *Store, acc string) (outside, inside int64) {
	t.Helper()
	outside, err := s.HeldBytes(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		inside, err = tx.HeldBytes(ctx, acc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return outside, inside
}

// TestHeldBytesCountsTheBlobsUsageNoLongerCounts: live and orphan blobs count, an uploading blob does not, copies that
// share one blob make the difference negative (clamped at 0), and another account's blobs never count.
func TestHeldBytesCountsTheBlobsUsageNoLongerCounts(t *testing.T) {
	t.Parallel()
	s, ctx := archiveSetup(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.w.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step, acc string, n int64) {
		t.Helper()
		if out, in := heldOf(ctx, t, s, acc); out != n || in != n {
			t.Fatalf("%s: held bytes of %s = %d outside and %d inside a write, want %d", step, acc, out, in, n)
		}
	}
	want("no blobs", "acc_a", 0)

	// A live blob of 1000 that usage counts in full holds nothing beyond its usage.
	exec(`INSERT INTO blobs (id, account_id, size, sha256, state, created_at) VALUES ('blb_1', 'acc_a', 1000, '00', 'live', 0)`)
	exec(`UPDATE accounts SET used_bytes = 1000 WHERE id = 'acc_a'`)
	want("counted live blob", "acc_a", 0)

	// Purged: usage drops to 0, the blob stays live (no reference yet).
	exec(`UPDATE accounts SET used_bytes = 0 WHERE id = 'acc_a'`)
	want("purged, still live", "acc_a", 1000)

	// The next sweep pass orphans it; it still holds the disk until the grace ends.
	exec(`UPDATE blobs SET state = 'orphan', delete_after = 99 WHERE id = 'blb_1'`)
	want("orphan", "acc_a", 1000)

	// An uploading blob is written by an upload that the unwritten count covers, so it is left out here.
	exec(`INSERT INTO blobs (id, account_id, size, sha256, state, created_at) VALUES ('blb_2', 'acc_a', 700, '00', 'uploading', 0)`)
	want("uploading is left out", "acc_a", 1000)

	// Another account's blobs and usage never count.
	exec(`INSERT INTO blobs (id, account_id, size, sha256, state, created_at) VALUES ('blb_b', 'acc_b', 5000, '00', 'live', 0)`)
	exec(`UPDATE accounts SET used_bytes = 123 WHERE id = 'acc_b'`)
	want("other account does not count", "acc_a", 1000)
	want("the other account's own", "acc_b", 4877)

	// Copies: one blob of 1000, five copies counted by usage (5000): the difference is negative and clamps at 0.
	exec(`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_c', 'C', 'active', 0, 0)`)
	exec(`INSERT INTO blobs (id, account_id, size, sha256, state, created_at) VALUES ('blb_3', 'acc_c', 1000, '00', 'live', 0)`)
	exec(`UPDATE accounts SET used_bytes = 5000 WHERE id = 'acc_c'`)
	want("copies", "acc_c", 0)

	// An account that does not exist holds nothing, and the call does not fail.
	want("unknown account", "acc_none", 0)
}

func TestHeldBytesExceptImportArchiveAndStagingFolder(t *testing.T) {
	t.Parallel()
	s, ctx := archiveSetup(t)
	addFolder(t, s, "fld_stage", "nod_stage", 1)
	addFolder(t, s, "fld_other", "nod_other", 1)
	addBlob(t, s, "blb_archive", "acc_a", 100)
	addBlob(t, s, "blb_first", "acc_a", 200)
	addBlob(t, s, "blb_second", "acc_a", 300)
	addBlob(t, s, "blb_other", "acc_a", 400)
	addBlob(t, s, "blb_b", "acc_b", 5000)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.w.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO blobs (id, account_id, size, sha256, state, delete_after, created_at) VALUES
		('blb_purged', 'acc_a', 500, '00', 'orphan', 99, 0),
		('blb_upload', 'acc_a', 600, '00', 'uploading', NULL, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, blob_id, created_at, modified_at)
		VALUES ('nod_1', 'acc_a', 'fld_stage', 'nod_stage', 'a', 'a', 'file', 'blb_first', 0, 0),
		       ('nod_2', 'acc_a', 'fld_stage', 'nod_stage', 'b', 'b', 'file', 'blb_second', 0, 0),
		       ('nod_3', 'acc_a', 'fld_stage', 'nod_stage', 'c', 'c', 'file', 'blb_first', 0, 0),
		       ('nod_4', 'acc_a', 'fld_other', 'nod_other', 'd', 'd', 'file', 'blb_other', 0, 0)`)
	want := func(archive string, except, all int64) {
		t.Helper()
		var got int64
		if err := s.Write(ctx, func(tx *Tx) error {
			var err error
			got, err = tx.HeldBytesExcept(ctx, "acc_a", "fld_stage", archive)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got != except {
			t.Fatalf("HeldBytesExcept with archive %q = %d, want %d", archive, got, except)
		}
		if out, in := heldOf(ctx, t, s, "acc_a"); out != all || in != all {
			t.Fatalf("HeldBytes = %d outside and %d inside a write, want %d", out, in, all)
		}
	}
	// Only the other folder and the purged blob remain, less usage. The two copies share one staged blob.
	exec(`UPDATE accounts SET used_bytes = 50 WHERE id = 'acc_a'`)
	want("blb_archive", 850, 1450)
	want("", 950, 1450)
	exec(`UPDATE accounts SET used_bytes = 1000 WHERE id = 'acc_a'`)
	want("blb_archive", 0, 500)
}
