// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

// etagServer models a server that completes an upload on its last piece, gives every stored version a new ETag and
// refuses a replace whose If-Match is not the stored one. Its hooks run under the fake API's lock.
type etagServer struct {
	api  *fakeAPI
	dir  string
	seq  int
	last string
	data map[string]string
	ups  map[string]*pendingUpload
	// done maps a finished upload to the node it made and that node's ETag at that moment.
	done map[string][2]string
	// updir is the folder each live upload was created for; an upload without one lands in dir.
	updir map[string]string
	// viaCommit makes every upload wait for its commit instead of completing on the last piece.
	viaCommit bool
}

func newEtagServer(api *fakeAPI, dir string, existing ...Node) *etagServer {
	s := &etagServer{api: api, dir: dir, data: map[string]string{}, ups: map[string]*pendingUpload{}, done: map[string][2]string{}, updir: map[string]string{}}
	for _, n := range existing {
		n.ParentID = dir
		api.children[dir] = append(api.children[dir], n)
		s.data[n.ID] = "old"
	}
	api.createUploadFn = func(_ context.Context, tgt UploadTarget, size int64) (string, error) {
		key := id.New("upl")
		s.ups[key] = &pendingUpload{target: tgt, size: size}
		s.updir[key] = api.uploadParentKey(tgt)
		api.uploads[key] = nil
		return key, nil
	}
	api.pieceETagFn = func(string) string { return s.last }
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, _ := io.ReadAll(r)
		up := s.ups[key]
		if up == nil {
			return 0, "", ErrGone
		}
		up.data = append(up.data, b...)
		api.uploads[key] = up.data
		if int64(len(up.data)) < up.size {
			return off + int64(len(b)), "", nil
		}
		dir := s.dirOf(key)
		i := s.findIn(dir, up.target.Name)
		awaiting := func(status int) error {
			return &client.APIError{Status: status, Details: map[string]any{"state": "awaiting_commit"}}
		}
		if s.viaCommit {
			return off + int64(len(b)), "", awaiting(409)
		}
		if i >= 0 {
			if up.target.OnConflict != "replace" {
				return off + int64(len(b)), "", awaiting(409)
			}
			if up.target.IfMatch != "" && api.children[dir][i].ETag != up.target.IfMatch {
				return off + int64(len(b)), "", awaiting(412)
			}
		}
		node := s.storeIn(dir, i, up.target.Name, up.data)
		s.done[key] = [2]string{node, s.last}
		delete(s.ups, key)
		delete(api.uploads, key)
		return off + int64(len(b)), node, nil
	}
	api.commitUploadFn = func(_ context.Context, key, name, onConflict string, ifMatch *string) (string, error) {
		up := s.ups[key]
		if up == nil {
			return "", ErrGone
		}
		if name == "" {
			name = up.target.Name
		}
		if onConflict == "" { // the upload's own policy
			onConflict = up.target.OnConflict
			if ifMatch == nil {
				ifMatch = &up.target.IfMatch
			}
		}
		dir := s.dirOf(key)
		i := s.findIn(dir, name)
		if i >= 0 {
			if onConflict != "replace" {
				return "", ErrNameTaken
			}
			if ifMatch != nil && *ifMatch != "" && api.children[dir][i].ETag != *ifMatch {
				return "", ErrPrecondition
			}
		}
		node := s.storeIn(dir, i, name, up.data)
		s.done[key] = [2]string{node, s.last}
		delete(s.ups, key)
		delete(api.uploads, key)
		return node, nil
	}
	api.deleteUploadFn = func(_ context.Context, key string) error {
		if s.ups[key] == nil {
			return ErrGone
		}
		delete(s.ups, key)
		return nil
	}
	api.moveNodeFn = func(_ context.Context, nodeID, etag string, t MoveTarget) (Node, error) {
		src, i := "", -1
		for dir, kids := range api.children {
			for k := range kids {
				if kids[k].ID == nodeID {
					src, i = dir, k
				}
			}
		}
		if i < 0 {
			return Node{}, ErrGone
		}
		n := &api.children[src][i]
		if etag != n.ETag {
			return Node{}, ErrPrecondition
		}
		dest := api.uploadParentKey(UploadTarget{Folder: t.Folder, Parent: t.Parent})
		if j := s.findIn(dest, t.Name); j >= 0 && !(dest == src && j == i) {
			if t.OnConflict != "replace" {
				return Node{}, ErrNameTaken
			}
			gone := api.children[dest][j].ID
			api.children[dest] = append(api.children[dest][:j], api.children[dest][j+1:]...)
			delete(s.data, gone)
			if dest == src && j < i {
				i--
			}
			n = &api.children[src][i]
		}
		s.seq++
		n.Name, n.ETag = t.Name, fmt.Sprintf(`"e%d"`, s.seq)
		if dest != src {
			moved := *n
			api.children[src] = append(api.children[src][:i], api.children[src][i+1:]...)
			api.children[dest] = append(api.children[dest], moved)
			return moved, nil
		}
		return *n, nil
	}
	return s
}

