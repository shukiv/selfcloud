// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

func writeTree(t *testing.T, o Options) (*FS, *fakeAPI, uint64) {
	t.Helper()
	a := newFake()
	folder := personalFolder()
	a.folders = []Folder{folder}
	a.shared = []Node{}
	a.children[folder.ID] = nil
	f := testFS(t, a, o)
	entries, e := f.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if entry.Name == personalFolderName {
			return f, a, entry.Attr.Ino
		}
	}
	t.Fatal("personal folder missing")
	return nil, nil, 0
}

// blockSpoolUploadUntilClose keeps the fake clock's instant Sleep from uploading during spool assertions.
func blockSpoolUploadUntilClose(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

// pollLimit bounds the tests' waits for something the mount does in the background. Each wait stops as soon as its
// condition holds, so the limit costs nothing when the test passes; it only has to outlast a loaded gate machine, where
// the spool's disk writes slow down several times.
const pollLimit = 30 * time.Second

func waitNoPending(t *testing.T, f *FS) {
	waitNoPendingWithin(t, f, pollLimit)
}

func waitNoPendingWithin(t *testing.T, f *FS, d time.Duration) {
	t.Helper()
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		if len(f.Pending()) == 0 {
			return
		}
		time.Sleep(time.Millisecond * 10)
	}
	t.Fatalf("pending did not finish: %#v", f.Pending())
}

func waitGone(t *testing.T, path string) {
	t.Helper()
	until := time.Now().Add(pollLimit)
	var lastErr error
	for time.Now().Before(until) {
		_, lastErr = os.Stat(path)
		if os.IsNotExist(lastErr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("path still exists after waiting: %q: %v", path, lastErr)
}

type spoolSnapshot struct {
	dataPath, recordPath, state, uploadID, nodeID, conflictName, parentRoute string
	generation                                                               uint64
	size                                                                     int64
	busy, scheduled                                                          bool
	entry                                                                    *spoolEntry
}

func snapshotSpool(f *FS, ino uint64) (spoolSnapshot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.spools[ino]
	if s == nil {
		return spoolSnapshot{}, false
	}
	return spoolSnapshot{
		dataPath: s.dataPath, recordPath: s.recordPath, state: s.State, uploadID: s.UploadID,
		nodeID: s.NodeID, conflictName: s.ConflictName, parentRoute: s.ParentRoute,
		generation: s.generation, size: s.Size, busy: s.busy, scheduled: s.scheduled, entry: s,
	}, true
}

type reopenOnCreate struct {
	*fakeAPI
	hook func() (string, error)
}

type reopenAfterCommitAPI struct {
	*fakeAPI
	hook func(string)
}

type signalChildrenAPI struct {
	*fakeAPI
	called chan struct{}
}

func (a *signalChildrenAPI) Children(ctx context.Context, parent string) ([]Node, error) {
	nodes, err := a.fakeAPI.Children(ctx, parent)
	select {
	case a.called <- struct{}{}:
	default:
	}
	return nodes, err
}

func (a *reopenAfterCommitAPI) UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (int64, string, string, error) {
	return a.fakeAPI.UploadPiece(ctx, uploadID, off, piece)
}

func (a *reopenAfterCommitAPI) CommitUpload(ctx context.Context, uploadID, name, onConflict string, ifMatch *string) (string, string, error) {
	node, etag, err := a.fakeAPI.CommitUpload(ctx, uploadID, name, onConflict, ifMatch)
	if err == nil && a.hook != nil {
		hook := a.hook
		a.hook = nil
		hook(node)
	}
	return node, etag, err
}

func (a *reopenOnCreate) CreateUpload(ctx context.Context, target UploadTarget, size int64) (string, string, string, error) {
	if a.hook != nil {
		hook := a.hook
		a.hook = nil
		key, err := hook()
		return key, "", "", err
	}
	return a.fakeAPI.CreateUpload(ctx, target, size)
}

func TestSpoolCreateWriteReleaseAndOverlay(t *testing.T) {
	committing := make(chan struct{})
	allow := make(chan struct{})
	var target UploadTarget
	var length int64
	f, a, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a.createUploadFn = func(_ context.Context, tgt UploadTarget, size int64) (string, error) {
		target = tgt
		length = size
		a.uploads["upl_local"] = nil
		return "upl_local", nil
	}
	a.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return off, "", err
		}
		close(committing)
		<-allow
		return off + int64(len(b)), "nod_saved", nil
	}
	attr, h, e := f.Create(context.Background(), parent, "draft.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("hello")); e != 0 {
		t.Fatal(e)
	}
	entries, e := f.Readdir(context.Background(), parent)
	if e != 0 {
		t.Fatal(e)
	}
	found := false
	for _, x := range entries {
		if x.Name == "draft.txt" && x.Attr.Size == 5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("spooled file not listed: %#v", entries)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case <-committing:
	case <-time.After(time.Second):
		t.Fatal("upload did not reach commit")
	}
	spool, ok := snapshotSpool(f, attr.Ino)
	if !ok {
		t.Fatal("spool disappeared before commit")
	}
	spoolPath, spoolRecordPath := spool.dataPath, spool.recordPath
	if length != 5 || target.Name != "draft.txt" {
		t.Fatalf("upload target %#v length %d", target, length)
	}
	if _, err := os.Stat(spoolPath); err != nil {
		t.Fatalf("spool removed before commit: %v", err)
	}
	close(allow)
	waitNoPending(t, f)
	waitGone(t, spoolPath)
	waitGone(t, spoolRecordPath)
	f.mu.Lock()
	gotNode, gotETag := f.recs[attr.Ino].node, f.recs[attr.Ino].etag
	f.mu.Unlock()
	if gotNode != "nod_saved" || gotETag != `"v3"` {
		t.Fatalf("new-file final PATCH node/ETag = %q %q", gotNode, gotETag)
	}
	if _, errno := f.Open(context.Background(), attr.Ino); errno != 0 {
		t.Fatalf("Open after new-file completion: %v", errno)
	}
}

func TestRenameNewFileRekeysItsInode(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	var uploaded string
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return off, "", err
		}
		uploaded += string(b)
		api.uploads[key] = append(api.uploads[key], b...)
		return off + int64(len(b)), "", nil
	}
	old, oldHandle, errno := f.Create(context.Background(), parent, "f")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(oldHandle, 0, []byte("one")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Rename(context.Background(), parent, "f", parent, "f.bak", 0); errno != 0 {
		t.Fatal(errno)
	}
	current, currentHandle, errno := f.Create(context.Background(), parent, "f")
	if errno != 0 {
		t.Fatal(errno)
	}
	if current.Ino == old.Ino {
		t.Fatal("renamed file and replacement share an inode")
	}
	if _, errno = f.Write(currentHandle, 0, []byte("two")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Unlink(context.Background(), parent, "f.bak"); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(oldHandle); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(currentHandle); errno != 0 {
		t.Fatal(errno)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.commitCalls) != 1 || api.commitCalls[0].Name != "f" || uploaded != "two" {
		t.Fatalf("upload target=%+v content=%q; commits=%d", api.commitCalls, uploaded, len(api.commitCalls))
	}
}

func assertSpoolTotal(t *testing.T, f *FS, notes ...*concurrentNotes) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var sum int64
	for _, s := range f.spools {
		sum += s.Size
	}
	if f.spoolTotal != sum {
		if len(notes) != 0 {
			fatalWithNotes(t, notes[0], "spoolTotal=%d, live spool sizes sum to %d", f.spoolTotal, sum)
		}
		t.Fatalf("spoolTotal=%d, live spool sizes sum to %d", f.spoolTotal, sum)
	}
}

type concurrentNotes struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (n *concurrentNotes) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.b.Write(p)
}

func (n *concurrentNotes) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.b.String()
}

func fatalWithNotes(t *testing.T, notes *concurrentNotes, format string, args ...any) {
	t.Helper()
	t.Fatalf(format+"; notes: %s", append(args, notes.String())...)
}

