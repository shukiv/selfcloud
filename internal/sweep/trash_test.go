// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// TestRetentionSkipsARootRestoredAndTrashedAgain: the sweep lists a root that has been in the trash past the
// retention. Before it purges, the root is restored and trashed again, so its trashed_at is fresh. The purge
// step must not take it, because the row no longer has the age the listing saw. A root still past the
// retention, in the same listing, is purged.
func TestRetentionSkipsARootRestoredAndTrashedAgain(t *testing.T) {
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
	old := store.Now().Add(-40 * 24 * time.Hour)
	insert := func(name string) string {
		n := &store.Node{ID: id.New("nod"), AccountID: acc.ID, FolderID: folder.ID, ParentID: root.ID, Name: name, NameKey: name,
			Kind: store.KindFile, CreatedAt: old, ModifiedAt: old, CreatedBy: "usr_test", ModifiedBy: "usr_test"}
		if err := st.Write(ctx, func(tx *store.Tx) error {
			if err := tx.InsertNode(ctx, n); err != nil {
				return err
			}
			return tx.TrashNode(ctx, acc.ID, n.ID, "usr_test", old)
		}); err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	churned, control := insert("churned.txt"), insert("control.txt")

	now := store.Now()
	due, err := st.ExpiredTrash(ctx, now.Add(-30*24*time.Hour), 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("listing = %d roots, %v; want both past the retention", len(due), err)
	}
	// Between the listing and the purge: the first root is restored and trashed again just now.
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.Untrash(ctx, acc.ID, churned); err != nil {
			return err
		}
		return tx.TrashNode(ctx, acc.ID, churned, "usr_test", now)
	}); err != nil {
		t.Fatal(err)
	}

	sw := New(Options{Store: st, Blobs: blobs, TrashRetention: 30 * 24 * time.Hour})
	for _, n := range due {
		err := sw.purgeTrashRoot(ctx, n, now)
		switch n.ID {
		case churned:
			if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("purge of the re-trashed root = %v, want ErrNotFound (it must survive)", err)
			}
		case control:
			if err != nil {
				t.Errorf("purge of the root still past the retention = %v, want nil", err)
			}
		}
	}
	if _, err := st.Node(ctx, acc.ID, churned); err != nil {
		t.Errorf("the re-trashed root is gone: %v", err)
	}
	if _, err := st.Node(ctx, acc.ID, control); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the control root survived the purge: %v", err)
	}
}

// TestVersionPruneBatchSkipsContributorOnlyNodes: contributor-only nodes do not fill the sweep batch ahead of an over-limit normal node.
func TestVersionPruneBatchSkipsContributorOnlyNodes(t *testing.T) {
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
	folder := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Docs", NameKey: "docs", CreatedAt: store.Now(), UpdatedAt: store.Now()}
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
	insertNode := func(nodeID, name string, contributor bool) *store.Node {
		t.Helper()
		n := &store.Node{ID: nodeID, AccountID: acc.ID, FolderID: folder.ID, ParentID: root.ID,
			Name: name, NameKey: name, Kind: store.KindFile, CreatedAt: store.Now(), ModifiedAt: store.Now()}
		if err := st.Write(ctx, func(tx *store.Tx) error {
			if err := tx.InsertNode(ctx, n); err != nil {
				return err
			}
			for i := 0; i < 2; i++ {
				v := &store.Version{ID: id.New("ver"), AccountID: acc.ID, NodeID: n.ID, BlobID: id.New("blb"),
					ETag: "etag", CreatedAt: store.Now(), ReplacedAt: store.Now().Add(time.Duration(i) * time.Second),
					ContributorWrite: contributor}
				if err := tx.InsertVersion(ctx, v); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < versionBatch+1; i++ {
		number := strconv.Itoa(i + 1)
		nodeID := "nod_" + strings.Repeat("0", 26-len(number)) + number
		insertNode(nodeID, "contributor-"+nodeID, true)
	}
	eligible := insertNode("nod_zzzzzzzzzzzzzzzzzzzzzzzzzz", "eligible", false)
	versions, err := st.Versions(ctx, acc.ID, eligible.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("eligible versions = %d, %v; want two", len(versions), err)
	}
	sw := New(Options{Store: st, Blobs: blobs, VersionsMaxCount: 1})
	removed, err := sw.pruneVersions(ctx, store.Now())
	if err != nil || removed != 1 {
		t.Fatalf("sweep pruned %d versions, %v; want one", removed, err)
	}
	versions, err = st.Versions(ctx, acc.ID, eligible.ID)
	if err != nil || len(versions) != 1 {
		t.Errorf("eligible versions after sweep = %d, %v; want one", len(versions), err)
	}
}

// Finish one nested root to leave a partially deleted tree without relying on the speed of a write.
func TestPurgeResumesBeforeRetention(t *testing.T) {
	ctx := context.Background()
	sw, st, _, ids, now := trashSkipFixture(t)
	due, err := st.ExpiredTrash(ctx, now, 10)
	if err != nil || len(due) != 3 {
		t.Fatalf("expired roots: %v %v", due, err)
	}
	acc := due[0].AccountID
	root := &store.Node{ID: id.New("nod"), AccountID: acc, FolderID: due[0].FolderID, ParentID: due[0].ParentID, Kind: store.KindDir, Name: "recent", NameKey: "recent", CreatedAt: now, ModifiedAt: now}
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertNode(ctx, root); err != nil {
			return err
		}
		child := &store.Node{ID: id.New("nod"), AccountID: acc, FolderID: root.FolderID, ParentID: root.ID, Kind: store.KindFile, Name: "child", NameKey: "child", CreatedAt: now, ModifiedAt: now}
		if err := tx.InsertNode(ctx, child); err != nil {
			return err
		}
		at := now.Add(-time.Minute)
		if err := tx.TrashNode(ctx, acc, child.ID, "usr_test", at); err != nil {
			return err
		}
		if err := tx.TrashNode(ctx, acc, root.ID, "usr_test", at); err != nil {
			return err
		}
		if _, _, _, err := tx.BeginPurge(ctx, acc, root.ID, "usr_test", at); err != nil {
			return err
		}
		if err := tx.InsertAudit(ctx, &store.AuditEntry{Time: at, AccountID: acc, ActorKind: "system", Action: "node.purge", Target: root.ID, Folders: []string{root.FolderID}}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refs, err := st.PurgesUnderway(ctx, 10)
	if err != nil || len(refs) != 2 {
		t.Fatalf("pending: %v %v", refs, err)
	}
	for _, ref := range refs {
		if ref.NodeID != root.ID {
			if done, err := st.PurgeWrites(ctx, acc, ref.NodeID, 1); err != nil || !done {
				t.Fatalf("nested purge: %v %v", done, err)
			}
		}
	}
	if nodeGone(t, st, acc, root.ID) {
		t.Fatal("root already gone")
	}
	if purged, failed, err := sw.purgeTrash(ctx, now); err != nil || failed != 0 || purged != 4 {
		t.Fatalf("purge: %d failed: %d err: %v", purged, failed, err)
	}
	if !nodeGone(t, st, acc, root.ID) {
		t.Fatal("recent root remains")
	}
	entries, _, err := st.AuditLog(ctx, acc, "", true, store.Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range entries {
		if e.Action == "node.purge" {
			counts[e.Target]++
			if e.Target != root.ID && e.Details["reason"] != "retention" {
				t.Errorf("missing retention reason: %+v", e)
			}
		}
	}
	for _, target := range append(ids, root.ID) {
		if counts[target] != 1 {
			t.Errorf("%s: %d purge entries", target, counts[target])
		}
	}
}