func (s *etagServer) find(name string) int { return s.findIn(s.dir, name) }

// dirOf is the folder the upload key was created for.
func (s *etagServer) dirOf(key string) string {
	if d := s.updir[key]; d != "" {
		return d
	}
	return s.dir
}

func (s *etagServer) findIn(dir, name string) int {
	for i, n := range s.api.children[dir] {
		if n.Name == name {
			return i
		}
	}
	return -1
}

// store writes a new version under name (replacing child i when i >= 0) and returns its node id.
func (s *etagServer) store(i int, name string, data []byte) string {
	return s.storeIn(s.dir, i, name, data)
}

func (s *etagServer) storeIn(dir string, i int, name string, data []byte) string {
	s.seq++
	s.last = fmt.Sprintf(`"e%d"`, s.seq)
	sum := sha256.Sum256(data)
	if i < 0 {
		n := Node{ID: id.New("nod"), ParentID: dir, Name: name, Kind: "file", ModifiedAt: time.Now()}
		s.api.children[dir] = append(s.api.children[dir], n)
		i = len(s.api.children[dir]) - 1
	}
	n := &s.api.children[dir][i]
	n.Size, n.ETag, n.SHA256 = int64(len(data)), s.last, hex.EncodeToString(sum[:])
	s.data[n.ID] = string(data)
	return n.ID
}

func (s *etagServer) wantState(t *testing.T, want ...string) {
	t.Helper()
	s.api.mu.Lock()
	var got []string
	for _, n := range s.api.children[s.dir] {
		got = append(got, n.Name+"="+s.data[n.ID])
	}
	s.api.mu.Unlock()
	sort.Strings(got)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("server holds %q, want %q", got, want)
	}
}

func (s *etagServer) lastTarget(t *testing.T) UploadTarget {
	t.Helper()
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if len(s.api.createTargets) == 0 {
		t.Fatal("no upload was created")
	}
	return s.api.createTargets[len(s.api.createTargets)-1]
}

// heldAnswer parks the answer to the first piece after the server has stored it. With lose set, the answer never
// comes: the request fails as a dropped connection would.
type heldAnswer struct {
	entered chan struct{}
	release chan struct{}
	lose    atomic.Bool
}