func TestConcurrentOpenWriteUsesOneSeededSpool(t *testing.T) {
	notes := &concurrentNotes{}
	f, api, _ := writeTree(t, Options{ReadTimeout: pollLimit, SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Notes: notes})
	folder := api.folders[0]
	node := Node{ID: "node_seed", ParentID: folder.ID, Name: "seed.txt", Kind: "file", ETag: `"v1"`, Size: 4}
	var uploaded string
	api.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return off, "", err
		}
		uploaded += string(b)
		return off + int64(len(b)), node.ID, nil
	}
	f.mu.Lock()
	ino := f.inoLocked(inoKey{space: folder.ID, node: node.ID})
	f.recs[ino] = &nodeRec{ino: ino, space: folder.ID, node: node.ID, route: node.ID, name: node.Name, serverName: node.Name, file: true, size: node.Size, etag: node.ETag, parent: folder.ID}
	f.mu.Unlock()
	entered := make(chan struct{}, 2)
	allow := make(chan struct{})
	api.readFn = func(_ context.Context, _ string, _ string, off, n int64) ([]byte, error) {
		entered <- struct{}{}
		<-allow
		return []byte("seed")[off : off+n], nil
	}
	results := make(chan struct {
		h uint64
		e syscall.Errno
	}, 2)
	open := func() {
		h, e := f.OpenWrite(context.Background(), ino, false)
		results <- struct {
			h uint64
			e syscall.Errno
		}{h, e}
	}
	go open()
	select {
	case <-entered:
	case <-time.After(pollLimit):
		fatalWithNotes(t, notes, "first open did not enter the seed read")
	}
	// Let the second seed issue its own API read so both opens pause before spool creation.
	f.mu.Lock()
	delete(f.fetches, keyFor(node.ID, node.ETag, 0))
	f.mu.Unlock()
	go open()
	select {
	case <-entered:
	case <-time.After(pollLimit):
		fatalWithNotes(t, notes, "second open did not enter the seed read")
	}
	close(allow)
	var handles []uint64
	var errno syscall.Errno
	for range 2 {
		result := <-results
		if result.e != 0 {
			fatalWithNotes(t, notes, "OpenWrite errno %v", result.e)
		}
		handles = append(handles, result.h)
	}
	f.mu.Lock()
	spools := len(f.spools)
	f.mu.Unlock()
	if spools != 1 {
		fatalWithNotes(t, notes, "got %d spools for one inode", spools)
	}
	assertSpoolTotal(t, f, notes)
	if _, errno = f.Write(handles[0], 0, []byte("A")); errno != 0 {
		fatalWithNotes(t, notes, "first Write errno %v", errno)
	}
	if _, errno = f.Write(handles[1], 1, []byte("B")); errno != 0 {
		fatalWithNotes(t, notes, "second Write errno %v", errno)
	}
	assertSpoolTotal(t, f, notes)
	if errno = f.Release(handles[0]); errno != 0 {
		fatalWithNotes(t, notes, "first Release errno %v", errno)
	}
	assertSpoolTotal(t, f, notes)
	if errno = f.Release(handles[1]); errno != 0 {
		fatalWithNotes(t, notes, "second Release errno %v", errno)
	}
	waitNoPending(t, f)
	assertSpoolTotal(t, f, notes)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) != 1 || uploaded != "ABed" {
		fatalWithNotes(t, notes, "upload count=%d content=%q, want one upload containing both writes", len(api.createTargets), uploaded)
	}
}

func TestTruncateOpenDuringSeedUsesEmptyWinningSpool(t *testing.T) {
	notes := &concurrentNotes{}
	f, api, _ := writeTree(t, Options{ReadTimeout: pollLimit, SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Notes: notes})
	folder := api.folders[0]
	node := Node{ID: "node_truncate", ParentID: folder.ID, Name: "seed.txt", Kind: "file", ETag: `"v1"`, Size: 4}
	f.mu.Lock()
	ino := f.inoLocked(inoKey{space: folder.ID, node: node.ID})
	f.recs[ino] = &nodeRec{ino: ino, space: folder.ID, node: node.ID, route: node.ID, name: node.Name, serverName: node.Name, file: true, size: node.Size, etag: node.ETag, parent: folder.ID}
	f.mu.Unlock()
	entered := make(chan struct{}, 1)
	allow := make(chan struct{})
	api.readFn = func(_ context.Context, _ string, _ string, off, n int64) ([]byte, error) {
		entered <- struct{}{}
		<-allow
		return []byte("seed")[off : off+n], nil
	}
	seedResult := make(chan struct {
		h uint64
		e syscall.Errno
	}, 1)
	go func() {
		h, e := f.OpenWrite(context.Background(), ino, false)
		seedResult <- struct {
			h uint64
			e syscall.Errno
		}{h, e}
	}()
	select {
	case <-entered:
	case <-time.After(pollLimit):
		fatalWithNotes(t, notes, "seed read did not start")
	}
	truncate, truncateErr := f.OpenWrite(context.Background(), ino, true)
	if truncateErr != 0 {
		fatalWithNotes(t, notes, "truncate OpenWrite errno %v", truncateErr)
	}
	if spool, ok := snapshotSpool(f, ino); !ok || spool.size != 0 {
		fatalWithNotes(t, notes, "truncate spool = %+v, exists=%v", spool, ok)
	}
	assertSpoolTotal(t, f, notes)
	var errno syscall.Errno
	close(allow)
	seed := <-seedResult
	if seed.e != 0 {
		fatalWithNotes(t, notes, "seed OpenWrite errno %v", seed.e)
	}
	if spool, ok := snapshotSpool(f, ino); !ok || spool.size != 0 {
		fatalWithNotes(t, notes, "winning spool = %+v, exists=%v", spool, ok)
	}
	assertSpoolTotal(t, f, notes)
	if errno = f.Release(seed.h); errno != 0 {
		fatalWithNotes(t, notes, "seed Release errno %v", errno)
	}
	if errno = f.Release(truncate); errno != 0 {
		fatalWithNotes(t, notes, "truncate Release errno %v", errno)
	}
	waitNoPending(t, f)
	assertSpoolTotal(t, f, notes)
}

func TestOpenWriteSeedCreateFailureIsNoted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory permissions do not block root")
	}
	notes := &concurrentNotes{}
	f, api, _ := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Notes: notes})
	folder := api.folders[0]
	node := Node{ID: "node_seed_denied", ParentID: folder.ID, Name: "seed.txt", Kind: "file", ETag: `"v1"`, Size: 4}
	f.mu.Lock()
	ino := f.inoLocked(inoKey{space: folder.ID, node: node.ID})
	f.recs[ino] = &nodeRec{ino: ino, space: folder.ID, node: node.ID, route: node.ID, name: node.Name, serverName: node.Name, file: true, size: node.Size, etag: node.ETag, parent: folder.ID}
	f.mu.Unlock()
	spoolDir := f.spoolDir
	if err := os.Chmod(spoolDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(spoolDir, 0o700)

	if _, errno := f.OpenWrite(context.Background(), ino, false); errno != syscall.ENOSPC {
		t.Fatalf("OpenWrite errno = %v, want %v; notes: %s", errno, syscall.ENOSPC, notes.String())
	}
	got := notes.String()
	if !strings.Contains(got, "file cannot be opened for writing: creating seed file: no space left on device:") || !strings.Contains(got, "permission denied") {
		t.Fatalf("seed create failure note = %q", got)
	}
}

