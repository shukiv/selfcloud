// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestMkdirCreatesCacheEntryAndValidatesName(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	if _, errno := f.Mkdir(context.Background(), inoRoot, "bad/name"); errno != syscall.EPERM {
		t.Fatalf("multi-space root mkdir errno = %v", errno)
	}
	entries, errno := f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 0 {
		t.Fatalf("initial listing = %#v, %v", entries, errno)
	}
	attr, errno := f.Mkdir(context.Background(), space, "docs")
	if errno != 0 || !attr.Dir {
		t.Fatalf("Mkdir = %+v, %v", attr, errno)
	}
	entries, errno = f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 1 || entries[0].Name != "docs" || entries[0].Attr.Ino != attr.Ino {
		t.Fatalf("cached entries = %#v, %v", entries, errno)
	}
	if _, errno = f.Mkdir(context.Background(), space, "bad/name"); errno != syscall.EINVAL {
		t.Fatalf("bad name errno = %v", errno)
	}
	if _, errno = f.Mkdir(context.Background(), space, "docs"); errno != syscall.EEXIST {
		t.Fatalf("existing name errno = %v", errno)
	}
	if errno = f.Unlink(context.Background(), inoRoot, "bad/name"); errno != syscall.EPERM {
		t.Fatalf("multi-space root unlink errno = %v", errno)
	}
	if errno = f.Rmdir(context.Background(), inoRoot, "bad/name"); errno != syscall.EPERM {
		t.Fatalf("multi-space root rmdir errno = %v", errno)
	}
	if errno = f.Rename(context.Background(), space, "docs", inoRoot, "bad/name", 0); errno != syscall.EPERM {
		t.Fatalf("multi-space root rename errno = %v", errno)
	}
	api.createDirectoryFn = func(context.Context, string, string, string) (Node, error) { return Node{}, ErrForbidden }
	if _, errno = f.Mkdir(context.Background(), space, "denied"); errno != syscall.EACCES {
		t.Fatalf("forbidden mkdir errno = %v", errno)
	}
}

func TestUnlinkIfMatchAndSpoolCleanupAfterTrash(t *testing.T) {
	f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() }})
	defer f.Close()
	fileID := id.New("nod")
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	api.children[root] = []Node{{ID: fileID, ParentID: parentID, Name: "a.txt", Kind: "file", ETag: `"etag-1"`}}
	entries, errno := f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 1 {
		t.Fatalf("listing = %#v, %v", entries, errno)
	}
	api.deleteNodeFn = func(_ context.Context, node, etag string) error {
		if node != fileID || etag != `"etag-1"` {
			t.Fatalf("delete = %q %q", node, etag)
		}
		return ErrPrecondition
	}
	if errno := f.Unlink(context.Background(), space, "a.txt"); errno != syscall.EIO {
		t.Fatalf("412 unlink errno = %v", errno)
	}
	if len(api.deleteNodes) != 1 {
		t.Fatalf("412 delete calls = %v", api.deleteNodes)
	}
	api.deleteNodeFn = func(context.Context, string, string) error { return nil }
	if errno := f.Unlink(context.Background(), space, "a.txt"); errno != 0 {
		t.Fatalf("unlink errno = %v", errno)
	}
	if len(api.deleteNodes) != 2 || api.deleteEtags[1] != `"etag-1"` {
		t.Fatalf("delete calls = %v / %v", api.deleteNodes, api.deleteEtags)
	}
}

func TestPendingSpoolIsDroppedOnlyAfterSuccessfulTrash(t *testing.T) {
	f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() }})
	defer f.Close()
	fileID := id.New("nod")
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	api.children[root] = []Node{{ID: fileID, ParentID: parentID, Name: "edit.txt", Kind: "file", ETag: `"v1"`, Size: 3}}
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatal(errno)
	}
	attr, errno := f.Lookup(context.Background(), space, "edit.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("new")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	spool := f.spools[attr.Ino]
	spool.UploadID = id.New("upl")
	f.mu.Unlock()
	api.deleteNodeFn = func(context.Context, string, string) error { return ErrPrecondition }
	if errno := f.Unlink(context.Background(), space, "edit.txt"); errno != syscall.EIO {
		t.Fatalf("stale unlink errno = %v", errno)
	}
	if len(f.Pending()) != 1 || len(api.deleteCalls) != 0 {
		t.Fatalf("failed trash dropped pending state: pending=%v upload deletes=%v", f.Pending(), api.deleteCalls)
	}
	api.deleteNodeFn = func(context.Context, string, string) error { return nil }
	if errno := f.Unlink(context.Background(), space, "edit.txt"); errno != 0 {
		t.Fatalf("unlink errno = %v", errno)
	}
	if len(f.Pending()) != 0 || len(api.deleteCalls) != 1 {
		t.Fatalf("successful trash state: pending=%v upload deletes=%v", f.Pending(), api.deleteCalls)
	}
}

func TestUnlinkSpoolOnlyDeletesItsUploadSession(t *testing.T) {
	f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	defer f.Close()
	_, h, errno := f.Create(context.Background(), space, "local.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("local")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	var ino uint64
	for key := range f.spools {
		ino = key
		break
	}
	spool := f.spools[ino]
	spool.UploadID = "upl_spool_only"
	f.mu.Unlock()
	api.mu.Lock()
	api.uploads[spool.UploadID] = []byte("local")
	api.mu.Unlock()
	if errno = f.Unlink(context.Background(), space, "local.txt"); errno != 0 {
		t.Fatalf("unlink spool-only file: %v", errno)
	}
	if len(api.deleteNodes) != 0 {
		t.Fatalf("spool-only unlink called DeleteNode: %v", api.deleteNodes)
	}
	if len(api.deleteCalls) != 1 || api.deleteCalls[0] != "upl_spool_only" {
		t.Fatalf("spool-only unlink upload cleanup = %v", api.deleteCalls)
	}
	if len(f.Pending()) != 0 {
		t.Fatalf("spool-only unlink left pending writes: %v", f.Pending())
	}
}

func TestFolderRemovalAndReplaceRejectPendingChildren(t *testing.T) {
	sleepUntilClose := func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for _, replace := range []bool{false, true} {
		name := "rmdir"
		if replace {
			name = "replace folder"
		}
		t.Run(name, func(t *testing.T) {
			f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: sleepUntilClose})
			defer f.Close()
			folderName := "dir"
			if replace {
				folderName = "B"
				if _, errno := f.Mkdir(context.Background(), space, "A"); errno != 0 {
					t.Fatal(errno)
				}
			}
			dir, errno := f.Mkdir(context.Background(), space, folderName)
			if errno != 0 {
				t.Fatal(errno)
			}
			_, h, errno := f.Create(context.Background(), dir.Ino, "pending.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			if _, errno = f.Write(h, 0, []byte("waiting")); errno != 0 {
				t.Fatal(errno)
			}
			if errno = f.Release(h); errno != 0 {
				t.Fatal(errno)
			}

			if replace {
				errno = f.Rename(context.Background(), space, "A", space, "B", 0)
			} else {
				errno = f.Rmdir(context.Background(), space, "dir")
			}
			if errno != syscall.ENOTEMPTY {
				t.Fatalf("pending child operation errno = %v, want ENOTEMPTY", errno)
			}
			if len(api.deleteNodes) != 0 || len(api.moveTargets) != 0 {
				t.Fatalf("pending child operation made server mutations: deletes=%v moves=%+v", api.deleteNodes, api.moveTargets)
			}
		})
	}
}