func holdAnswer(api *fakeAPI) *heldAnswer {
	h := &heldAnswer{entered: make(chan struct{}, 1), release: make(chan struct{})}
	var once atomic.Bool
	api.uploadPieceAfterFn = func(ctx context.Context, _ string, _, _ int64) error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		h.entered <- struct{}{}
		select {
		case <-h.release:
			if h.lose.Load() {
				return ErrTransient
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return h
}

// settleDelay lets a call that races the delayed answer reach the upload before the test releases the answer.
const settleDelay = 150 * time.Millisecond

type opened struct {
	h uint64
	e syscall.Errno
}

// goOpenWrite opens ino for writing in the background and reports the result.
func goOpenWrite(f *FS, ino uint64) chan opened {
	done := make(chan opened, 1)
	go func() {
		h, e := f.OpenWrite(context.Background(), ino, true)
		done <- opened{h, e}
	}()
	return done
}

func awaitOpen(t *testing.T, done chan opened) uint64 {
	t.Helper()
	select {
	case r := <-done:
		if r.e != 0 {
			t.Fatalf("open for write = %v", r.e)
		}
		return r.h
	case <-time.After(10 * time.Second):
		t.Fatal("open for write never returned")
	}
	return 0
}

// existingDoc makes a tree with one server file "doc" (ETag v1) and returns its inode.
func existingDoc(t *testing.T) (*FS, *fakeAPI, *etagServer, uint64, uint64) {
	t.Helper()
	return existingDocWith(t, uploadTreeOpts())
}

func existingDocWith(t *testing.T, o Options) (*FS, *fakeAPI, *etagServer, uint64, uint64) {
	t.Helper()
	f, api, root := writeTree(t, o)
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir, fileNode("doc", 3))
	attr, e := f.Lookup(context.Background(), parent, "doc")
	if e != 0 {
		t.Fatal(e)
	}
	return f, api, srv, parent, attr.Ino
}

// saveDoc writes content over ino and closes it, which starts the upload.
func saveDoc(t *testing.T, f *FS, ino uint64, content string) {
	t.Helper()
	h, e := f.OpenWrite(context.Background(), ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, content)
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
}

// The program opens the file again while the answer to the last piece is on its way: the next save is built on the
// version the server stored, so it replaces it and makes no conflict copy.
func TestReopenDuringLastPieceAnswerSavesOnNewVersion(t *testing.T) {
	f, api, srv, _, ino := existingDoc(t)
	held := holdAnswer(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	reopened := goOpenWrite(f, ino)
	time.Sleep(settleDelay) // the call has met the upload on the wire before its answer comes
	close(held.release)
	h := awaitOpen(t, reopened)
	writeAll(t, f, h, "second")
	if e := f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc=second")
	if tgt := srv.lastTarget(t); tgt.IfMatch != `"e1"` || tgt.OnConflict != "replace" {
		t.Fatalf("second upload = %+v, want a replace on the version the first one stored", tgt)
	}
}

// A rename in the same window succeeds and moves the version the server stored.
func TestRenameDuringLastPieceAnswerOfExistingFile(t *testing.T) {
	f, api, srv, parent, ino := existingDoc(t)
	held := holdAnswer(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), parent, "doc", parent, "doc2", 0) }()
	time.Sleep(settleDelay) // the call has met the upload on the wire before its answer comes
	close(held.release)
	select {
	case e := <-renamed:
		if e != 0 {
			t.Fatalf("rename = %v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rename never returned")
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc2=first")
}

// A file that has just been created is opened again in the window: its second upload replaces it by name and ETag
// instead of meeting its own name.
func TestReopenNewFileDuringLastPieceAnswer(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	held := holdAnswer(api)
	attr, h, e := f.Create(context.Background(), parent, "n.txt")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "one")
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitEntered(t, held.entered)
	reopened := goOpenWrite(f, attr.Ino)
	time.Sleep(settleDelay) // the call has met the upload on the wire before its answer comes
	close(held.release)
	h = awaitOpen(t, reopened)
	writeAll(t, f, h, "two")
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "n.txt=two")
	if tgt := srv.lastTarget(t); tgt.IfMatch != `"e1"` || tgt.OnConflict != "replace" {
		t.Fatalf("second upload = %+v, want a replace on the version the first one stored", tgt)
	}
}

// A new upload has offset 0 by definition; only a session that survived a failed attempt is asked.
func TestFreshUploadSendsNoOffsetRequest(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	putFile(t, f, parent, "a", "abc")
	waitNoPending(t, f)
	srv.wantState(t, "a=abc")
	api.mu.Lock()
	n := api.offsetCalls
	api.mu.Unlock()
	if n != 0 {
		t.Fatalf("a new upload asked for its offset %d times, want 0", n)
	}
}