func TestSpoolListingKeepsCommittedFile(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "visible.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("visible")); e != 0 {
		t.Fatal(e)
	}
	before, e := f.Lookup(context.Background(), parent, "visible.txt")
	if e != 0 || before.Size != 7 {
		t.Fatalf("pre-commit listing attr=%+v errno=%v", before, e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	after, e := f.Lookup(context.Background(), parent, "visible.txt")
	if e != 0 || after.Size != 7 {
		t.Fatalf("post-commit listing attr=%+v errno=%v", after, e)
	}
}

func TestReopenDuringUploadCancelsServerUpload(t *testing.T) {
	entered := make(chan struct{}, 1)
	var mu sync.Mutex
	calls := 0
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	api.createUploadFn = func(_ context.Context, _ UploadTarget, _ int64) (string, error) {
		api.uploads["upl_cancel"] = nil
		return "upl_cancel", nil
	}
	api.deleteUploadFn = func(ctx context.Context, _ string) error {
		if ctx.Err() != nil {
			t.Errorf("cleanup context was cancelled: %v", ctx.Err())
		}
		return nil
	}
	// The piece parks while its body is still being written (before the fake's WroteRequest), so a reopen cancels it
	// at once: the server cannot complete a piece it has not fully read.
	api.uploadPieceBeforeFn = func(ctx context.Context, _ string, _ int64, _ int64) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			entered <- struct{}{}
			<-ctx.Done()
		}
	}
	api.uploadPieceFn = func(context.Context, string, int64, io.Reader, int64) (int64, string, error) {
		return 0, "", ErrTransient
	}
	attr, h, e := f.Create(context.Background(), parent, "cancel.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("content")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("upload piece did not start")
	}
	h2, e := f.OpenWrite(context.Background(), attr.Ino, false)
	if e != 0 {
		t.Fatalf("reopen errno %v", e)
	}
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		api.mu.Lock()
		deleted := len(api.deleteCalls)
		api.mu.Unlock()
		if deleted > 0 {
			break
		}
		time.Sleep(time.Millisecond * 5)
	}
	api.mu.Lock()
	deleted := len(api.deleteCalls)
	commits := len(api.commitCalls)
	api.mu.Unlock()
	if deleted != 1 || commits != 0 {
		t.Fatalf("reopen delete calls=%d commits=%d", deleted, commits)
	}
}

func TestAwaitingCreateUploadFromStaleGenerationIsDeleted(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	attr, h, errno := f.Create(context.Background(), parent, "zero.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	orphan := id.New("upl")
	reopenedCh := make(chan uint64, 1)
	w := &reopenOnCreate{fakeAPI: api}
	f.api = w
	w.hook = func() (string, error) {
		reopened, errno := f.OpenWrite(context.Background(), attr.Ino, false)
		if errno != 0 {
			return "", fmt.Errorf("reopen: %v", errno)
		}
		api.mu.Lock()
		api.uploads[orphan] = nil
		api.mu.Unlock()
		ae := &client.APIError{Status: 412, Details: map[string]any{"upload_id": orphan, "state": "awaiting_commit"}}
		reopenedCh <- reopened
		return "", fmt.Errorf("%w: %w", ErrAwaitingCommit, ae)
	}
	f.Release(h)
	var reopened uint64
	select {
	case reopened = <-reopenedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("CreateUpload did not reopen the spool")
	}
	deleted, stillOpen := false, true
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		api.mu.Lock()
		deleted = false
		for _, got := range api.deleteCalls {
			if got == orphan {
				deleted = true
			}
		}
		_, stillOpen = api.uploads[orphan]
		api.mu.Unlock()
		if deleted {
			break
		}
		time.Sleep(time.Millisecond * 5)
	}
	if !deleted || stillOpen {
		t.Fatalf("stale awaiting upload was not cleaned up: deleted=%v open=%v", deleted, stillOpen)
	}
	f.Release(reopened)
	waitNoPending(t, f)
}