func TestCrossSpaceFolderMoveRejectsPendingDescendantSpools(t *testing.T) {
	for _, depth := range []int{0, 1, 2} {
		name := "no pending files"
		if depth > 0 {
			name = []string{"", "one level", "two levels"}[depth]
		}
		t.Run(name, func(t *testing.T) {
			api := newFake()
			personal, team := personalFolder(), teamFolder("Team")
			api.folders = []Folder{personal, team}
			sleepUntilClose := func(ctx context.Context, _ time.Duration) error {
				<-ctx.Done()
				return ctx.Err()
			}
			f := testFS(t, api, Options{SpoolQuiet: time.Hour, Sleep: sleepUntilClose})
			defer f.Close()
			spaces := rootEntries(t, f, inoRoot)
			oldSpace, newSpace := spaces[personalFolderName].Attr.Ino, spaces["Team"].Attr.Ino
			folder, errno := f.Mkdir(context.Background(), oldSpace, "A")
			if errno != 0 {
				t.Fatal(errno)
			}
			fileParent := folder.Ino
			if depth == 2 {
				childDir, e := f.Mkdir(context.Background(), folder.Ino, "nested")
				if e != 0 {
					t.Fatal(e)
				}
				fileParent = childDir.Ino
			}
			if depth > 0 {
				_, h, e := f.Create(context.Background(), fileParent, "pending.txt")
				if e != 0 {
					t.Fatal(e)
				}
				if _, e = f.Write(h, 0, []byte("waiting")); e != 0 {
					t.Fatal(e)
				}
				if e = f.Release(h); e != 0 {
					t.Fatal(e)
				}
			}
			want := syscall.Errno(0)
			if depth > 0 {
				want = syscall.EXDEV
			}
			if errno := f.Rename(context.Background(), oldSpace, "A", newSpace, "Moved", 0); errno != want {
				t.Fatalf("cross-space folder move errno = %v, want %v", errno, want)
			}
			wantMoves := 1
			if depth > 0 {
				wantMoves = 0
			}
			if len(api.moveTargets) != wantMoves {
				t.Fatalf("cross-space folder move calls = %+v, want %d", api.moveTargets, wantMoves)
			}
		})
	}
}

func TestCommittedRenameOverPendingTargetFailureResumesSpool(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "precondition"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			releaseQuiet := make(chan struct{})
			f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, MetaTimeout: 80 * time.Millisecond, Sleep: func(ctx context.Context, _ time.Duration) error {
				select {
				case <-releaseQuiet:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}})
			defer f.Close()
			root, parent := api.folders[0].ID, api.folders[0].RootNodeID
			sourceID := id.New("nod")
			api.children[root] = []Node{{ID: sourceID, ParentID: parent, Name: "source.txt", Kind: "file", ETag: `"s1"`}}
			rootEntries(t, f, space)
			source, errno := f.Lookup(context.Background(), space, "source.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			_, h, errno := f.Create(context.Background(), space, "target.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			if _, errno = f.Write(h, 0, []byte("unsaved target")); errno != 0 {
				t.Fatal(errno)
			}
			if errno = f.Release(h); errno != 0 {
				t.Fatal(errno)
			}
			targetAttr, errno := f.Lookup(context.Background(), space, "target.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			f.mu.Lock()
			targetSpool := f.spools[targetAttr.Ino]
			targetData, targetRecord := targetSpool.dataPath, targetSpool.recordPath
			f.mu.Unlock()
			wantBytes := []byte("pending target bytes survive a failed move")
			h, errno = f.OpenWrite(context.Background(), targetAttr.Ino, true)
			if errno != 0 {
				t.Fatal(errno)
			}
			if _, errno = f.Write(h, 0, wantBytes); errno != 0 {
				t.Fatal(errno)
			}
			if errno = f.Release(h); errno != 0 {
				t.Fatal(errno)
			}
			// The replacement's current upload session is moved to DeleteUploads by the hold.
			f.mu.Lock()
			targetSpool.UploadID = "upl_pending_target"
			f.mu.Unlock()
			api.mu.Lock()
			api.uploads["upl_pending_target"] = []byte("server session before hold")
			api.mu.Unlock()
			var committedBytes []byte
			commitDone := make(chan struct{})
			api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, size int64) (int64, string, error) {
				part, e := io.ReadAll(r)
				if e != nil {
					return 0, "", e
				}
				api.uploads[key] = append(api.uploads[key], part...)
				return off + int64(len(part)), "", nil
			}
			api.commitUploadFn = func(_ context.Context, key, name, _ string, _ *string) (string, error) {
				if name != "target.txt" {
					t.Errorf("resumed upload name = %q, want target.txt", name)
				}
				committedBytes = append([]byte(nil), api.uploads[key]...)
				delete(api.uploads, key)
				close(commitDone)
				return id.New("nod"), nil
			}
			api.moveNodeFn = func(ctx context.Context, node, etag string, target MoveTarget) (Node, error) {
				if node != sourceID || etag != `"s1"` || target.Name != "target.txt" || target.OnConflict != "fail" {
					t.Fatalf("move over pending target = %q %q %+v", node, etag, target)
				}
				if deadline {
					<-ctx.Done()
					return Node{}, ctx.Err()
				}
				return Node{}, ErrPrecondition
			}
			if errno = f.Rename(context.Background(), space, "source.txt", space, "target.txt", 0); errno != syscall.EIO {
				t.Fatalf("failed rename errno = %v, want EIO", errno)
			}
			if len(api.moveTargets) != 1 || api.moveTargets[0].OnConflict != "fail" {
				t.Fatalf("move targets = %+v", api.moveTargets)
			}
			if got, e := f.Lookup(context.Background(), space, "source.txt"); e != 0 || got.Ino != source.Ino {
				t.Fatalf("source lookup after failure = %+v, %v", got, e)
			}
			if got, e := f.Lookup(context.Background(), space, "target.txt"); e != 0 || got.Ino != targetAttr.Ino {
				t.Fatalf("target lookup after failure = %+v, %v", got, e)
			}
			for _, path := range []string{targetData, targetRecord} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("target spool file missing at %s: %v", path, err)
				}
			}
			close(releaseQuiet)
			select {
			case <-commitDone:
			case <-time.After(3 * time.Second):
				t.Fatal("target spool did not upload after failed move")
			}
			waitNoPending(t, f)
			if string(committedBytes) != string(wantBytes) {
				t.Fatalf("resumed target bytes = %q, want %q", committedBytes, wantBytes)
			}
			api.mu.Lock()
			deletes := append([]string(nil), api.deleteCalls...)
			api.mu.Unlock()
			if len(deletes) != 1 || deletes[0] != "upl_pending_target" {
				t.Fatalf("target upload cleanup after resume = %v", deletes)
			}
			f.mu.Lock()
			gotNode := f.recs[source.Ino].node
			f.mu.Unlock()
			if gotNode != sourceID {
				t.Fatalf("source node ID changed from %s to %s", sourceID, gotNode)
			}
		})
	}
}