func TestResumedUploadStillAsksItsOffset(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newUploadServer(api, dir)
	srv.failNext.Store(true)
	putFile(t, f, parent, "a", "abc")
	waitNoPending(t, f)
	srv.wantState(t, "a=abc")
	api.mu.Lock()
	n := api.offsetCalls
	api.mu.Unlock()
	if n != 1 {
		t.Fatalf("the retry asked for the offset %d times, want 1 (the first attempt none)", n)
	}
}

// While one file waits for its last answer, work on another file does not wait for it.
func TestLastPieceAnswerDoesNotBlockOtherNodes(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir, fileNode("doc", 3), fileNode("other", 3))
	ctx := context.Background()
	a, e := f.Lookup(ctx, parent, "doc")
	if e != 0 {
		t.Fatal(e)
	}
	b, e := f.Lookup(ctx, parent, "other")
	if e != 0 {
		t.Fatal(e)
	}
	held := holdAnswer(api)
	saveDoc(t, f, a.Ino, "first")
	waitEntered(t, held.entered)
	reopened := goOpenWrite(f, a.Ino) // waits for the answer
	otherDone := make(chan syscall.Errno, 1)
	go func() {
		h, e := f.OpenWrite(ctx, b.Ino, true)
		if e != 0 {
			otherDone <- e
			return
		}
		_ = f.Release(h)
		otherDone <- f.Rename(ctx, parent, "other", parent, "other2", 0)
	}()
	select {
	case e := <-otherDone:
		if e != 0 {
			close(held.release)
			t.Fatalf("work on the other file = %v", e)
		}
	case <-time.After(5 * time.Second):
		close(held.release)
		t.Fatal("work on another file waited for the last piece's answer")
	}
	select {
	case <-reopened:
		t.Fatal("the reopen returned before the answer")
	default:
	}
	close(held.release)
	h := awaitOpen(t, reopened)
	writeAll(t, f, h, "again")
	_ = f.Release(h)
	waitNoPending(t, f)
	srv.wantState(t, "doc=again", "other2=")
}

// The wait is bounded. When it runs out, the spool stays and the open goes on; the request it cancelled had been
// completed by the server (its answer was lost), and the retry finds that out by size and SHA-256: no conflict copy,
// and a later save builds on the stored version.
func TestLastPieceWaitTimeoutKeepsSpoolAndRetryCommits(t *testing.T) {
	f, api, srv, _, ino := existingDoc(t)
	f.lastPieceWait = 100 * time.Millisecond
	held := holdAnswer(api)
	held.lose.Store(true)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	started := time.Now()
	h, e := f.OpenWrite(context.Background(), ino, false)
	if e != 0 {
		t.Fatalf("open after the wait ran out = %v", e)
	}
	if d := time.Since(started); d > 5*time.Second {
		t.Fatalf("the bounded wait took %v", d)
	}
	if n := len(f.Pending()); n != 1 {
		t.Fatalf("pending writes = %d, want the spool kept", n)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc=first")
	saveDoc(t, f, ino, "second")
	waitNoPending(t, f)
	srv.wantState(t, "doc=second")
	if got := srv.lastTarget(t); got.IfMatch != `"e1"` {
		t.Fatalf("later save used If-Match %q, want the stored version %q", got.IfMatch, `"e1"`)
	}
}

// A rename over a file that was just created, whose last piece is still waiting for its answer, takes the name the
// server gave it: the move replaces the committed file and does not meet its name.
func TestRenameOverNewFileDuringLastPieceAnswer(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir, fileNode("doc", 3))
	held := holdAnswer(api)
	putFile(t, f, parent, "t", "fresh")
	waitEntered(t, held.entered)
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), parent, "doc", parent, "t", 0) }()
	time.Sleep(settleDelay)
	close(held.release)
	select {
	case e := <-renamed:
		if e != 0 {
			t.Fatalf("rename = %v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rename never returned")
	}
	waitNoPending(t, f)
	srv.wantState(t, "t=old")
}