func TestStaleCommitDoesNotAdoptAnotherWritersETag(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	nodeID := id.New("nod")
	api.folders = []Folder{folder}
	api.shared = []Node{}
	api.children[folder.ID] = []Node{{ID: nodeID, ParentID: folder.ID, Name: "etag.txt", Kind: "file", ETag: `"v1"`, Size: 3}}
	api.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, n int64) (int64, string, error) {
		_, _ = io.Copy(io.Discard, r)
		return off + n, "", &client.APIError{Status: 409, Details: map[string]any{"state": "awaiting_commit"}}
	}
	api.commitUploadFn = func(_ context.Context, _ string, name, _ string, _ *string) (string, error) {
		return nodeID, nil
	}
	f := testFS(t, api, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var parent, ino uint64
	for _, entry := range entries {
		if entry.Name == personalFolderName {
			parent = entry.Attr.Ino
		}
	}
	attr, errno := f.Lookup(context.Background(), parent, "etag.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	ino = attr.Ino
	w := &reopenAfterCommitAPI{fakeAPI: api}
	f.api = w
	committed := make(chan uint64, 1)
	w.hook = func(string) {
		h2, errno := f.OpenWrite(context.Background(), ino, true)
		if errno != 0 {
			t.Errorf("reopen during commit: %v", errno)
			return
		}
		if _, errno = f.Write(h2, 0, []byte("gen2")); errno != 0 {
			t.Errorf("write reopened generation: %v", errno)
			return
		}
		api.mu.Lock()
		nodes := api.children[folder.ID]
		nodes[0].ETag = `"other-writer"`
		api.children[folder.ID] = nodes
		api.mu.Unlock()
		committed <- h2
	}
	h, errno := f.OpenWrite(context.Background(), ino, true)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("gen1")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	var h2 uint64
	select {
	case h2 = <-committed:
	case <-time.After(2 * time.Second):
		t.Fatal("generation 1 did not commit")
	}
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		spool, ok := snapshotSpool(f, ino)
		busy := ok && spool.busy
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	f.mu.Lock()
	gotETag := f.recs[ino].etag
	f.mu.Unlock()
	if gotETag != `"v4"` {
		t.Fatalf("stale completion ETag %q; want own answer %q", gotETag, `"v4"`)
	}
	if errno = f.Release(h2); errno != 0 {
		t.Fatal(errno)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) < 2 || api.createTargets[1].IfMatch != `"v4"` {
		t.Fatalf("reopened generation did not use the own commit answer ETag: %#v", api.createTargets)
	}
}

func TestFinalPatchETagIsSavedAndUsedByNextReplace(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.shared = []Node{}
	nodeID := id.New("nod")
	api.children[folder.ID] = []Node{{ID: nodeID, ParentID: folder.ID, Name: "etag.txt", Kind: "file", ETag: `"v1"`, Size: 3}}
	f := testFS(t, api, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var parent uint64
	for _, entry := range entries {
		if entry.Name == personalFolderName {
			parent = entry.Attr.Ino
		}
	}
	attr, errno := f.Lookup(context.Background(), parent, "etag.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	for _, content := range []string{"first", "second"} {
		h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
		if errno != 0 {
			t.Fatalf("OpenWrite: %v", errno)
		}
		if _, errno = f.Write(h, 0, []byte(content)); errno != 0 {
			t.Fatal(errno)
		}
		if errno = f.Release(h); errno != 0 {
			t.Fatal(errno)
		}
		waitNoPending(t, f)
		f.mu.Lock()
		etag := f.recs[attr.Ino].etag
		f.mu.Unlock()
		if etag != `"v2"` {
			t.Fatalf("saved ETag %q; want completion ETag %q", etag, `"v2"`)
		}
		_, errno = f.Open(context.Background(), attr.Ino)
		if errno != 0 {
			t.Fatalf("Open after completion: %v", errno)
		}
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) < 2 || api.createTargets[len(api.createTargets)-1].IfMatch != `"v2"` {
		t.Fatalf("next replace did not send completion ETag: %#v", api.createTargets)
	}
}

func TestCompletionWithoutValidETagClearsIfMatch(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.shared = []Node{}
	nodeID := id.New("nod")
	api.children[folder.ID] = []Node{{ID: nodeID, ParentID: folder.ID, Name: "no-etag.txt", Kind: "file", ETag: `"old-version"`, Size: 3}}
	f := testFS(t, api, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var parent uint64
	for _, entry := range entries {
		if entry.Name == personalFolderName {
			parent = entry.Attr.Ino
		}
	}
	attr, errno := f.Lookup(context.Background(), parent, "no-etag.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
	if errno != 0 {
		t.Fatalf("OpenWrite: %v", errno)
	}
	if _, errno = f.Write(h, 0, []byte("new")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[attr.Ino]
	generation := s.generation
	f.mu.Unlock()
	f.finishSpoolWithETag(s, 0, id.New("nod"), "", generation)
	f.mu.Lock()
	got := f.recs[attr.Ino].etag
	f.mu.Unlock()
	if got != "" {
		t.Fatalf("completion without ETag retained old If-Match %q", got)
	}
}

func TestZeroLengthCreateCompletionETagSaved(t *testing.T) {
	nodeID := id.New("nod")
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	api.createZeroNode = nodeID
	api.createZeroETag = `"empty-version"`
	attr, h, errno := f.Create(context.Background(), parent, "empty.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	waitNoPending(t, f)
	f.mu.Lock()
	gotNode, gotETag := f.recs[attr.Ino].node, f.recs[attr.Ino].etag
	f.mu.Unlock()
	if gotNode != nodeID || gotETag != `"empty-version"` {
		t.Fatalf("zero-length completion node/ETag = %q %q", gotNode, gotETag)
	}
	if _, errno = f.Open(context.Background(), attr.Ino); errno != 0 {
		t.Fatalf("Open after zero-length create completion: %v", errno)
	}
}

func TestSpoolReadFailureIsRecorded(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	a, h, errno := f.Create(context.Background(), parent, "unreadable-spool.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("spool")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[a.Ino]
	f.mu.Unlock()
	if err := os.Remove(s.dataPath); err != nil {
		t.Fatal(err)
	}
	f.upload(s)
	if !s.mu.TryLock() {
		t.Fatal("spool mutex remained locked after a read failure")
	}
	s.mu.Unlock()
	pending := f.Pending()
	if len(pending) != 1 || pending[0].State != "pending" || !strings.Contains(pending[0].Reason, "could not read the local spool") {
		t.Fatalf("spool read failure state/reason: %#v", pending)
	}
}

func TestSpoolMutexIsUnlockedWhilePieceUploads(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	attr, h, errno := f.Create(context.Background(), parent, "piece-lock.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("piece")); errno != 0 {
		t.Fatal(errno)
	}
	entered := make(chan struct{})
	continueUpload := make(chan struct{})
	api.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, n int64) (int64, string, error) {
		_, _ = io.Copy(io.Discard, r)
		close(entered)
		<-continueUpload
		return off + n, "", nil
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[attr.Ino]
	f.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("upload did not reach UploadPiece")
	}
	if !s.mu.TryLock() {
		close(continueUpload)
		waitNoPending(t, f)
		t.Fatal("spool mutex remained held while the piece was uploaded")
	}
	s.mu.Unlock()
	close(continueUpload)
	waitNoPending(t, f)
}

func TestRecoveryChildrenFailureKeepsUpload(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	attr, h, errno := f.Create(context.Background(), parent, "recover.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("recover")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[attr.Ino]
	s.UploadID = "upl_recovery"
	f.mu.Unlock()
	api.mu.Lock()
	api.childrenErr[s.ParentRoute] = ErrTransient
	api.uploadOffsetFn = func(context.Context, string) (int64, error) { return 0, ErrGone }
	api.mu.Unlock()
	if err := f.saveSpool(s); err != nil {
		t.Fatal(err)
	}
	f.upload(s)
	f.mu.Lock()
	got := s.UploadID
	f.mu.Unlock()
	if got != "upl_recovery" {
		t.Fatalf("recovery cleared upload ID after Children error: %q", got)
	}
}

func TestRecoveryHashOutlivesMetaTimeout(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: -1, MetaTimeout: time.Nanosecond, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	attr, h, errno := f.Create(context.Background(), parent, "large.bin")
	if errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[attr.Ino]
	s.UploadID = "upl_lost_reply"
	s.Size = 256 << 20
	f.mu.Unlock()
	if err := os.Truncate(s.dataPath, s.Size); err != nil {
		t.Fatal(err)
	}
	api.uploadOffsetFn = func(context.Context, string) (int64, error) { return 0, ErrGone }
	hash := sha256.New()
	zeroes := make([]byte, 256<<10)
	for i := int64(0); i < s.Size; i += int64(len(zeroes)) {
		_, _ = hash.Write(zeroes)
	}
	api.mu.Lock()
	api.children[s.ParentRoute] = []Node{{ID: id.New("nod"), ParentID: s.ParentRoute, Name: "large.bin", Kind: "file", ETag: `"own"`, Size: s.Size, SHA256: hex.EncodeToString(hash.Sum(nil))}}
	api.mu.Unlock()
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	started := time.Now()
	waitNoPendingWithin(t, f, pollLimit)
	if time.Since(started) <= f.o.MetaTimeout {
		t.Fatalf("hash did not outlive MetaTimeout: %v", time.Since(started))
	}
	f.mu.Lock()
	_, stillPending := f.spools[attr.Ino]
	f.mu.Unlock()
	if stillPending {
		t.Fatal("matching completed upload was not recovered")
	}
	api.mu.Lock()
	creates, commits := len(api.createTargets), len(api.commitCalls)
	api.mu.Unlock()
	if creates != 0 || commits != 0 {
		t.Fatalf("recovery retried upload: creates=%d commits=%d", creates, commits)
	}
}

func TestCloseCancelsSpoolHash(t *testing.T) {
	opts := Options{CacheDir: t.TempDir(), Identity: "close-hash", SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	f, api, parent := writeTree(t, opts)
	a, h, errno := f.Create(context.Background(), parent, "large.bin")
	if errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	s := f.spools[a.Ino]
	s.Size = 1 << 40
	s.UploadID = "upl_missing"
	f.mu.Unlock()
	if err := os.Truncate(s.dataPath, s.Size); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.children[api.folders[0].ID] = []Node{{ID: id.New("nod"), ParentID: api.folders[0].ID, Name: "large.bin", Kind: "file", ETag: `"v1"`, Size: s.Size, SHA256: strings.Repeat("a", 64)}}
	api.mu.Unlock()
	called := make(chan struct{}, 1)
	f.api = &signalChildrenAPI{fakeAPI: api, called: called}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("upload did not begin server match")
	}
	time.Sleep(5 * time.Millisecond)
	closed := make(chan struct{})
	go func() { f.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close waited for the spool hash")
	}
	b, err := os.ReadFile(s.recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved spoolRecord
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.UploadID != "upl_missing" {
		t.Fatalf("Close lost persisted upload ID: %q", saved.UploadID)
	}
	remountOpts := opts
	remountOpts.SpoolQuiet = time.Hour
	remountOpts.Sleep = blockSpoolUploadUntilClose
	remount := testFS(t, newFake(), remountOpts)
	defer remount.Close()
	remount.mu.Lock()
	var remountedUploadID string
	for _, restored := range remount.spools {
		if restored.Name == "large.bin" {
			remountedUploadID = restored.UploadID
		}
	}
	remount.mu.Unlock()
	if remountedUploadID != "upl_missing" {
		t.Fatalf("remount lost saved upload ID: %q", remountedUploadID)
	}
}

func TestFailedUploadDeleteIsRetriedAfterRemount(t *testing.T) {
	cache := t.TempDir()
	opts := Options{CacheDir: cache, Identity: "delete-retry", SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	f, api, parent := writeTree(t, opts)
	api.createUploadFn = func(_ context.Context, _ UploadTarget, _ int64) (string, error) {
		api.uploads["upl_keep"] = nil
		return "upl_keep", nil
	}
	api.uploadPieceFn = func(context.Context, string, int64, io.Reader, int64) (int64, string, error) {
		return 0, "", ErrTransient
	}
	a, h, errno := f.Create(context.Background(), parent, "delete.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("abc")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		p := f.Pending()
		if len(p) == 1 && p[0].State == "transient" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	api.mu.Lock()
	api.deleteUploadFn = func(context.Context, string) error { return ErrTransient }
	api.mu.Unlock()
	h2, errno := f.OpenWrite(context.Background(), a.Ino, false)
	if errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h2); errno != 0 {
		t.Fatal(errno)
	}
	deadline = time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		p := f.Pending()
		if len(p) == 1 && strings.Contains(p[0].Reason, "previous server upload") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.Close()
	files, err := filepath.Glob(filepath.Join(cache, "spool", "*", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("spool records %v, err=%v", files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "upl_keep") {
		t.Fatalf("failed delete was not persisted: %s", b)
	}
	f2, api2, _ := writeTree(t, opts)
	defer f2.Close()
	deadline = time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		api2.mu.Lock()
		found := false
		for _, got := range api2.deleteCalls {
			if got == "upl_keep" {
				found = true
			}
		}
		api2.mu.Unlock()
		if found {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("remounted writer did not retry the persisted upload deletion")
}

func TestReopenWhileWaitingForUploadSlotInvalidatesGeneration(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	f.uploadSem <- struct{}{}
	a, h, e := f.Create(context.Background(), parent, "queued.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("before")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		spool, ok := snapshotSpool(f, a.Ino)
		scheduled := ok && spool.scheduled
		if scheduled {
			break
		}
		time.Sleep(time.Millisecond)
	}
	h2, e := f.OpenWrite(context.Background(), a.Ino, false)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h2, 0, []byte("after!")); e != 0 {
		t.Fatal(e)
	}
	<-f.uploadSem
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) != 1 {
		t.Fatalf("stale generation created uploads: %d", len(api.createTargets))
	}
}

func TestWriteDuringUploadUsesStableSnapshot(t *testing.T) {
	entered := make(chan struct{}, 1)
	continueUpload := make(chan struct{})
	var receivedMu sync.Mutex
	var received [][]byte
	var accepted [][]byte
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	// The first piece parks while its body is still being written (before the fake's WroteRequest): a reopen cancels it
	// at once, with the original timing.
	api.uploadPieceBeforeFn = func(ctx context.Context, _ string, _ int64, _ int64) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-continueUpload:
		case <-ctx.Done():
		}
	}
	api.uploadPieceFn = func(ctx context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return off, "", err
		}
		receivedMu.Lock()
		received = append(received, append([]byte(nil), b...))
		receivedMu.Unlock()
		api.uploads[key] = append(api.uploads[key], b...)
		receivedMu.Lock()
		accepted = append(accepted, append([]byte(nil), b...))
		receivedMu.Unlock()
		return off + int64(len(b)), "", nil
	}
	a, h, e := f.Create(context.Background(), parent, "race.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("initial")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("upload did not start")
	}
	h2, e := f.OpenWrite(context.Background(), a.Ino, false)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h2, 0, []byte("updated")); e != 0 {
		t.Fatal(e)
	}
	close(continueUpload)
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.children[api.folders[0].ID]) != 1 || api.children[api.folders[0].ID][0].Size != 7 {
		t.Fatalf("committed snapshot state: %#v", api.children[api.folders[0].ID])
	}
	gotUpdated := false
	receivedMu.Lock()
	defer receivedMu.Unlock()
	for _, body := range received {
		if string(body) == "updated" {
			gotUpdated = true
		}
		if string(body) != "updated" && string(body) != "initial" {
			t.Fatalf("upload got mixed bytes %q", body)
		}
	}
	if !gotUpdated {
		t.Fatalf("server did not receive the reopened content: %#v", api.uploads)
	}
	if len(accepted) == 0 || string(accepted[len(accepted)-1]) != "updated" {
		t.Fatalf("server accepted unexpected upload bytes: %q", accepted)
	}
}

func TestOpenWriteCopiesOrTruncates(t *testing.T) {
	for _, trunc := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "truncate"}[trunc], func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			api.folders = []Folder{folder}
			api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "old.txt", Kind: "file", ETag: `"v1"`, Size: 4}}
			api.readFn = func(_ context.Context, _, _ string, off, n int64) ([]byte, error) {
				return []byte("data")[off : off+n], nil
			}
			f := testFS(t, api, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil },
				ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
			root, e := f.Readdir(context.Background(), inoRoot)
			if e != 0 {
				t.Fatal(e)
			}
			var parent uint64
			for _, x := range root {
				if x.Name == personalFolderName {
					parent = x.Attr.Ino
				}
			}
			entries, e := f.Readdir(context.Background(), parent)
			if e != 0 {
				t.Fatal(e)
			}
			ino := entries[0].Attr.Ino
			h, e := f.OpenWrite(context.Background(), ino, trunc)
			if e != 0 {
				t.Fatal(e)
			}
			off := int64(1)
			if trunc {
				off = 0
			}
			if _, e = f.Write(h, off, []byte("X")); e != 0 {
				t.Fatal(e)
			}
			spool, ok := snapshotSpool(f, ino)
			if !ok {
				t.Fatal("spool disappeared after write")
			}
			got, readErr := os.ReadFile(spool.dataPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			want := "dXta"
			if trunc {
				want = "X"
			}
			if string(got) != want {
				t.Fatalf("spool %q want %q", got, want)
			}
		})
	}
}