func TestCommittedRenameOverPendingTargetHoldsSpoolUntilMoveCompletes(t *testing.T) {
	releaseQuiet := make(chan struct{})
	f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: func(ctx context.Context, _ time.Duration) error {
		select {
		case <-releaseQuiet:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	defer f.Close()
	defer close(releaseQuiet)
	root, parent := api.folders[0].ID, api.folders[0].RootNodeID
	sourceID := id.New("nod")
	api.children[root] = []Node{{ID: sourceID, ParentID: parent, Name: "source.txt", Kind: "file", ETag: `"s1"`}}
	rootEntries(t, f, space)
	source, errno := f.Lookup(context.Background(), space, "source.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	_, h, errno := f.Create(context.Background(), space, "target.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("unsaved target")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	target, errno := f.Lookup(context.Background(), space, "target.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	targetSpool := f.spools[target.Ino]
	targetSpool.UploadID = "upl_held_target"
	targetData, targetRecord := targetSpool.dataPath, targetSpool.recordPath
	f.mu.Unlock()
	api.mu.Lock()
	api.uploads["upl_held_target"] = []byte("unsaved target")
	api.mu.Unlock()

	moveEntered, releaseMove := make(chan struct{}), make(chan struct{})
	moveReleased := false
	defer func() {
		if !moveReleased {
			close(releaseMove)
		}
	}()
	api.moveNodeFn = func(_ context.Context, node, etag string, target MoveTarget) (Node, error) {
		close(moveEntered)
		<-releaseMove
		return Node{ID: node, ParentID: target.Parent, Name: target.Name, Kind: "file", ETag: `"s2"`}, nil
	}
	result := make(chan syscall.Errno, 1)
	go func() { result <- f.Rename(context.Background(), space, "source.txt", space, "target.txt", 0) }()
	select {
	case <-moveEntered:
	case <-time.After(time.Second):
		t.Fatal("MoveNode was not reached")
	}
	f.mu.Lock()
	held := targetSpool.held
	f.mu.Unlock()
	if !held {
		t.Fatal("target spool was not held while MoveNode was in flight")
	}
	// Exercise both entry points while the server move is blocked.
	f.scheduleUpload(targetSpool)
	f.upload(targetSpool)
	api.mu.Lock()
	created, committed := len(api.createTargets), len(api.commitCalls)
	api.mu.Unlock()
	if created != 0 || committed != 0 {
		t.Fatalf("upload started while held: CreateUpload=%d CommitUpload=%d", created, committed)
	}
	close(releaseMove)
	moveReleased = true
	if errno := <-result; errno != 0 {
		t.Fatalf("successful move errno = %v", errno)
	}
	for _, path := range []string{targetData, targetRecord} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("target spool file remains at %s: %v", path, err)
		}
	}
	api.mu.Lock()
	deletes := append([]string(nil), api.deleteCalls...)
	api.mu.Unlock()
	if len(deletes) != 1 || deletes[0] != "upl_held_target" {
		t.Fatalf("target upload cleanup = %v", deletes)
	}
	f.mu.Lock()
	gotNode := f.recs[source.Ino].node
	f.mu.Unlock()
	if gotNode != sourceID {
		t.Fatalf("source node ID changed from %s to %s", sourceID, gotNode)
	}
}

func TestUnlinkWaitsForCommitAndUsesCommittedETag(t *testing.T) {
	f, api, space := writeTree(t, Options{SpoolQuiet: 0, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	defer f.Close()
	root, parent := api.folders[0].ID, api.folders[0].RootNodeID
	nodeID := id.New("nod")
	api.children[root] = []Node{{ID: nodeID, ParentID: parent, Name: "edit.txt", Kind: "file", ETag: `"v1"`, Size: 3}}
	rootEntries(t, f, space)
	attr, errno := f.Lookup(context.Background(), space, "edit.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	commitEntered, finishCommit := make(chan struct{}), make(chan struct{})
	api.uploadPieceFn = func(_ context.Context, _ string, _ int64, _ io.Reader, size int64) (int64, string, error) {
		return size, "", nil
	}
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
		close(commitEntered)
		<-finishCommit
		return nodeID, nil
	}
	api.deleteNodeFn = func(_ context.Context, gotNode, etag string) error {
		if gotNode != nodeID || etag != `"v4"` {
			t.Errorf("delete used %q %q; want post-commit %q %q", gotNode, etag, nodeID, `"v4"`)
		}
		return nil
	}
	h, errno := f.OpenWrite(context.Background(), attr.Ino, false)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno := f.Write(h, 0, []byte("new")); errno != 0 {
		t.Fatal(errno)
	}
	if errno := f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-commitEntered:
	case <-time.After(time.Second):
		t.Fatal("commit did not start")
	}
	unlinked := make(chan syscall.Errno, 1)
	go func() { unlinked <- f.Unlink(context.Background(), space, "edit.txt") }()
	select {
	case errno := <-unlinked:
		t.Fatalf("unlink returned before commit completed: %v", errno)
	case <-time.After(30 * time.Millisecond):
	}
	close(finishCommit)
	select {
	case errno := <-unlinked:
		if errno != 0 {
			t.Fatalf("unlink errno = %v", errno)
		}
	case <-time.After(time.Second):
		t.Fatal("unlink did not finish after commit")
	}
	if len(api.commitCalls) != 1 || len(api.deleteNodes) != 1 || api.deleteEtags[0] != `"v4"` {
		t.Fatalf("commit/delete calls = %+v / %v", api.commitCalls, api.deleteEtags)
	}
}

func TestUnlinkSpoolOnlyFileDoesNotCallServer(t *testing.T) {
	f, api, space := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() }})
	defer f.Close()
	_, h, errno := f.Create(context.Background(), space, "local.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("local")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	if errno := f.Unlink(context.Background(), space, "local.txt"); errno != 0 {
		t.Fatalf("unlink spool-only errno = %v", errno)
	}
	if len(api.deleteNodes) != 0 || len(f.Pending()) != 0 {
		t.Fatalf("spool-only unlink called server or retained spool: deletes=%v pending=%v", api.deleteNodes, f.Pending())
	}
}

