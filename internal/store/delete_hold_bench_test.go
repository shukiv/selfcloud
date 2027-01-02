// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func BenchmarkPurgeHold(b *testing.B) {
	benchDeleteHold(b, true, false, []int{2_500, 10_000})
}

func BenchmarkDeleteFolderHold(b *testing.B) {
	benchDeleteHold(b, false, false, []int{2_500, 10_000})
}

func BenchmarkPurgeSteps(b *testing.B) {
	benchDeleteHold(b, true, true, []int{2_500, 5_000, 10_000})
}

func BenchmarkDeleteFolderSteps(b *testing.B) {
	benchDeleteHold(b, false, true, []int{10_000})
}

// Each sample starts with a fresh database on the disk selected by TMPDIR.
// Hold runs from the start of the Write callback until Write returns after commit.
// Run: go test -run '^$' -bench '(Purge|DeleteFolder)(Hold|Steps)' -benchtime=1x ./internal/store/
func benchDeleteHold(b *testing.B, purge, steps bool, sizes []int) {
	for _, nodes := range sizes {
		b.Run(fmt.Sprintf("nodes_%d", nodes), func(b *testing.B) {
			b.StopTimer()
			b.ResetTimer()

			var total, worst time.Duration
			for i := 0; i < b.N; i++ {
				hold := measureDeleteHold(b, nodes, purge, steps)
				b.Logf("run %d/%d hold = %.3f ms", i+1, b.N, float64(hold)/float64(time.Millisecond))
				total += hold
				worst = max(worst, hold)
			}
			b.ReportMetric(float64(total)/float64(time.Millisecond)/float64(b.N), "hold-ms/op")
			b.ReportMetric(float64(worst)/float64(time.Millisecond), "worst-hold-ms")
		})
	}
}

func measureDeleteHold(b *testing.B, nodes int, purge, steps bool) time.Duration {
	b.Helper()
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(b.TempDir(), "delete-hold.db")})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	accountID := newAccountRow(b, s, "Delete benchmark")
	now := Now()
	folder := &Folder{ID: id.New("fld"), AccountID: accountID, Name: "Docs", NameKey: "docs",
		CreatedAt: now, UpdatedAt: now}
	var treeID string
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertFolder(ctx, folder, "usr_test"); err != nil {
			return err
		}
		root, err := tx.RootNode(ctx, accountID, folder.ID)
		if err != nil {
			return err
		}
		treeID = root.ID
		if purge {
			// A trash entry is below the folder root. Count only the nodes that go.
			tree := &Node{ID: id.New("nod"), AccountID: accountID, FolderID: folder.ID, ParentID: root.ID,
				Name: "archive", NameKey: "archive", Kind: KindDir, CreatedAt: now, ModifiedAt: now}
			if err := tx.InsertNode(ctx, tree); err != nil {
				return err
			}
			treeID = tree.ID
		}
		if err := seedDeleteHoldTree(ctx, tx, folder, treeID, nodes, now); err != nil {
			return err
		}
		if purge {
			return tx.TrashNode(ctx, accountID, treeID, "usr_test", now)
		}
		return nil
	}); err != nil {
		b.Fatalf("seed %d-node tree: %v", nodes, err)
	}

	var start, previous time.Time
	type stepTime struct {
		name     string
		duration time.Duration
	}
	times := make([]stepTime, 0, 10)
	mark := func(name string) {
		now := time.Now()
		times = append(times, stepTime{name: name, duration: now.Sub(previous)})
		previous = now
	}
	b.StartTimer()
	err = s.Write(ctx, func(tx *Tx) error {
		start = time.Now()
		if steps {
			previous = start
			if purge {
				return measurePurgeSteps(ctx, tx, accountID, treeID, mark)
			}
			return measureDeleteFolderSteps(ctx, tx, accountID, folder.ID, mark)
		}
		if purge {
			_, _, err := tx.PurgeNode(ctx, accountID, treeID)
			return err
		}
		return tx.DeleteFolder(ctx, accountID, folder.ID)
	})
	b.StopTimer()
	hold := time.Since(start)
	if err != nil {
		b.Fatalf("delete %d-node tree: %v", nodes, err)
	}
	if steps {
		times = append(times, stepTime{"callback return through commit", hold - previous.Sub(start)})
		for _, step := range times {
			b.Logf("step %s = %.3f ms", step.name, float64(step.duration)/float64(time.Millisecond))
		}
	}
	acc, err := s.Account(ctx, accountID)
	if err != nil {
		b.Fatal(err)
	}
	if acc.UsedFiles != 0 || acc.UsedBytes != 0 || acc.ReservedBytes != 0 {
		b.Fatalf("account usage after delete: %d files, %d bytes, %d reserved", acc.UsedFiles, acc.UsedBytes, acc.ReservedBytes)
	}
	return hold
}