func TestTruncateReopenClearsExistingSpool(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	attr, h, e := f.Create(context.Background(), parent, "truncate.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("old bytes")); e != 0 {
		t.Fatal(e)
	}
	if _, e = f.OpenWrite(context.Background(), attr.Ino, true); e != 0 {
		t.Fatal(e)
	}
	a, e := f.Getattr(context.Background(), attr.Ino)
	if e != 0 || a.Size != 0 {
		t.Fatalf("truncated attr=%+v errno=%v", a, e)
	}
	spool, ok := snapshotSpool(f, attr.Ino)
	if !ok {
		t.Fatal("spool disappeared after truncate")
	}
	got, err := os.ReadFile(spool.dataPath)
	if err != nil || len(got) != 0 {
		t.Fatalf("truncated spool %q, %v", got, err)
	}
}

func TestGuardedUploadFallsBackToConflictCopy(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "report.txt", Kind: "file", ETag: `"v1"`, Size: 0}}
	f := testFS(t, api, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Now: func() time.Time { return time.Date(2026, 12, 8, 9, 5, 0, 0, time.Local) }})
	root, e := f.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	var parent uint64
	for _, x := range root {
		if x.Name == personalFolderName {
			parent = x.Attr.Ino
		}
	}
	entries, e := f.Readdir(context.Background(), parent)
	if e != 0 {
		t.Fatal(e)
	}
	ino := entries[0].Attr.Ino
	h, e := f.OpenWrite(context.Background(), ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("ours")); e != 0 {
		t.Fatal(e)
	}
	api.createUploadFn = func(_ context.Context, target UploadTarget, _ int64) (string, error) {
		api.uploads["upl_conflict"] = nil
		if target.Parent != "" || target.IfMatch != `"v1"` || target.OnConflict != "replace" {
			t.Errorf("upload target %+v", target)
		}
		return "upl_conflict", nil
	}
	calls := 0
	api.uploadPieceFn = func(ctx context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		_, _ = io.Copy(io.Discard, r)
		return off, "", &client.APIError{Status: 412, Details: map[string]any{"state": "awaiting_commit"}}
	}
	api.commitUploadFn = func(_ context.Context, _, name, on string, match *string) (string, error) {
		calls++
		if calls == 1 {
			return "", ErrPrecondition
		}
		if on != "fail" || match == nil || *match != "" || name != "report (conflict 2026-12-08 0905).txt" {
			t.Errorf("conflict commit name=%q policy=%q match=%v", name, on, match)
		}
		return "nod_copy", nil
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if calls != 2 {
		t.Fatalf("commit calls %d", calls)
	}
}

func TestNewFileNameConflictKeepsCopy(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	var target UploadTarget
	api.createUploadFn = func(_ context.Context, t UploadTarget, _ int64) (string, error) {
		target = t
		if t.Name == "new.txt" {
			return "", ErrNameTaken
		}
		api.uploads["upl_newconflict"] = nil
		return "upl_newconflict", nil
	}
	_, h, e := f.Create(context.Background(), parent, "new.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("data")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if target.IfMatch != "" || target.OnConflict != "rename" || target.Name == "new.txt" {
		t.Fatalf("upload target %+v", target)
	}
}