func TestRmdirUsesFreshListingAndRequiresEmpty(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	dirID, childID := id.New("nod"), id.New("nod")
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	api.children[root] = []Node{{ID: dirID, ParentID: parentID, Name: "dir", Kind: "dir", ETag: `"d1"`}}
	entries, errno := f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 1 {
		t.Fatalf("listing = %#v, %v", entries, errno)
	}
	// Warm the directory cache as empty, then add a child only to the server's fresh response.
	api.children[dirID] = nil
	if got, errno := f.Readdir(context.Background(), entries[0].Attr.Ino); errno != 0 || len(got) != 0 {
		t.Fatalf("empty listing = %#v, %v", got, errno)
	}
	calls := api.childrenCalls[dirID]
	api.childrenFn = func(ctx context.Context, parent string) ([]Node, error) {
		if parent == dirID {
			return []Node{{ID: childID, ParentID: dirID, Name: "child", Kind: "file", ETag: `"c1"`}}, nil
		}
		return nil, nil
	}
	if errno := f.Rmdir(context.Background(), space, "dir"); errno != syscall.ENOTEMPTY {
		t.Fatalf("nonempty rmdir errno = %v", errno)
	}
	if api.childrenCalls[dirID] <= calls {
		t.Fatal("rmdir did not fetch a fresh directory listing")
	}
	api.childrenFn = func(context.Context, string) ([]Node, error) { return nil, nil }
	api.deleteNodeFn = func(_ context.Context, node, etag string) error {
		if node != dirID || etag != `"d1"` {
			t.Fatalf("rmdir delete = %q %q", node, etag)
		}
		return nil
	}
	if errno := f.Rmdir(context.Background(), space, "dir"); errno != 0 {
		t.Fatalf("empty rmdir errno = %v", errno)
	}
}

func TestRenameNoReplaceExchangeSubtreeAndMoveETag(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	dirID, fileID := id.New("nod"), id.New("nod")
	api.children[root] = []Node{{ID: dirID, ParentID: parentID, Name: "dir", Kind: "dir", ETag: `"d1"`}, {ID: fileID, ParentID: parentID, Name: "file", Kind: "file", ETag: `"f1"`}}
	entries, errno := f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 2 {
		t.Fatalf("listing = %#v, %v", entries, errno)
	}
	var dir, file uint64
	for _, e := range entries {
		if e.Name == "dir" {
			dir = e.Attr.Ino
		}
		if e.Name == "file" {
			file = e.Attr.Ino
		}
	}
	children, errno := f.Readdir(context.Background(), dir)
	if errno != 0 || len(children) != 0 {
		t.Fatalf("child listing = %#v, %v", children, errno)
	}
	if errno := f.Rename(context.Background(), space, "file", space, "dir", 1); errno != syscall.EEXIST {
		t.Fatalf("NOREPLACE errno = %v", errno)
	}
	if errno := f.Rename(context.Background(), space, "file", space, "renamed", 2); errno != syscall.EINVAL {
		t.Fatalf("EXCHANGE errno = %v", errno)
	}
	if errno := f.Rename(context.Background(), space, "dir", dir, "inside", 0); errno != syscall.EINVAL {
		t.Fatalf("subtree errno = %v", errno)
	}
	if errno := f.Rename(context.Background(), space, "file", space, "file", 0); errno != 0 {
		t.Fatalf("same-name rename errno = %v", errno)
	}
	if len(api.moveTargets) != 0 {
		t.Fatalf("same-name rename called move: %+v", api.moveTargets)
	}
	api.moveNodeFn = func(_ context.Context, node, etag string, target MoveTarget) (Node, error) {
		if node != fileID || etag != `"f1"` || target.OnConflict != "fail" {
			t.Fatalf("move args = %q %q %+v", node, etag, target)
		}
		return Node{ID: node, ParentID: target.Parent, Name: target.Name, Kind: "file", ETag: `"f2"`}, nil
	}
	if errno := f.Rename(context.Background(), space, "file", space, "renamed", 0); errno != 0 {
		t.Fatalf("rename errno = %v", errno)
	}
	got, errno := f.Lookup(context.Background(), space, "renamed")
	if errno != 0 || got.Ino != file {
		t.Fatalf("renamed lookup = %+v, %v; want inode %d", got, errno, file)
	}
	if _, errno = f.Lookup(context.Background(), space, "file"); errno != syscall.ENOENT {
		t.Fatalf("old name errno = %v", errno)
	}
}