// holdCommit parks the answer to the first commit after the server has handled it.
func holdCommit(api *fakeAPI) *heldAnswer {
	h := &heldAnswer{entered: make(chan struct{}, 1), release: make(chan struct{})}
	var once atomic.Bool
	api.commitAfterFn = func(ctx context.Context, _ string) error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		h.entered <- struct{}{}
		select {
		case <-h.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return h
}

func (s *etagServer) names(key string) []string {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	var out []string
	for _, n := range s.api.children[key] {
		out = append(out, n.Name)
	}
	return out
}

// Production timing: the metadata timeout is no longer than the wait bound. The rename must give up waiting for the
// slow answer and still succeed: no EIO, no conflict copy, the server file under the new name with the bytes.
func TestRenameGivesUpWaitingAtProductionTiming(t *testing.T) {
	o := uploadTreeOpts()
	o.MetaTimeout = 400 * time.Millisecond // the wait bound is 30 s, longer than this
	f, api, srv, parent, ino := existingDocWith(t, o)
	held := holdAnswer(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), parent, "doc", parent, "doc2", 0) }()
	select {
	case e := <-renamed:
		if e != 0 {
			t.Fatalf("rename = %v, want 0 after giving up the wait", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rename never returned")
	}
	close(held.release) // the answer comes after the rename gave up
	waitNoPending(t, f)
	srv.wantState(t, "doc2=first")
}

// A never-committed file moved to another folder while its last answer is on the way ends up only at the new place.
func TestCrossFolderRenameOfNewFileDuringLastPieceAnswer(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	held := holdAnswer(api)
	putFile(t, f, parent, "n", "fresh")
	waitEntered(t, held.entered)
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), parent, "n", root, "n2", 0) }()
	time.Sleep(settleDelay)
	close(held.release)
	select {
	case e := <-renamed:
		if e != 0 {
			t.Fatalf("rename = %v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rename never returned")
	}
	waitNoPending(t, f)
	if got := srv.names(dir); len(got) != 0 {
		t.Fatalf("old folder still holds %q", got)
	}
	if got := srv.names(api.folders[0].ID); len(got) != 1 || got[0] != "n2" {
		t.Fatalf("new folder holds %q, want n2", got)
	}
}

// The commit's answer is on its way when the file is opened again: the commit is left to finish, the reopened
// save is built on the version it stored, and no conflict copy appears.
func TestReopenDuringCommitAnswerSavesOnNewVersion(t *testing.T) {
	f, api, srv, _, ino := existingDoc(t)
	srv.viaCommit = true
	held := holdCommit(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	h, e := f.OpenWrite(context.Background(), ino, false) // keeps the spool's bytes
	if e != 0 {
		t.Fatalf("reopen = %v", e)
	}
	if _, e = f.Write(h, 5, []byte("+more")); e != 0 {
		t.Fatal(e)
	}
	close(held.release)
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc=first+more")
	if tgt := srv.lastTarget(t); tgt.IfMatch != `"e1"` {
		t.Fatalf("reopened save used If-Match %q, want the version the commit stored", tgt.IfMatch)
	}
}

// The held commit answers 412 (someone else changed the file): exactly one conflict copy, made by the newer
// generation, holding both the first save's bytes and the reopened handle's.
func TestReopenDuringCommitAnswering412MakesOneConflictCopy(t *testing.T) {
	f, api, srv, _, ino := existingDoc(t)
	srv.viaCommit = true
	api.mu.Lock()
	api.children[srv.dir][0].ETag = `"other"`
	api.mu.Unlock()
	held := holdCommit(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	h, e := f.OpenWrite(context.Background(), ino, false)
	if e != 0 {
		t.Fatalf("reopen = %v", e)
	}
	if _, e = f.Write(h, 5, []byte("+more")); e != 0 {
		t.Fatal(e)
	}
	close(held.release)
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	var copies []string
	for _, n := range api.children[srv.dir] {
		if n.Name != "doc" {
			if !strings.Contains(n.Name, "(conflict ") {
				t.Fatalf("unexpected node %q", n.Name)
			}
			copies = append(copies, srv.data[n.ID])
		}
	}
	if len(copies) != 1 || copies[0] != "first+more" {
		t.Fatalf("conflict copies = %q, want exactly one with both writes", copies)
	}
}