func TestAwaitingNameTakenCreateDoesNotStartSecondUpload(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	orphan := id.New("upl")
	var creates int
	w := &reopenOnCreate{fakeAPI: api}
	w.hook = func() (string, error) {
		creates++
		api.mu.Lock()
		api.uploads[orphan] = nil
		api.mu.Unlock()
		return "", fmt.Errorf("%w: %w", ErrNameTaken, &client.APIError{Status: 409, Details: map[string]any{"state": "awaiting_commit", "upload_id": orphan}})
	}
	f.api = w
	api.commitUploadFn = func(_ context.Context, key, _ string, _ string, _ *string) (string, error) {
		delete(api.uploads, key)
		return id.New("nod"), nil
	}
	_, h, errno := f.Create(context.Background(), parent, "awaiting.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	waitNoPending(t, f)
	if creates != 1 {
		t.Fatalf("CreateUpload calls=%d, want 1", creates)
	}
	api.mu.Lock()
	targets := len(api.createTargets)
	api.mu.Unlock()
	if targets != 0 {
		t.Fatalf("awaiting response was retried as a second upload: targets=%d", targets)
	}
}

func TestSpoolWriteLimits(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolMax: 4, SpoolReserve: 0, SpoolQuiet: time.Hour, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "limited.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("12345")); e != syscall.ENOSPC {
		t.Fatalf("SpoolMax errno %v", e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}

	f2, _, parent2 := writeTree(t, Options{SpoolReserve: 10, FreeBytes: func(string) (uint64, error) { return 9, nil }})
	_, h2, e := f2.Create(context.Background(), parent2, "reserve.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f2.Write(h2, 0, []byte("x")); e != syscall.ENOSPC {
		t.Fatalf("reserve errno %v", e)
	}
}

func TestSpoolQuotaCheck(t *testing.T) {
	f, a, parent := writeTree(t, Options{SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a.usageFn = func(context.Context) (Usage, error) { return Usage{Limited: true, Free: 3}, nil }
	_, h, e := f.Create(context.Background(), parent, "quota.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("four")); e != syscall.EDQUOT {
		t.Fatalf("quota errno %v", e)
	}
}

func TestFsyncOnlyPersistsLocally(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "sync.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("saved")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Fsync(h); e != 0 {
		t.Fatalf("Fsync errno %v", e)
	}
	if len(f.Pending()) != 1 {
		t.Fatalf("Fsync should retain spool until final close: %#v", f.Pending())
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
}

func TestTruncateHandleAndInodeDoNotAlias(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	a, ha, e := f.Create(context.Background(), parent, "a.txt")
	if e != 0 {
		t.Fatal(e)
	}
	b, hb, e := f.Create(context.Background(), parent, "b.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(ha, 0, []byte("first")); e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(hb, 0, []byte("second")); e != 0 {
		t.Fatal(e)
	}
	f.mu.Lock()
	f.writeHandles[a.Ino] = b.Ino
	f.mu.Unlock()
	if e := f.TruncateHandle(a.Ino, 2); e != 0 {
		t.Fatal(e)
	}
	bSpool, bOK := snapshotSpool(f, b.Ino)
	aSpool, aOK := snapshotSpool(f, a.Ino)
	if !aOK || !bOK || bSpool.size != 2 || aSpool.size != 5 {
		t.Fatalf("wrong spool sizes: a=%d b=%d", aSpool.size, bSpool.size)
	}
	if e := f.TruncateIno(context.Background(), a.Ino, 3); e != 0 {
		t.Fatal(e)
	}
	aSpool, aOK = snapshotSpool(f, a.Ino)
	if !aOK || aSpool.size != 3 {
		t.Fatalf("inode truncate size=%d", aSpool.size)
	}
}

func TestCreateFlagsRespectExclusiveAndTruncate(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil },
		ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second, Sleep: blockSpoolUploadUntilClose})
	a, h, e := f.Create(context.Background(), parent, "flags.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("keep")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	if _, _, e = f.CreateFlags(context.Background(), parent, "flags.txt", uint32(syscall.O_EXCL)); e != syscall.EEXIST {
		t.Fatalf("O_EXCL errno=%v", e)
	}
	attr, h, e := f.CreateFlags(context.Background(), parent, "flags.txt", 0)
	if e != 0 {
		t.Fatal(e)
	}
	if attr.Size != 4 {
		t.Fatalf("non-truncating create size=%d", attr.Size)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	_, h, e = f.CreateFlags(context.Background(), parent, "flags.txt", uint32(syscall.O_TRUNC))
	if e != 0 {
		t.Fatal(e)
	}
	spool, ok := snapshotSpool(f, a.Ino)
	if !ok || spool.size != 0 {
		t.Fatalf("O_TRUNC kept %d bytes", spool.size)
	}
}

func TestReplaceUsesServerNameWhenShownNameIsShortened(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	folders := api.folders
	serverName := "a-name-that-is-shown-with-an-id-suffix.txt"
	first := Node{ID: id.New("nod"), ParentID: folders[0].ID, Name: serverName, Kind: "file", ETag: `"v1"`, Size: 1}
	second := Node{ID: id.New("nod"), ParentID: folders[0].ID, Name: serverName, Kind: "file", ETag: `"v2"`, Size: 1}
	api.mu.Lock()
	api.children[folders[0].ID] = []Node{first, second}
	api.mu.Unlock()
	entries, e := f.Readdir(context.Background(), parent)
	if e != 0 {
		t.Fatal(e)
	}
	var attr Attr
	for _, entry := range entries {
		if entry.Name != serverName {
			attr = entry.Attr
			break
		}
	}
	if attr.Ino == 0 {
		t.Fatalf("no shortened duplicate entry: %#v", entries)
	}
	h, e := f.OpenWrite(context.Background(), attr.Ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("new")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) != 1 || api.createTargets[0].Name != serverName {
		t.Fatalf("replace target=%#v", api.createTargets)
	}
}

func TestFsyncWithTwoWritersKeepsLiveBytes(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a, h1, e := f.Create(context.Background(), parent, "two.txt")
	if e != 0 {
		t.Fatal(e)
	}
	h2, e := f.OpenWrite(context.Background(), a.Ino, false)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h1, 0, []byte("left")); e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h2, 4, []byte("right")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Fsync(h1); e != 0 {
		t.Fatal(e)
	}
	api.mu.Lock()
	uploads := len(api.createTargets)
	api.mu.Unlock()
	if uploads != 0 {
		t.Fatalf("Fsync uploaded with live writers: %d", uploads)
	}
	if e = f.Release(h1); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.children[api.folders[0].ID]) != 1 || api.children[api.folders[0].ID][0].Size != 9 {
		t.Fatalf("server file after close: %#v", api.children[api.folders[0].ID])
	}
}

func TestSecondMountCannotOwnSameSpool(t *testing.T) {
	cache := t.TempDir()
	opts := Options{CacheDir: cache, Identity: "same-account", SpoolQuiet: time.Hour, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	first, err := New(newFake(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := New(newFake(), opts); err == nil || !strings.Contains(err.Error(), "another selfcloud mount") {
		t.Fatalf("second mount error=%v", err)
	}
}

func TestSpoolDefaultsQuietAndSchedulesOneUploader(t *testing.T) {
	waits := make(chan time.Duration, 3)
	sleep := func(ctx context.Context, d time.Duration) error {
		waits <- d
		<-ctx.Done()
		return ctx.Err()
	}
	f, err := New(newFake(), Options{CacheDir: t.TempDir(), Identity: "quiet-default", SpoolReserve: 0, Sleep: sleep})
	if err != nil {
		t.Fatal(err)
	}
	if f.o.SpoolQuiet != 2*time.Second {
		t.Fatalf("SpoolQuiet=%s", f.o.SpoolQuiet)
	}
	s := &spoolEntry{spoolRecord: spoolRecord{Ino: 77, Closed: true, State: "queued"}}
	f.mu.Lock()
	f.spools[s.Ino] = s
	f.mu.Unlock()
	f.scheduleUpload(s)
	f.scheduleUpload(s)
	select {
	case d := <-waits:
		if d != 2*time.Second {
			t.Fatalf("quiet wait=%s", d)
		}
	case <-time.After(time.Second):
		t.Fatal("uploader did not start")
	}
	select {
	case d := <-waits:
		t.Fatalf("duplicate uploader started with delay %s", d)
	case <-time.After(30 * time.Millisecond):
	}
	f.Close()
}

func TestQuietWindowRestartsAfterLastClose(t *testing.T) {
	started := make(chan time.Duration, 4)
	wake := make(chan struct{}, 4)
	sleep := func(ctx context.Context, d time.Duration) error {
		started <- d
		select {
		case <-wake:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f, api, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: sleep})
	a, h, errno := f.Create(context.Background(), parent, "quiet.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("one")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first quiet timer did not start")
	}
	h2, errno := f.OpenWrite(context.Background(), a.Ino, false)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h2, 3, []byte("two")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h2); errno != 0 {
		t.Fatal(errno)
	}
	wake <- struct{}{}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("quiet timer did not restart after close")
	}
	api.mu.Lock()
	created := len(api.createTargets)
	api.mu.Unlock()
	if created != 0 {
		t.Fatalf("upload started before the restarted quiet window: %d", created)
	}
	wake <- struct{}{}
	waitNoPending(t, f)
}