func TestRenameAcrossSpacesAndReplaceChecksDestinationETag(t *testing.T) {
	api := newFake()
	personal, team := personalFolder(), teamFolder("Team")
	api.folders = []Folder{personal, team}
	sourceID, targetID := id.New("nod"), id.New("nod")
	api.children[personal.ID] = []Node{{ID: sourceID, ParentID: personal.RootNodeID, Name: "source", Kind: "file", ETag: `"s1"`}}
	api.children[team.ID] = []Node{{ID: targetID, ParentID: team.RootNodeID, Name: "target", Kind: "file", ETag: `"t1"`}}
	f := testFS(t, api, Options{})
	root := rootEntries(t, f, inoRoot)
	personalIno, teamIno := root[personalFolderName].Attr.Ino, root["Team"].Attr.Ino
	personalEntries := rootEntries(t, f, personalIno)
	sourceIno := personalEntries["source"].Attr.Ino
	rootEntries(t, f, teamIno)
	api.moveNodeFn = func(_ context.Context, node, etag string, target MoveTarget) (Node, error) {
		if node != sourceID || etag != `"s1"` || target.Folder != team.ID || target.Parent != team.RootNodeID || target.Name != "target" || target.OnConflict != "replace" {
			t.Fatalf("move args %q %q %+v", node, etag, target)
		}
		return Node{ID: node, ParentID: target.Parent, Name: target.Name, Kind: "file", ETag: `"s2"`}, nil
	}
	if errno := f.Rename(context.Background(), personalIno, "source", teamIno, "target", 0); errno != 0 {
		t.Fatalf("cross-space rename errno = %v", errno)
	}
	if len(api.moveTargets) != 1 || api.moveTargets[0].Folder != team.ID {
		t.Fatalf("move targets = %+v", api.moveTargets)
	}
	entries, errno := f.Readdir(context.Background(), teamIno)
	if errno != 0 || len(entries) != 1 || entries[0].Name != "target" {
		t.Fatalf("destination entries = %+v, %v", entries, errno)
	}
	if entries[0].Attr.Ino != sourceIno {
		t.Fatalf("cross-space move changed inode %d to %d", sourceIno, entries[0].Attr.Ino)
	}
}

func TestRenameReplacementDiscardsTargetSpoolAndUpload(t *testing.T) {
	for _, spoolSource := range []bool{false, true} {
		name := "committed source"
		if spoolSource {
			name = "pending source"
		}
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			sleepUntilClose := func(ctx context.Context, _ time.Duration) error {
				<-ctx.Done()
				return ctx.Err()
			}
			f, api, space := writeTree(t, Options{CacheDir: cache, Identity: "rename-replace-spool", SpoolQuiet: time.Hour, Sleep: sleepUntilClose})
			root, parent := api.folders[0].ID, api.folders[0].RootNodeID
			targetID, sourceID := id.New("nod"), id.New("nod")
			nodes := []Node{{ID: targetID, ParentID: parent, Name: "target.txt", Kind: "file", ETag: `"t1"`}}
			if !spoolSource {
				nodes = append(nodes, Node{ID: sourceID, ParentID: parent, Name: "source.txt", Kind: "file", ETag: `"s1"`})
			}
			api.children[root] = nodes
			rootEntries(t, f, space)
			targetAttr, errno := f.Lookup(context.Background(), space, "target.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			h, errno := f.OpenWrite(context.Background(), targetAttr.Ino, true)
			if errno != 0 {
				t.Fatal(errno)
			}
			if _, errno := f.Write(h, 0, []byte("pending target data")); errno != 0 {
				t.Fatal(errno)
			}
			if errno := f.Release(h); errno != 0 {
				t.Fatal(errno)
			}
			f.mu.Lock()
			targetSpool := f.spools[targetAttr.Ino]
			targetUploadID := "upl_target_pending"
			targetSpool.UploadID = targetUploadID
			targetSpool.DeleteUploads = []string{"upl_target_old"}
			targetSpoolID, dataPath, recordPath := targetSpool.ID, targetSpool.dataPath, targetSpool.recordPath
			f.mu.Unlock()
			api.mu.Lock()
			api.uploads[targetUploadID] = []byte("pending")
			api.uploads["upl_target_old"] = []byte("old")
			api.mu.Unlock()
			if err := f.saveSpool(targetSpool); err != nil {
				t.Fatal(err)
			}

			if spoolSource {
				_, h, errno := f.Create(context.Background(), space, "source.txt")
				if errno != 0 {
					t.Fatal(errno)
				}
				if _, errno = f.Write(h, 0, []byte("pending source")); errno != 0 {
					t.Fatal(errno)
				}
				if errno = f.Release(h); errno != 0 {
					t.Fatal(errno)
				}
			}
			if errno := f.Rename(context.Background(), space, "source.txt", space, "target.txt", 0); errno != 0 {
				t.Fatalf("rename errno = %v", errno)
			}
			for _, path := range []string{dataPath, recordPath} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("replaced spool file remains at %s: %v", path, err)
				}
			}
			for _, want := range []string{"upl_target_pending", "upl_target_old"} {
				found := false
				for _, got := range api.deleteCalls {
					found = found || got == want
				}
				if !found {
					t.Fatalf("replacement did not delete upload %q: %v", want, api.deleteCalls)
				}
			}
			f.Close()
			remount := testFS(t, api, Options{CacheDir: cache, Identity: "rename-replace-spool", SpoolQuiet: time.Hour, Sleep: sleepUntilClose})
			defer remount.Close()
			remount.mu.Lock()
			for _, pending := range remount.spools {
				if pending.ID == targetSpoolID {
					remount.mu.Unlock()
					t.Fatalf("target spool %s reappeared after remount", targetSpoolID)
				}
			}
			pendingCount := len(remount.spools)
			remount.mu.Unlock()
			if spoolSource && pendingCount != 1 {
				t.Fatalf("source spool should remain as the renamed target; pending count=%d", pendingCount)
			}
			if !spoolSource && pendingCount != 0 {
				t.Fatalf("committed replacement left a pending spool: %v", remount.Pending())
			}
		})
	}
}

func TestPendingAtomicRenameDoesNotWaitForUploadTransfer(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	targetID := id.New("nod")
	target := Node{ID: targetID, ParentID: parentID, Name: "original.txt", Kind: "file", ETag: `"t1"`}
	api.children[root] = []Node{target}
	api.children[api.folders[0].ID] = []Node{target}
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatal(errno)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	pieceCalls := 0
	api.uploadPieceFn = func(ctx context.Context, _ string, _ int64, _ io.Reader, size int64) (int64, string, error) {
		pieceCalls++
		if pieceCalls == 1 {
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
				return 0, "", ctx.Err()
			}
		}
		return size, "", nil
	}
	_, handle, errno := f.Create(context.Background(), space, "temp.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(handle, 0, []byte("new version")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(handle); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("upload did not enter its slow piece")
	}
	started := time.Now()
	if errno = f.Rename(context.Background(), space, "temp.txt", space, "original.txt", 0); errno != 0 {
		t.Fatalf("pending rename errno = %v", errno)
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("rename waited %v for an upload transfer", elapsed)
	}
	close(resume)
	waitNoPending(t, f)
	if len(api.commitCalls) != 1 || api.commitCalls[0].Name != "original.txt" || api.commitCalls[0].OnConflict != "replace" {
		t.Fatalf("retargeted commit = %+v", api.commitCalls)
	}
	entries, errno := f.Readdir(context.Background(), space)
	if errno != 0 || len(entries) != 1 || entries[0].Attr.Ino == 0 {
		t.Fatalf("post-save listing = %+v, %v", entries, errno)
	}
	if entries[0].Name != "original.txt" {
		t.Fatalf("post-save name = %q", entries[0].Name)
	}
	if api.children[root][0].ID != targetID {
		t.Fatalf("identity changed from %s to %s", targetID, api.children[root][0].ID)
	}
}