// flushSearchDeletes writes out the full-text deletes that FTS5 still holds in memory. Production does not call
// it: there the next statement that opens a savepoint (the DELETE) pays this, which hides it in that step.
func flushSearchDeletes(ctx context.Context, tx *Tx) error {
	if _, err := tx.q.ExecContext(ctx, "SAVEPOINT flush_search"); err != nil {
		return err
	}
	_, err := tx.q.ExecContext(ctx, "RELEASE flush_search")
	return err
}

// These two callbacks follow the production statements in trash.go and folders.go
// in order, plus the forced flush above, without modifying either production write.
func measurePurgeSteps(ctx context.Context, tx *Tx, accountID, treeID string, mark func(string)) error {
	if err := tx.guardNode(ctx, accountID, treeID, ""); err != nil {
		return err
	}
	mark("guardNode")
	if err := tx.EndImportsAt(ctx, accountID, "", treeID); err != nil {
		return err
	}
	mark("EndImportsAt")
	folder, err := tx.NodeFolder(ctx, accountID, treeID)
	if err != nil {
		return err
	}
	mark("NodeFolder")
	usage, err := tx.SubtreeUsage(ctx, accountID, treeID)
	if err != nil {
		return err
	}
	mark("SubtreeUsage")
	if err := tx.dropSearchSubtree(ctx, accountID, treeID); err != nil {
		return err
	}
	mark("dropSearchSubtree")
	if err := flushSearchDeletes(ctx, tx); err != nil {
		return err
	}
	mark("FTS flush")
	blobs, err := tx.textBlobsOf(ctx, accountID, `n.id IN (WITH RECURSIVE sub(nid) AS (
		SELECT id FROM nodes WHERE account_id = ? AND id = ?
		UNION ALL SELECT c.id FROM nodes c JOIN sub s ON c.parent_id = s.nid WHERE c.account_id = ?)
		SELECT nid FROM sub)`, accountID, treeID, accountID)
	if err != nil {
		return err
	}
	mark("textBlobsOf")
	if err := rowsAffected(tx.q.ExecContext(ctx, "DELETE FROM nodes WHERE account_id = ? AND id = ?", accountID, treeID)); err != nil {
		return err
	}
	mark("DELETE FROM nodes")
	if err := tx.dropTextIfUnused(ctx, accountID, blobs...); err != nil {
		return err
	}
	mark("dropTextIfUnused")
	if err := tx.AdjustUsage(ctx, accountID, folder, UsageChange{Bytes: -usage.Bytes, Files: -usage.Files, Reserved: -usage.Reserved}); err != nil {
		return err
	}
	mark("AdjustUsage")
	return nil
}