func TestSpoolSizeRecordIsThrottled(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "throttle.txt")
	if e != 0 {
		t.Fatal(e)
	}
	f.mu.Lock()
	ino := f.writeHandles[h]
	spool := f.spools[ino]
	rp := spool.recordPath
	f.mu.Unlock()
	before, err := os.Stat(rp)
	if err != nil {
		t.Fatal(err)
	}
	if _, e = f.Write(h, 0, []byte("a")); e != 0 {
		t.Fatal(e)
	}
	after, err := os.Stat(rp)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("record was rewritten for the first size-only change")
	}
	time.Sleep(1100 * time.Millisecond)
	if _, e = f.Write(h, 1, []byte("b")); e != 0 {
		t.Fatal(e)
	}
	after, err = os.Stat(rp)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().After(before.ModTime()) {
		t.Fatal("size record did not save after the one-second interval")
	}
	var rec spoolRecord
	b, err := os.ReadFile(rp)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &rec); err != nil || rec.Size != 2 {
		t.Fatalf("saved spool size=%d err=%v", rec.Size, err)
	}
}

func TestRetryBlockedSpoolIsReportedButDoesNotDrain(t *testing.T) {
	cache := t.TempDir()
	notes := &bytes.Buffer{}
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "blocked.txt", Kind: "file", ETag: `"v1"`, Size: 1}}
	api.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, _ int64) (int64, string, error) {
		_, _ = io.Copy(io.Discard, r)
		return off, "", &client.APIError{Status: 412, Details: map[string]any{"state": "awaiting_commit"}}
	}
	commitCalls := 0
	api.commitUploadFn = func(_ context.Context, _ string, _ string, _ string, _ *string) (string, error) {
		commitCalls++
		if commitCalls == 1 {
			return "", ErrPrecondition
		}
		return "", ErrGone
	}
	opts := Options{CacheDir: cache, Identity: "blocked-account", SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Notes: notes}
	f := testFS(t, api, opts)
	root, e := f.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	entries, e := f.Readdir(context.Background(), root[0].Attr.Ino)
	if e != 0 {
		t.Fatal(e)
	}
	var ino uint64
	for _, entry := range entries {
		if entry.Name == "blocked.txt" {
			ino = entry.Attr.Ino
		}
	}
	h, e := f.OpenWrite(context.Background(), ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("x")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	deadline := time.Now().Add(pollLimit)
	for time.Now().Before(deadline) {
		p := f.Pending()
		if len(p) == 1 && p[0].RetryBlocked {
			break
		}
		time.Sleep(time.Millisecond * 5)
	}
	if p := f.Pending(); len(p) != 1 || !p[0].RetryBlocked {
		t.Fatalf("blocked pending=%#v", p)
	}
	f.Close()
	remountOpts := opts
	remountOpts.Sleep = blockSpoolUploadUntilClose
	remount := testFS(t, newFake(), remountOpts)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	remount.WaitPending(ctx)
	if p := remount.Pending(); len(p) != 1 || !p[0].RetryBlocked {
		t.Fatalf("remounted pending=%#v", p)
	}
	if !strings.Contains(notes.String(), "needs attention") {
		t.Fatalf("missing remount attention note %q", notes.String())
	}
}

func TestReaddirIgnoresRemovedSpoolNodeRecord(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a, h, e := f.Create(context.Background(), parent, "removed-record.txt")
	if e != 0 {
		t.Fatal(e)
	}
	f.mu.Lock()
	delete(f.recs, a.Ino)
	f.mu.Unlock()
	if _, e = f.Readdir(context.Background(), parent); e != 0 {
		t.Fatalf("Readdir errno=%v", e)
	}
	_ = f.Release(h)
}

func TestRestartOpenSpoolBecomesConflictCopy(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.shared = []Node{}
	api.children[folder.ID] = nil
	cache := t.TempDir()
	opts := Options{CacheDir: cache, Identity: "https://example.invalid\x00account-1", SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	first := testFS(t, api, opts)
	root, e := first.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	var parent uint64
	for _, x := range root {
		if x.Name == personalFolderName {
			parent = x.Attr.Ino
		}
	}
	_, h, e := first.Create(context.Background(), parent, "unfinished.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = first.Write(h, 0, []byte("keep me")); e != 0 {
		t.Fatal(e)
	}
	spool := first.spools[first.writeHandles[h]]
	first.mu.Lock()
	spool.TargetName = "server-name.txt"
	first.mu.Unlock()
	if err := first.saveSpool(spool); err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(spool.recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), "secret-token") || strings.Contains(string(record), "Authorization") {
		t.Fatal("spool record contains credential material")
	}
	first.Close()
	var target UploadTarget
	api.createUploadFn = func(_ context.Context, tgt UploadTarget, _ int64) (string, error) {
		target = tgt
		api.uploads["upl_restart"] = nil
		return "upl_restart", nil
	}
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) { return "nod_conflict", nil }
	second := testFS(t, api, opts)
	waitNoPending(t, second)
	if target.OnConflict != "rename" || target.IfMatch != "" || !strings.Contains(target.Name, "(conflict ") || target.Name == "server-name.txt" {
		t.Fatalf("recovery upload was not a guarded conflict copy: %+v", target)
	}
	waitGone(t, spool.dataPath)
}