func TestPendingRenameAcrossParentsRestartsUploadAtDestination(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "new file"
		if replace {
			name = "replace existing file"
		}
		t.Run(name, func(t *testing.T) {
			f, api, space := writeTree(t, Options{SpoolQuiet: 0})
			defer f.Close()
			subdir, errno := f.Mkdir(context.Background(), space, "sub")
			if errno != 0 {
				t.Fatal(errno)
			}
			root, rootNode := api.folders[0].ID, api.folders[0].RootNodeID
			f.mu.Lock()
			subID := f.recs[subdir.Ino].node
			f.mu.Unlock()
			api.children[root] = []Node{{ID: subID, ParentID: rootNode, Name: "sub", Kind: "dir", ETag: `"d1"`}}
			api.children[subID] = nil
			var targetID string
			if replace {
				targetID = id.New("nod")
				api.children[subID] = []Node{{ID: targetID, ParentID: subID, Name: "target.txt", Kind: "file", ETag: `"t1"`}}
				if _, errno = f.Readdir(context.Background(), subdir.Ino); errno != 0 {
					t.Fatal(errno)
				}
			}

			firstPiece, oldUpload, release := make(chan struct{}), make(chan string, 1), make(chan struct{})
			// pieceDone closes when the held piece goes on: the rename must return before it does.
			pieceDone := make(chan struct{})
			pieceCalls := 0
			var pieceMu sync.Mutex
			api.uploadPieceBeforeFn = func(ctx context.Context, uploadID string, _ int64, _ int64) {
				pieceMu.Lock()
				pieceCalls++
				first := pieceCalls == 1
				pieceMu.Unlock()
				if first {
					oldUpload <- uploadID
					close(firstPiece)
					<-release
					close(pieceDone)
				}
			}
			_, handle, errno := f.Create(context.Background(), space, "temp.txt")
			if errno != 0 {
				t.Fatal(errno)
			}
			if _, errno = f.Write(handle, 0, []byte("new contents")); errno != 0 {
				t.Fatal(errno)
			}
			if errno = f.Release(handle); errno != 0 {
				t.Fatal(errno)
			}
			select {
			case <-firstPiece:
			case <-time.After(pollLimit):
				t.Fatal("upload did not enter its slow piece")
			}
			oldID := <-oldUpload
			destName := "moved.txt"
			if replace {
				destName = "target.txt"
			}
			// The rename must never wait for the bytes in flight: the piece stays held until the rename has returned. A
			// rename that waits for the transfer would wait for ever, so a generous bound turns that into a failure.
			renamed := make(chan struct{})
			renameErrno := errno
			go func() {
				renameErrno = f.Rename(context.Background(), space, "temp.txt", subdir.Ino, destName, 0)
				close(renamed)
			}()
			select {
			case <-renamed:
			case <-time.After(10 * time.Second):
				close(release)
				t.Fatal("cross-parent rename waited for the upload transfer")
			}
			select {
			case <-pieceDone:
				t.Fatal("the held piece went on before the rename returned")
			default:
			}
			close(release)
			if errno = renameErrno; errno != 0 {
				t.Fatalf("cross-parent rename errno = %v", errno)
			}
			until := time.Now().Add(pollLimit)
			for time.Now().Before(until) && len(f.Pending()) != 0 {
				time.Sleep(10 * time.Millisecond)
			}
			if pending := f.Pending(); len(pending) != 0 {
				api.mu.Lock()
				targets := append([]UploadTarget(nil), api.createTargets...)
				commits := append([]UploadTarget(nil), api.commitCalls...)
				api.mu.Unlock()
				if len(commits) > 3 {
					commits = commits[len(commits)-3:]
				}
				t.Fatalf("pending did not finish: %#v; upload targets=%+v commits=%+v", pending, targets, commits)
			}
			if len(api.createTargets) < 2 || api.createTargets[1].Parent != subID || api.createTargets[1].Folder != api.folders[0].ID {
				t.Fatalf("new upload was not bound to destination: %+v", api.createTargets)
			}
			if len(api.deleteCalls) == 0 || api.deleteCalls[0] != oldID {
				t.Fatalf("old upload session not deleted: old=%q deletes=%v", oldID, api.deleteCalls)
			}
			var saved *Node
			for i := range api.children[subID] {
				if api.children[subID][i].Name == destName {
					saved = &api.children[subID][i]
				}
			}
			if saved == nil {
				t.Fatalf("commit did not land in destination: %+v", api.children[subID])
			}
			if replace && saved.ID != targetID {
				t.Fatalf("replace changed target node ID %s to %s", targetID, saved.ID)
			}
		})
	}
}

func TestRenameWaitsForAnAlreadyStartedCommit(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	commitEntered, finishCommit, moved := make(chan struct{}), make(chan struct{}), make(chan struct{})
	nodeID := id.New("nod")
	api.uploadPieceFn = func(_ context.Context, _ string, _ int64, _ io.Reader, size int64) (int64, string, error) {
		return size, "", nil
	}
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
		close(commitEntered)
		<-finishCommit
		return nodeID, nil
	}
	api.moveNodeFn = func(_ context.Context, node, _ string, target MoveTarget) (Node, error) {
		if node != nodeID || target.Name != "renamed.txt" {
			t.Errorf("move after commit = %q %+v", node, target)
		}
		close(moved)
		return Node{ID: node, ParentID: target.Parent, Name: target.Name, Kind: "file", ETag: `"v2"`}, nil
	}
	_, handle, errno := f.Create(context.Background(), space, "source.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(handle, 0, []byte("data")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(handle); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-commitEntered:
	case <-time.After(time.Second):
		t.Fatal("commit did not start")
	}
	renameDone := make(chan syscall.Errno, 1)
	go func() { renameDone <- f.Rename(context.Background(), space, "source.txt", space, "renamed.txt", 0) }()
	select {
	case errno := <-renameDone:
		t.Fatalf("rename returned before commit completed: %v", errno)
	case <-moved:
		t.Fatal("move started before commit completed")
	case <-time.After(25 * time.Millisecond):
	}
	close(finishCommit)
	select {
	case errno := <-renameDone:
		if errno != 0 {
			t.Fatalf("rename errno = %v", errno)
		}
	case <-time.After(time.Second):
		t.Fatal("rename did not finish after commit")
	}
	select {
	case <-moved:
	case <-time.After(time.Second):
		t.Fatal("committed source was not moved")
	}
}