func measureDeleteFolderSteps(ctx context.Context, tx *Tx, accountID, folderID string, mark func(string)) error {
	if err := tx.guardFolder(ctx, accountID, folderID); err != nil {
		return err
	}
	mark("guardFolder")
	if err := tx.EndImportsAt(ctx, accountID, folderID, ""); err != nil {
		return err
	}
	mark("EndImportsAt")
	var bytes, files, reserved int64
	if err := tx.q.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0), COUNT(*) FROM nodes
		WHERE folder_id = ? AND account_id = ? AND kind = 'file'`, folderID, accountID).Scan(&bytes, &files); err != nil {
		return err
	}
	mark("file usage query")
	var versionBytes int64
	if err := tx.q.QueryRowContext(ctx, `SELECT COALESCE(SUM(v.size), 0) FROM versions v
		JOIN nodes n ON n.id = v.node_id WHERE n.folder_id = ? AND v.account_id = ?`,
		folderID, accountID).Scan(&versionBytes); err != nil {
		return err
	}
	mark("version usage query")
	bytes += versionBytes
	if err := tx.q.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN visitor_id = '' THEN length ELSE durable_offset END), 0)
		FROM uploads WHERE account_id = ? AND folder_id = ?`, accountID, folderID).Scan(&reserved); err != nil {
		return err
	}
	mark("upload reservations query")
	if err := tx.dropSearchFolder(ctx, accountID, folderID); err != nil {
		return err
	}
	mark("dropSearchFolder")
	if err := flushSearchDeletes(ctx, tx); err != nil {
		return err
	}
	mark("FTS flush")
	if err := rowsAffected(tx.q.ExecContext(ctx, "DELETE FROM folders WHERE account_id = ? AND id = ?", accountID, folderID)); err != nil {
		return err
	}
	mark("DELETE FROM folders")
	if err := tx.settleAccount(ctx, accountID, UsageChange{Bytes: -bytes, Files: -files, Reserved: -reserved}, nil); err != nil {
		return err
	}
	mark("settleAccount")
	return nil
}

func seedDeleteHoldTree(ctx context.Context, tx *Tx, folder *Folder, treeID string, nodes int, now time.Time) error {
	const mimeType = "application/octet-stream"
	dirs := make([]string, nodes/10)
	dirs[0] = treeID
	var usage UsageChange
	// Fan out up to eight directories at each level, with nine files per directory.
	for i := range dirs {
		if i > 0 {
			dirs[i] = id.New("nod")
			name := fmt.Sprintf("dir-%06d", i)
			dir := &Node{ID: dirs[i], AccountID: folder.AccountID, FolderID: folder.ID, ParentID: dirs[(i-1)/8],
				Name: name, NameKey: name, Kind: KindDir, CreatedAt: now, ModifiedAt: now}
			if err := tx.InsertNode(ctx, dir); err != nil {
				return fmt.Errorf("insert directory: %w", err)
			}
		}
		for j := range 9 {
			fileNum := i*9 + j
			size := int64(1+fileNum%2048) * 4096
			blob := &Blob{ID: id.New("blb"), AccountID: folder.AccountID, Size: size,
				SHA256: fmt.Sprintf("%064x", fileNum), State: BlobLive, CreatedAt: now}
			if err := tx.InsertBlob(ctx, blob); err != nil {
				return fmt.Errorf("insert blob: %w", err)
			}
			name := fmt.Sprintf("file-%06d.bin", fileNum)
			file := &Node{ID: id.New("nod"), AccountID: folder.AccountID, FolderID: folder.ID, ParentID: dirs[i],
				Name: name, NameKey: name, Kind: KindFile, Size: size, BlobID: blob.ID, MimeType: mimeType,
				ETag: blob.SHA256, CreatedAt: now, ModifiedAt: now}
			if err := tx.InsertNode(ctx, file); err != nil {
				return fmt.Errorf("insert file: %w", err)
			}
			usage.Bytes += size
			usage.Files++
		}

		// Keep a pending upload reservation in one in every 100 directories.
		if i%100 == 0 {
			u := &Upload{ID: id.New("upl"), AccountID: folder.AccountID, FolderID: folder.ID, ParentID: dirs[i],
				Name: "pending.bin", NameKey: "pending.bin", OnConflict: "fail", MimeType: mimeType, Length: 1 << 20,
				BlobID: id.New("blb"), CreatedBy: "usr_test", CreatedKind: "user",
				CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
			if err := tx.InsertUpload(ctx, u); err != nil {
				return fmt.Errorf("insert upload: %w", err)
			}
			usage.Reserved += u.Length
		}
	}
	return tx.AdjustUsage(ctx, folder.AccountID, folder.ID, usage)
}