func TestLostConflictCopyReplyIsMatchedByHash(t *testing.T) {
	const conflictCopyName = "shown (conflict 2026-12-08 0000).txt"
	run := func(t *testing.T, holdRetry bool) {
		var retryWaiting chan struct{}
		var retryWaitOnce sync.Once
		options := Options{SpoolQuiet: -1, SpoolReserve: 0, Now: func() time.Time { return time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local) }, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
		if holdRetry {
			retryWaiting = make(chan struct{})
			options.Sleep = func(ctx context.Context, delay time.Duration) error {
				if delay == 5*time.Minute {
					retryWaitOnce.Do(func() { close(retryWaiting) })
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}
		} else {
			options.Sleep = func(context.Context, time.Duration) error { return nil }
		}
		f, api, parent := writeTree(t, options)
		folderID := api.folders[0].ID
		originalID := id.New("nod")
		api.children[folderID] = []Node{{ID: originalID, ParentID: folderID, Name: "shown.txt", Kind: "file", ETag: `"original"`, Size: 4}}
		attr, errno := f.Lookup(context.Background(), parent, "shown.txt")
		if errno != 0 {
			t.Fatal(errno)
		}
		h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
		if errno != 0 {
			t.Fatal(errno)
		}
		content := []byte("conflict payload")
		if _, errno = f.Write(h, 0, content); errno != 0 {
			t.Fatal(errno)
		}
		copyCommitted := make(chan struct{})
		var commitCalls atomic.Int64
		copyCommitOnce := sync.Once{}
		api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, _ int64) (int64, string, error) {
			piece, err := io.ReadAll(r)
			if err != nil {
				return off, "", err
			}
			api.uploads[key] = append(api.uploads[key], piece...)
			return off + int64(len(piece)), "", nil
		}
		api.commitUploadFn = func(_ context.Context, key, name, onConflict string, ifMatch *string) (string, error) {
			commitCalls.Add(1)
			if name == "shown.txt" && onConflict == "" {
				if ifMatch != nil {
					t.Errorf("guarded replace commit = name %q, conflict %q, If-Match %v", name, onConflict, ifMatch)
				}
				return "", ErrPrecondition
			}
			if name != conflictCopyName || onConflict != "fail" {
				return "", ErrTransient
			}
			copyCommitOnce.Do(func() {
				api.children[folderID] = append(api.children[folderID], Node{
					ID: id.New("nod"), ParentID: folderID, Name: name, Kind: "file", ETag: `"copy-etag"`,
					Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
				})
				delete(api.uploads, key)
				delete(api.uploadSizes, key)
				close(copyCommitted)
			})
			return "", ErrTransient // server committed the copy but the response was lost
		}
		if errno = f.Release(h); errno != 0 {
			t.Fatal(errno)
		}
		select {
		case <-copyCommitted:
		case <-time.After(3 * time.Second):
			t.Fatal("guarded replace and conflict-copy commit did not run")
		}
		spool, pending := snapshotSpool(f, attr.Ino)
		if pending && (spool.nodeID != originalID || spool.conflictName != conflictCopyName) {
			t.Fatalf("replace spool did not retain original node and conflict name: %+v, pending=%v", spool, pending)
		}
		if holdRetry && !pending {
			t.Fatal("held retry removed spool before manual recovery")
		}
		if holdRetry {
			select {
			case <-retryWaiting:
			case <-time.After(3 * time.Second):
				t.Fatal("automatic retry did not enter its held backoff")
			}
			spool, pending = snapshotSpool(f, attr.Ino)
			if !pending || spool.state != "pending" {
				t.Fatalf("lost conflict-copy reply left spool in state %q, pending=%v", spool.state, pending)
			}
			api.mu.Lock()
			api.uploadOffsetFn = func(context.Context, string) (int64, error) { return 0, ErrGone }
			api.mu.Unlock()
			f.upload(spool.entry)
		}
		deadline := time.Now().Add(pollLimit)
		for time.Now().Before(deadline) {
			if _, pending = snapshotSpool(f, attr.Ino); !pending {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, pending = snapshotSpool(f, attr.Ino); pending {
			t.Fatal("lost conflict-copy completion was not matched")
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if len(api.createTargets) != 1 || api.createTargets[0].Name != "shown.txt" || api.createTargets[0].OnConflict != "replace" || api.createTargets[0].IfMatch != `"original"` {
			t.Fatalf("recovery started another upload or omitted the guarded replace target: %#v", api.createTargets)
		}
		copies := 0
		originalUnchanged := false
		for _, node := range api.children[folderID] {
			if node.Name == conflictCopyName {
				copies++
				if node.Size != int64(len(content)) || node.SHA256 != fmt.Sprintf("%x", sha256.Sum256(content)) {
					t.Errorf("conflict copy content metadata = size %d SHA256 %q", node.Size, node.SHA256)
				}
			}
			if node.ID == originalID {
				originalUnchanged = node.Name == "shown.txt" && node.ETag == `"original"` && node.Size == 4
			}
		}
		if copies != 1 {
			t.Errorf("server has %d conflict copies, want exactly one", copies)
		}
		if !originalUnchanged {
			t.Errorf("original node %q changed or disappeared", originalID)
		}
		if commitCalls.Load() < 2 {
			t.Errorf("commit calls = %d, want guarded replace and conflict copy", commitCalls.Load())
		}
	}
	t.Run("manual retry", func(t *testing.T) { run(t, true) })
	t.Run("automatic retry", func(t *testing.T) { run(t, false) })
}

func TestUploadQuotaKeepsSpoolAndRetries(t *testing.T) {
	sleeping := make(chan time.Duration, 4)
	resume := make(chan struct{})
	sleep := func(ctx context.Context, d time.Duration) error {
		sleeping <- d
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: sleep})
	attempts := 0
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		if attempts == 0 {
			attempts++
			return 0, "", ErrQuota
		}
		b, e := io.ReadAll(r)
		if e != nil {
			return 0, "", e
		}
		api.uploads[key] = append(api.uploads[key], b...)
		return int64(len(api.uploads[key])), "", nil
	}
	_, h, e := f.Create(context.Background(), parent, "quota-retry.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("keep")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case d := <-sleeping:
		if d != 5*time.Minute {
			t.Fatalf("quota retry delay %s", d)
		}
	case <-time.After(time.Second):
		t.Fatal("quota retry timer did not start")
	}
	p := f.Pending()
	if len(p) != 1 || p[0].State != "quota" || p[0].Size != 4 {
		t.Fatalf("quota spool %#v", p)
	}
	spoolPath := f.spools[func() uint64 {
		for ino := range f.spools {
			return ino
		}
		return 0
	}()].dataPath
	if _, err := os.Stat(spoolPath); err != nil {
		t.Fatalf("quota spool removed: %v", err)
	}
	close(resume)
	waitNoPending(t, f)
}

func TestConflictCopyRefusalKeepsSpoolAndNotes(t *testing.T) {
	sleeping := make(chan time.Duration, 2)
	wait := make(chan struct{})
	sleep := func(ctx context.Context, d time.Duration) error {
		sleeping <- d
		select {
		case <-wait:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var notes bytes.Buffer
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: sleep, Notes: &notes})
	calls := 0
	api.uploadPieceFn = func(ctx context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		_, _ = io.Copy(io.Discard, r)
		return off, "", &client.APIError{Status: 412, Details: map[string]any{"state": "awaiting_commit"}}
	}
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
		calls++
		if calls == 1 {
			return "", ErrConflict
		}
		return "", ErrForbidden
	}
	_, h, e := f.Create(context.Background(), parent, "source.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("retained")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case d := <-sleeping:
		if d != 5*time.Minute {
			t.Fatalf("retry delay %s", d)
		}
	case <-time.After(time.Second):
		t.Fatal("conflict refusal did not remain pending")
	}
	p := f.Pending()
	if len(p) != 1 || p[0].State != "pending" || p[0].Size != 8 {
		t.Fatalf("pending copy %#v", p)
	}
	if !strings.Contains(notes.String(), "source.txt") || !strings.Contains(notes.String(), "write spool") {
		t.Fatalf("missing pending note: %s", notes.String())
	}
}

func TestConflictCopyNamesRetryOnlyNameTakenAndAreBounded(t *testing.T) {
	for _, tc := range []struct {
		name      string
		collision error
		wantCalls int
	}{
		{name: "other conflict stops", collision: ErrConflict, wantCalls: 2},
		{name: "name taken stops at limit", collision: ErrNameTaken, wantCalls: 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			api.folders = []Folder{folder}
			api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "bounded.txt", Kind: "file", ETag: `"v1"`}}
			f := testFS(t, api, Options{SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
			root, e := f.Readdir(context.Background(), inoRoot)
			if e != 0 {
				t.Fatal(e)
			}
			entries, e := f.Readdir(context.Background(), root[0].Attr.Ino)
			if e != 0 {
				t.Fatal(e)
			}
			var ino uint64
			for _, x := range entries {
				if x.Name == "bounded.txt" {
					ino = x.Attr.Ino
				}
			}
			h, e := f.OpenWrite(context.Background(), ino, true)
			if e != 0 {
				t.Fatal(e)
			}
			if _, e = f.Write(h, 0, []byte("local")); e != 0 {
				t.Fatal(e)
			}
			api.uploadPieceFn = func(_ context.Context, _ string, off int64, r io.Reader, _ int64) (int64, string, error) {
				_, _ = io.Copy(io.Discard, r)
				return off, "", &client.APIError{Status: 412, Details: map[string]any{"state": "awaiting_commit"}}
			}
			calls := 0
			api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
				calls++
				if calls == 1 {
					return "", ErrPrecondition
				}
				return "", tc.collision
			}
			if e = f.Release(h); e != 0 {
				t.Fatal(e)
			}
			deadline := time.Now().Add(pollLimit)
			for time.Now().Before(deadline) {
				p := f.Pending()
				if len(p) == 1 && p[0].State == "pending" {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if calls != tc.wantCalls {
				t.Fatalf("commit calls=%d want %d", calls, tc.wantCalls)
			}
			if p := f.Pending(); len(p) != 1 || p[0].State != "pending" {
				t.Fatalf("pending=%#v", p)
			}
		})
	}
}

func TestReadOnlyDoesNotCreateSpool(t *testing.T) {
	dir := t.TempDir()
	f, _, parent := writeTree(t, Options{CacheDir: dir, ReadOnly: true})
	if _, _, e := f.Create(context.Background(), parent, "blocked"); e != syscall.EROFS {
		t.Fatalf("Create errno %v", e)
	}
	if _, err := os.Stat(filepath.Join(dir, "spool")); !os.IsNotExist(err) {
		t.Fatalf("read-only mount created spool path: %v", err)
	}
}