func TestCommittedRenameReplaceStaleTargetReturnsEIO(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	sourceID, targetID := id.New("nod"), id.New("nod")
	api.children[root] = []Node{{ID: sourceID, ParentID: parentID, Name: "source", Kind: "file", ETag: `"s1"`}, {ID: targetID, ParentID: parentID, Name: "target", Kind: "file", ETag: `"t1"`}}
	rootEntries(t, f, space)
	api.childrenFn = func(_ context.Context, parent string) ([]Node, error) {
		if parent == root {
			return []Node{{ID: sourceID, ParentID: parentID, Name: "source", Kind: "file", ETag: `"s1"`}, {ID: targetID, ParentID: parentID, Name: "target", Kind: "file", ETag: `"t2"`}}, nil
		}
		return nil, nil
	}
	if errno := f.Rename(context.Background(), space, "source", space, "target", 0); errno != syscall.EIO {
		t.Fatalf("stale target errno = %v", errno)
	}
	if len(api.moveTargets) != 0 {
		t.Fatalf("move called after stale target: %+v", api.moveTargets)
	}
}

func TestFileReplaceRequiresEmptyTargetFolderAndTrashesItFirst(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	sourceID, targetID, childID := id.New("nod"), id.New("nod"), id.New("nod")
	api.children[root] = []Node{{ID: sourceID, ParentID: parentID, Name: "source", Kind: "dir", ETag: `"s1"`}, {ID: targetID, ParentID: parentID, Name: "target", Kind: "dir", ETag: `"d1"`}}
	rootEntries(t, f, space)
	api.childrenFn = func(_ context.Context, parent string) ([]Node, error) {
		if parent == targetID {
			return []Node{{ID: childID, ParentID: targetID, Name: "child", Kind: "file", ETag: `"c1"`}}, nil
		}
		return nil, nil
	}
	if errno := f.Rename(context.Background(), space, "source", space, "target", 0); errno != syscall.ENOTEMPTY {
		t.Fatalf("nonempty folder replace errno = %v", errno)
	}
	if len(api.deleteNodes) != 0 || len(api.moveTargets) != 0 {
		t.Fatalf("nonempty folder was changed: deletes=%v moves=%+v", api.deleteNodes, api.moveTargets)
	}
	api.childrenFn = func(context.Context, string) ([]Node, error) { return nil, nil }
	api.deleteNodeFn = func(_ context.Context, node, etag string) error {
		if node != targetID || etag != `"d1"` {
			t.Fatalf("target trash = %q %q", node, etag)
		}
		return nil
	}
	api.moveNodeFn = func(_ context.Context, node, etag string, target MoveTarget) (Node, error) {
		if node != sourceID || target.OnConflict != "fail" {
			t.Fatalf("move after target trash = %q %+v", node, target)
		}
		return Node{ID: node, ParentID: target.Parent, Name: target.Name, Kind: "dir", ETag: `"s2"`}, nil
	}
	if errno := f.Rename(context.Background(), space, "source", space, "target", 0); errno != 0 {
		t.Fatalf("empty folder replace errno = %v", errno)
	}
	if len(api.deleteNodes) != 1 || api.deleteNodes[0] != targetID || len(api.moveTargets) != 1 || api.moveTargets[0].OnConflict != "fail" {
		t.Fatalf("replace calls: deletes=%v moves=%+v", api.deleteNodes, api.moveTargets)
	}
}

func TestRenameFileAndFolderTypeMismatchesDoNotCallServer(t *testing.T) {
	f, api, space := writeTree(t, Options{})
	defer f.Close()
	root, parentID := api.folders[0].ID, api.folders[0].RootNodeID
	dirID, fileID := id.New("nod"), id.New("nod")
	api.children[root] = []Node{{ID: dirID, ParentID: parentID, Name: "dir", Kind: "dir", ETag: `"d1"`}, {ID: fileID, ParentID: parentID, Name: "file", Kind: "file", ETag: `"f1"`}}
	rootEntries(t, f, space)
	if errno := f.Rename(context.Background(), space, "dir", space, "file", 0); errno != syscall.ENOTDIR {
		t.Fatalf("folder over file errno = %v", errno)
	}
	if errno := f.Rename(context.Background(), space, "file", space, "dir", 0); errno != syscall.EISDIR {
		t.Fatalf("file over folder errno = %v", errno)
	}
	if len(api.deleteNodes) != 0 || len(api.moveTargets) != 0 {
		t.Fatalf("type mismatch made server calls: deletes=%v moves=%+v", api.deleteNodes, api.moveTargets)
	}
}

func TestReadOnlyNamespaceOperations(t *testing.T) {
	f, _, space := writeTree(t, Options{ReadOnly: true})
	defer f.Close()
	if _, errno := f.Mkdir(context.Background(), space, "dir"); errno != syscall.EROFS {
		t.Fatalf("mkdir errno = %v", errno)
	}
	if errno := f.Unlink(context.Background(), space, "file"); errno != syscall.EROFS {
		t.Fatalf("unlink errno = %v", errno)
	}
	if errno := f.Rmdir(context.Background(), space, "dir"); errno != syscall.EROFS {
		t.Fatalf("rmdir errno = %v", errno)
	}
	if errno := f.Rename(context.Background(), space, "file", space, "new", 0); errno != syscall.EROFS {
		t.Fatalf("rename errno = %v", errno)
	}
}

func TestWriteErrnoMapsPermissionAndDeadline(t *testing.T) {
	if got := writeErrno(ErrForbidden); got != syscall.EACCES {
		t.Fatalf("forbidden errno = %v", got)
	}
	if got := writeErrno(context.DeadlineExceeded); got != syscall.EIO {
		t.Fatalf("deadline errno = %v", got)
	}
	if got := writeErrno(errors.New("unexpected")); got != syscall.EIO {
		t.Fatalf("unexpected errno = %v", got)
	}
}

func TestRenameCommittedFileWithPendingEditsRetargetsSpool(t *testing.T) {
	for _, intoOtherFolder := range []bool{false, true} {
		name := "same folder"
		if intoOtherFolder {
			name = "another folder"
		}
		t.Run(name, func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			team := teamFolder("Team")
			api.folders = []Folder{folder}
			if intoOtherFolder {
				api.folders = append(api.folders, team)
				api.children[team.ID] = nil
			}
			root := folder.RootNodeID
			nodeID := id.New("nod")
			file := Node{ID: nodeID, ParentID: root, Name: "f", Kind: "file", Size: 3, ETag: `"old"`}
			api.children[folder.ID] = []Node{file}
			gate := make(chan struct{})
			sleep := func(ctx context.Context, _ time.Duration) error {
				select {
				case <-gate:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			f := testFS(t, api, Options{SpoolQuiet: time.Hour, Sleep: sleep, MetaTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
			defer f.Close()
			spaces := rootEntries(t, f, inoRoot)
			space := spaces[personalFolderName].Attr.Ino
			destination := space
			if intoOtherFolder {
				if entry, ok := spaces["Team"]; ok {
					destination = entry.Attr.Ino
				}
				if destination == space {
					t.Fatal("destination folder missing")
				}
			}
			if _, errno := f.Readdir(context.Background(), space); errno != 0 {
				t.Fatal(errno)
			}
			if intoOtherFolder {
				if _, errno := f.Readdir(context.Background(), destination); errno != 0 {
					t.Fatal(errno)
				}
			}
			attr, errno := f.Lookup(context.Background(), space, "f")
			if errno != 0 {
				t.Fatal(errno)
			}
			h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
			if errno != 0 {
				t.Fatal(errno)
			}
			want := []byte("new committed bytes")
			if _, errno = f.Write(h, 0, want); errno != 0 {
				t.Fatal(errno)
			}
			if errno = f.Release(h); errno != 0 {
				t.Fatal(errno)
			}
			api.moveNodeFn = func(_ context.Context, movedID, _ string, target MoveTarget) (Node, error) {
				api.mu.Lock()
				defer api.mu.Unlock()
				for parent, nodes := range api.children {
					for i := range nodes {
						if nodes[i].ID == movedID {
							api.children[parent] = append(nodes[:i], nodes[i+1:]...)
							break
						}
					}
				}
				moved := Node{ID: movedID, ParentID: target.Parent, Name: target.Name, Kind: "file", Size: int64(len(want)), ETag: `"moved"`}
				parent := target.Parent
				if parent == "" {
					parent = target.Folder
				} else {
					for _, candidate := range api.folders {
						if parent == candidate.RootNodeID {
							parent = candidate.ID
							break
						}
					}
				}
				api.children[parent] = append(api.children[parent], moved)
				return moved, nil
			}
			if errno = f.Rename(context.Background(), space, "f", destination, "g", 0); errno != 0 {
				t.Fatalf("Rename errno = %v", errno)
			}
			close(gate)
			waitNoPending(t, f)
			api.mu.Lock()
			targets := append([]UploadTarget(nil), api.createTargets...)
			serverNodes := make([]Node, 0)
			for _, nodes := range api.children {
				serverNodes = append(serverNodes, nodes...)
			}
			api.mu.Unlock()
			if len(targets) != 1 || targets[0].IfMatch != `"moved"` || targets[0].Name != "g" || targets[0].OnConflict != "replace" {
				t.Fatalf("upload targets = %+v, want g with moved ETag and replace", targets)
			}
			foundG := false
			serverETag := ""
			for _, current := range serverNodes {
				if current.Name == "f" || strings.Contains(current.Name, "conflict") {
					t.Fatalf("old name or conflict copy remains on server: %+v", current)
				}
				if current.Name == "g" {
					foundG = true
					serverETag = current.ETag
					if current.Size != int64(len(want)) {
						t.Fatalf("server g size = %d, want %d", current.Size, len(want))
					}
				}
			}
			if !foundG {
				t.Fatalf("server has no g after rename: %+v", serverNodes)
			}
			api.readFn = contentReader(want, serverETag)
			if _, errno = f.Lookup(context.Background(), destination, "f"); errno != syscall.ENOENT {
				t.Fatalf("old name lookup errno = %v", errno)
			}
			gotAttr, errno := f.Lookup(context.Background(), destination, "g")
			if errno != 0 || gotAttr.Ino != attr.Ino {
				t.Fatalf("new name lookup = %+v, %v", gotAttr, errno)
			}
			readHandle, errno := f.Open(context.Background(), gotAttr.Ino)
			if errno != 0 {
				t.Fatal(errno)
			}
			got, errno := f.Read(context.Background(), gotAttr.Ino, readHandle, 0, len(want))
			if errno != 0 || string(got) != string(want) {
				f.mu.Lock()
				rec := f.recs[gotAttr.Ino]
				f.mu.Unlock()
				t.Fatalf("renamed bytes = %q, %v (handle=%+v serverETag=%q rec=%+v reads=%d)", got, errno, readHandle, serverETag, rec, api.reads())
			}
		})
	}
}

func TestPendingNewRenameOverExistingNameKeepsCachedName(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	root := folder.RootNodeID
	existing := Node{ID: id.New("nod"), ParentID: root, Name: "f", Kind: "file", Size: 3, ETag: `"old"`}
	api.children[folder.ID] = []Node{existing}
	gate := make(chan struct{})
	sleep := func(ctx context.Context, _ time.Duration) error {
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f := testFS(t, api, Options{Folder: folder.ID, SpoolQuiet: time.Hour, Sleep: sleep, MetaTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	defer f.Close()
	space := uint64(inoRoot)
	rootEntries(t, f, space)
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatal(errno)
	}
	attr, handle, errno := f.Create(context.Background(), space, "tmp")
	if errno != 0 {
		t.Fatal(errno)
	}
	want := []byte("replacement bytes")
	if _, errno = f.Write(handle, 0, want); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(handle); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Rename(context.Background(), space, "tmp", space, "f", 0); errno != 0 {
		t.Fatalf("Rename errno = %v", errno)
	}
	close(gate)
	waitNoPending(t, f)
	api.readFn = contentReader(want, `"v2"`)
	gotAttr, errno := f.Lookup(context.Background(), space, "f")
	if errno != 0 || gotAttr.Ino != attr.Ino {
		t.Fatalf("Lookup(f) = %+v, %v", gotAttr, errno)
	}
	readHandle, errno := f.Open(context.Background(), gotAttr.Ino)
	if errno != 0 {
		t.Fatal(errno)
	}
	got, errno := f.Read(context.Background(), gotAttr.Ino, readHandle, 0, len(want))
	if errno != 0 || string(got) != string(want) {
		t.Fatalf("replacement bytes = %q, %v", got, errno)
	}
}
