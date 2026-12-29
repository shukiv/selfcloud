// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// checkUploads makes the fake answer CheckUpload from the server model: a live upload is open, a finished one reports
// the node it made with the ETag it had then, any other is gone.
func (s *etagServer) checkUploads() { s.api.checkUploadFn = s.checkUploadsFn() }

func (s *etagServer) checkUploadsFn() func(context.Context, string) (UploadStatus, error) {
	return func(_ context.Context, key string) (UploadStatus, error) {
		s.api.mu.Lock()
		defer s.api.mu.Unlock()
		if s.ups[key] != nil {
			return UploadStatus{}, nil
		}
		if d, ok := s.done[key]; ok {
			return UploadStatus{Completed: true, NodeID: d[0], ETag: d[1]}, nil
		}
		return UploadStatus{}, ErrGone
	}
}

// trackDeletes makes DeleteNode the Trash: a node whose ETag matches leaves the folder, any other meets 412.
func (s *etagServer) trackDeletes() {
	s.api.deleteNodeFn = func(_ context.Context, nodeID, etag string) error {
		s.api.mu.Lock()
		defer s.api.mu.Unlock()
		kids := s.api.children[s.dir]
		for i, n := range kids {
			if n.ID != nodeID {
				continue
			}
			if n.ETag != etag {
				return ErrPrecondition
			}
			s.api.children[s.dir] = append(kids[:i:i], kids[i+1:]...)
			return nil
		}
		return ErrNotFound
	}
}

func awaitErrno(t *testing.T, ch chan syscall.Errno, what string) syscall.Errno {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never returned", what)
	}
	return 0
}

func namesIn(t *testing.T, f *FS, dir uint64) []string {
	t.Helper()
	entries, e := f.Readdir(context.Background(), dir)
	if e != 0 {
		t.Fatal(e)
	}
	var out []string
	for _, en := range entries {
		out = append(out, en.Name)
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

func (s *etagServer) hasNode(name string) bool {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return s.find(name) >= 0
}

// A new file is unlinked while the answer to its last piece is on the way: the server completes the upload anyway, so
// the unlink waits for the answer and then trashes the committed file. It must not come back.
func TestUnlinkNewFileDuringLastPieceAnswer(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	held := holdAnswer(api)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	done := make(chan syscall.Errno, 1)
	go func() { done <- f.Unlink(context.Background(), parent, "n.txt") }()
	time.Sleep(settleDelay)
	close(held.release)
	if e := awaitErrno(t, done, "unlink"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	waitNoPending(t, f)
	srv.wantState(t)
	for _, n := range namesIn(t, f, parent) {
		if n == "n.txt" {
			t.Fatal("the deleted file is listed again")
		}
	}
}

// An existing file is unlinked while its re-save is being answered: the delete goes out on the version the save stored.
func TestUnlinkExistingFileDuringLastPieceAnswer(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, srv, parent, ino := existingDocWith(t, o)
	srv.trackDeletes()
	held := holdAnswer(api)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	done := make(chan syscall.Errno, 1)
	go func() { done <- f.Unlink(context.Background(), parent, "doc") }()
	time.Sleep(settleDelay)
	close(held.release)
	if e := awaitErrno(t, done, "unlink"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	waitNoPending(t, f)
	srv.wantState(t)
	api.mu.Lock()
	etags := append([]string(nil), api.deleteEtags...)
	api.mu.Unlock()
	if len(etags) != 1 || etags[0] != `"e1"` {
		t.Fatalf("delete ETags = %q, want the version the save stored", etags)
	}
	if got := notesOf(&noted); strings.Contains(got, "changed on the server") {
		t.Fatalf("a note says the delete was refused: %q", got)
	}
}

// A rename over an existing file whose re-save is still being answered: the save brings no second file back, and the
// moved source is the only file with that name.
func TestRenameOverTargetDuringItsLastPieceAnswer(t *testing.T) {
	f, api, srv, parent, ino := existingDoc(t)
	srv.trackDeletes()
	held := holdAnswer(api)
	saveDoc(t, f, ino, "target")
	waitEntered(t, held.entered)
	putFile(t, f, parent, "s", "source")
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), parent, "s", parent, "doc", 0) }()
	time.Sleep(settleDelay)
	close(held.release)
	if e := awaitErrno(t, renamed, "rename"); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc=source")
}

// The wait runs out: the unlink returns at once, and when the answer has landed the undo trashes the node at the ETag
// the server answered.
func TestUnlinkGivesUpAndUndoDeletesAnsweredNode(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	srv.checkUploads()
	held := holdAnswer(api)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	started := time.Now()
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	if d := time.Since(started); d > 5*time.Second {
		t.Fatalf("the bounded wait took %v", d)
	}
	close(held.release)
	eventually(t, "the undo deleting the file", func() bool { return !srv.hasNode("n.txt") })
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.deleteEtags) != 1 || api.deleteEtags[0] != `"e1"` {
		t.Fatalf("undo delete ETags = %q, want the answered one", api.deleteEtags)
	}
}

// Someone else changed the node after the answer: its ETag moved on, the undo meets 412, leaves the file, says so and
// drops its record.
func TestUndoNeverDeletesAChangedNode(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, root := writeTree(t, o)
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	srv.checkUploads()
	held := holdAnswer(api)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	answered := srv.checkUploadsFn()
	api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		st, err := answered(ctx, key)
		if err != nil || !st.Completed {
			return st, err
		}
		d := [2]string{st.NodeID, st.ETag}
		// Another writer changes the file after it was answered, before the undo can see the answer.
		api.mu.Lock()
		for i := range api.children[dir] {
			if api.children[dir][i].ID == d[0] {
				api.children[dir][i].ETag = `"other"`
			}
		}
		api.mu.Unlock()
		return UploadStatus{Completed: true, NodeID: d[0], ETag: d[1]}, nil
	}
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	close(held.release)
	eventually(t, "the undo's refused delete", func() bool { return strings.Contains(notesOf(&noted), "kept") })
	if !srv.hasNode("n.txt") {
		t.Fatal("the undo deleted a file another writer changed")
	}
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
}

func undoFiles(t *testing.T, f *FS) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(f.spoolDir, "*"+undoExt))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The upload's answer names one node; a file made again under the same name is another node and survives.
func TestUndoTouchesOnlyTheAnsweredNode(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	srv.checkUploads()
	// The server finished the upload; before the undo sees the answer the name is taken by a node made later. The swap
	// happens inside the answer, so the undo goroutine, which is already polling, cannot get ahead of it.
	var first, second Node
	answered := srv.checkUploadsFn()
	api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		st, err := answered(ctx, key)
		if err == nil && st.Completed {
			api.mu.Lock()
			if second.ID == "" {
				first = api.children[dir][0]
				api.children[dir][0] = fileNode("n.txt", 1)
				api.children[dir][0].ParentID = dir
				second = api.children[dir][0]
			}
			api.mu.Unlock()
		}
		return st, err
	}
	held := holdAnswer(api)
	held.lose.Store(true)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	close(held.release)
	eventually(t, "the undo's delete", func() bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		return len(api.deleteNodes) > 0
	})
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.deleteNodes[0] != first.ID || first.ID == second.ID {
		t.Fatalf("undo deleted %q, want only the answered node %q", api.deleteNodes[0], first.ID)
	}
	if len(api.children[dir]) != 1 || api.children[dir][0].ID != second.ID {
		t.Fatalf("the file made again did not survive: %+v", api.children[dir])
	}
}

// A file whose last piece is still being sent is unlinked at once: no wait, no undo.
func TestUnlinkBeforeLastPieceWroteNeedsNoUndo(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.checkUploads()
	entered, release := blockFirstPiece(api)
	defer close(release)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, entered)
	started := time.Now()
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	if d := time.Since(started); d > 2*time.Second {
		t.Fatalf("unlink waited %v", d)
	}
	if got := undoFiles(t, f); len(got) != 0 {
		t.Fatalf("undo records = %v, want none", got)
	}
	api.mu.Lock()
	n := len(api.checkCalls)
	api.mu.Unlock()
	if n != 0 {
		t.Fatalf("the server was asked about the upload %d times", n)
	}
}

// The wait runs out and the mount stops with the answer still unknown: the undo record survives, a new mount on the
// same spool directory runs it, and once the server reports the upload completed the node is trashed and the record
// is gone.
func TestUndoSurvivesRemount(t *testing.T) {
	o := uploadTreeOpts()
	o.CacheDir = t.TempDir()
	o.Identity = "https://drive.test\x00user:usr_test"
	f, api, root := writeTree(t, o)
	f.lastPieceWait = 50 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	// While the first mount runs the server still answers "open"; the answer comes after the remount.
	var answered atomic.Bool
	srv.checkUploads()
	completed := api.checkUploadFn
	api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		if !answered.Load() {
			return UploadStatus{}, nil
		}
		return completed(ctx, key)
	}
	held := holdAnswer(api)
	held.lose.Store(true)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	records := undoFiles(t, f)
	if len(records) != 1 {
		t.Fatalf("undo records = %v, want one", records)
	}
	if fi, err := os.Stat(records[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("undo record mode: %v %v", fi, err)
	}
	close(held.release)
	f.Close()
	// The server reports the upload completed while the mount was down.
	answered.Store(true)
	f2, err := New(api, Options{CacheDir: o.CacheDir, Identity: o.Identity, SpoolQuiet: -1, SpoolReserve: 0, MetaTimeout: 5 * time.Second,
		FreeBytes: o.FreeBytes, CacheMax: 10 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f2.Close)
	eventually(t, "the remounted undo trashing the node", func() bool { return !srv.hasNode("n.txt") })
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f2)) == 0 })
}

// The server answers the HEAD with every state the undo must handle.
func TestUndoAnswers(t *testing.T) {
	cases := []struct {
		name      string
		check     func() (UploadStatus, error)
		del       error
		wantKept  bool // the record stays
		wantNote  bool
		wantDelet bool
	}{
		{"gone", func() (UploadStatus, error) { return UploadStatus{}, ErrGone }, nil, false, false, false},
		{"forbidden", func() (UploadStatus, error) { return UploadStatus{}, ErrForbidden }, nil, true, false, false},
		{"not completed then", func() (UploadStatus, error) { return UploadStatus{}, nil }, nil, true, false, false},
		{"completed", func() (UploadStatus, error) {
			return UploadStatus{Completed: true, NodeID: "nod_" + strings.Repeat("a", 24), ETag: `"x"`}, nil
		}, nil, false, false, true},
		{"completed, 412", func() (UploadStatus, error) {
			return UploadStatus{Completed: true, NodeID: "nod_" + strings.Repeat("a", 24), ETag: `"x"`}, nil
		}, ErrPrecondition, false, true, true},
		{"completed, delete forbidden", func() (UploadStatus, error) {
			return UploadStatus{Completed: true, NodeID: "nod_" + strings.Repeat("a", 24), ETag: `"x"`}, nil
		}, ErrForbidden, true, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var noted lockedBuffer
			o := uploadTreeOpts()
			o.Notes = &noted
			f, api, _ := writeTree(t, o)
			f.undoCap = 100 * time.Millisecond
			f.undoWait = 10 * time.Millisecond
			f.undoSlow = 20 * time.Millisecond
			api.checkUploadFn = func(context.Context, string) (UploadStatus, error) { return c.check() }
			api.deleteNodeFn = func(context.Context, string, string) error { return c.del }
			uploadID := "upl_" + strings.Repeat("b", 24)
			if err := f.saveUndo(uploadID); err != nil {
				t.Fatal(err)
			}
			f.startUndo(uploadID, false)
			if c.name == "not completed then" {
				// An open upload is asked about for as long as the mount runs; only the end of the mount stops it.
				time.Sleep(300 * time.Millisecond)
				f.mu.Lock()
				running := f.undos[uploadID]
				f.mu.Unlock()
				if !running {
					t.Fatal("the undo gave up on an open upload")
				}
				f.Close()
			}
			eventually(t, "the undo run ending", func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return !f.undos[uploadID]
			})
			kept := len(undoFiles(t, f)) == 1
			if kept != c.wantKept {
				t.Fatalf("record kept = %v, want %v", kept, c.wantKept)
			}
			if got := strings.Contains(notesOf(&noted), "kept"); got != c.wantNote {
				t.Fatalf("note = %v, want %v (%q)", got, c.wantNote, notesOf(&noted))
			}
			api.mu.Lock()
			deleted := len(api.deleteNodes) > 0
			api.mu.Unlock()
			if deleted != c.wantDelet {
				t.Fatalf("delete sent = %v, want %v", deleted, c.wantDelet)
			}
		})
	}
}

// The wait for our own save's answer runs out on an existing file and the server completes the save meanwhile: the
// delete meets 412 on the old ETag, asks the upload for its own version and deletes that. No conflict copy, no undo
// left behind.
func TestUnlinkExistingAfterGiveUpDeletesOwnVersion(t *testing.T) {
	f, api, srv, parent, ino := existingDoc(t)
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	srv.trackDeletes()
	srv.checkUploads()
	held := holdAnswer(api)
	held.lose.Store(true)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	if e := f.Unlink(context.Background(), parent, "doc"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	close(held.release)
	srv.wantState(t)
	eventually(t, "no undo record left", func() bool { return len(undoFiles(t, f)) == 0 })
	waitNoPending(t, f)
	srv.wantState(t)
}

// The same, but someone else changed the file after our save completed: the delete keeps meeting 412, the unlink
// fails as before and the file stays.
func TestUnlinkExistingAfterGiveUpKeepsForeignChange(t *testing.T) {
	f, api, srv, parent, ino := existingDoc(t)
	f.lastPieceWait = 50 * time.Millisecond
	srv.trackDeletes()
	srv.checkUploads()
	held := holdAnswer(api)
	held.lose.Store(true)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	api.mu.Lock()
	api.children[srv.dir][0].ETag = `"other"`
	api.mu.Unlock()
	if e := f.Unlink(context.Background(), parent, "doc"); e != syscall.EIO {
		t.Fatalf("unlink = %v, want EIO", e)
	}
	close(held.release)
	if !srv.hasNode("doc") {
		t.Fatal("a file another writer changed was deleted")
	}
}

// A completed answer that names no usable node cannot be undone: the record goes, with a note.
func TestUndoWithoutNodeSaysSo(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, _ := writeTree(t, o)
	api.checkUploadFn = func(context.Context, string) (UploadStatus, error) { return UploadStatus{Completed: true}, nil }
	uploadID := "upl_" + strings.Repeat("c", 24)
	if err := f.saveUndo(uploadID); err != nil {
		t.Fatal(err)
	}
	f.startUndo(uploadID, false)
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	if !strings.Contains(notesOf(&noted), "may still be on the server") {
		t.Fatalf("no note: %q", notesOf(&noted))
	}
}

// The upload stays open past the fast phase of the undo, then completes: the node is trashed in the same session, with
// no remount, and the record is gone.
func TestUndoKeepsAskingAfterTheFastPhase(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	f.lastPieceWait = 50 * time.Millisecond
	f.undoCap = 60 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	f.undoSlow = 30 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	srv.checkUploads()
	completed := api.checkUploadFn
	var answered atomic.Bool
	api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		if !answered.Load() {
			return UploadStatus{}, nil
		}
		return completed(ctx, key)
	}
	held := holdAnswer(api)
	held.lose.Store(true)
	putFile(t, f, parent, "n.txt", "one")
	waitEntered(t, held.entered)
	if e := f.Unlink(context.Background(), parent, "n.txt"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	close(held.release)
	time.Sleep(400 * time.Millisecond) // well past the fast phase
	if !srv.hasNode("n.txt") || len(undoFiles(t, f)) != 1 {
		t.Fatal("the undo stopped before the upload completed")
	}
	answered.Store(true)
	eventually(t, "the undo trashing the node", func() bool { return !srv.hasNode("n.txt") })
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
}

// An undo found at mount start whose upload is gone says the deleted file may still be on the server; one that ran in
// the same session as the delete stays quiet.
func TestRestoredUndoGoneSaysSo(t *testing.T) {
	for _, restored := range []bool{true, false} {
		var noted lockedBuffer
		o := uploadTreeOpts()
		o.Notes = &noted
		f, _, _ := writeTree(t, o) // the fake answers ErrGone by default
		uploadID := "upl_" + strings.Repeat("d", 24)
		if err := f.saveUndo(uploadID); err != nil {
			t.Fatal(err)
		}
		f.startUndo(uploadID, restored)
		eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
		got := strings.Contains(notesOf(&noted), "may still be on the server")
		if got != restored {
			t.Fatalf("restored=%v: note = %v (%q)", restored, got, notesOf(&noted))
		}
	}
}

// noSpoolFiles fails when the spool directory still holds a record or a data file. It waits: the uploader takes the
// spool out of f.spools under f.mu but removes its .data and then its .json only after it has unlocked, so Pending can
// be empty while the files are still going. A record written again after the finish never goes away, so the wait still
// catches the bug this check is for.
func noSpoolFiles(t *testing.T, f *FS) {
	t.Helper()
	left := func() []string {
		var all []string
		for _, pat := range []string{"*.json", "*.data"} {
			m, err := filepath.Glob(filepath.Join(f.spoolDir, pat))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, m...)
		}
		return all
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		if len(left()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("spool files left behind: %v", left())
}

func (s *etagServer) createCount() int {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return len(s.api.createTargets)
}

// hasSpool reports whether ino still has a local spool.
func (f *FS) hasSpool(ino uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.spools[ino] != nil
}

// renameSourceCommitsDuringTheWait renames a never-committed source "s" over "doc" while the target's last piece is
// being answered. A source that is not held can finish its upload while Rename waits for the target; Rename must then
// move the committed node, not retarget a spool that is gone.
func renameSourceCommitsDuringTheWait(t *testing.T, crossFolder bool) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dir := subdir(t, f, root)
	srcParent := parent
	srcDir := dir
	if crossFolder {
		attr, e := f.Mkdir(context.Background(), root, "e")
		if e != 0 {
			t.Fatal(e)
		}
		f.mu.Lock()
		srcParent, srcDir = attr.Ino, f.recs[attr.Ino].node
		f.mu.Unlock()
	}
	srv := newEtagServer(api, dir, fileNode("doc", 3))
	srv.trackDeletes()
	docAttr, e := f.Lookup(context.Background(), parent, "doc")
	if e != 0 {
		t.Fatal(e)
	}
	held := holdAnswer(api)
	saveDoc(t, f, docAttr.Ino, "target")
	waitEntered(t, held.entered)
	putFile(t, f, srcParent, "s", "source")
	sAttr, e := f.Lookup(context.Background(), srcParent, "s")
	if e != 0 {
		t.Fatal(e)
	}
	before := srv.createCount()
	f.afterTargetSettle = func() {
		eventually(t, "the source's upload committing", func() bool {
			return srv.hasNode("s") || srv.hasNodeIn(srcDir, "s")
		})
		eventually(t, "the source's spool going", func() bool { return !f.hasSpool(sAttr.Ino) })
	}
	renamed := make(chan syscall.Errno, 1)
	go func() { renamed <- f.Rename(context.Background(), srcParent, "s", parent, "doc", 0) }()
	time.Sleep(settleDelay)
	close(held.release)
	if e := awaitErrno(t, renamed, "rename"); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "doc=source")
	if crossFolder && srv.hasNodeIn(srcDir, "s") {
		t.Fatal("the source is still in its old folder")
	}
	noSpoolFiles(t, f)
	if got := srv.createCount() - before; got != 1 {
		t.Fatalf("uploads created after the rename started = %d, want only the source's own", got)
	}
}

func TestRenameOverTargetWhenSourceCommitsDuringTheWait(t *testing.T) {
	renameSourceCommitsDuringTheWait(t, false)
}

func TestCrossFolderRenameOverTargetWhenSourceCommitsDuringTheWait(t *testing.T) {
	renameSourceCommitsDuringTheWait(t, true)
}

func (s *etagServer) hasNodeIn(dir, name string) bool {
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	return s.findIn(dir, name) >= 0
}

// A restored undo whose first CheckUpload fails on the network keeps its note for the first real answer.
func TestRestoredUndoKeepsItsNoteAfterANetworkError(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, _ := writeTree(t, o)
	f.undoWait = 10 * time.Millisecond
	var calls atomic.Int32
	api.checkUploadFn = func(context.Context, string) (UploadStatus, error) {
		if calls.Add(1) == 1 {
			return UploadStatus{}, ErrTransient
		}
		return UploadStatus{}, ErrGone
	}
	uploadID := "upl_" + strings.Repeat("e", 24)
	if err := f.saveUndo(uploadID); err != nil {
		t.Fatal(err)
	}
	f.startUndo(uploadID, true)
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	if n := strings.Count(notesOf(&noted), "a file deleted before the mount stopped may still be on the server"); n != 1 {
		t.Fatalf("note written %d times, want once: %q", n, notesOf(&noted))
	}
	if calls.Load() != 2 {
		t.Fatalf("CheckUpload calls = %d, want 2", calls.Load())
	}
}

// A save lands between the user's delete and the undo: the answer names the version the upload made (E1), the node is
// at E2, so the delete meets 412, the node stays, one note says so and the record goes.
func TestUndoKeepsANewerVersion(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, root := writeTree(t, o)
	_, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir, fileNode("doc", 3))
	srv.trackDeletes()
	api.mu.Lock()
	node := api.children[dir][0]
	api.children[dir][0].ETag = `"e2"`
	api.mu.Unlock()
	api.checkUploadFn = func(context.Context, string) (UploadStatus, error) {
		return UploadStatus{Completed: true, NodeID: node.ID, ETag: `"e1"`}, nil
	}
	uploadID := "upl_" + strings.Repeat("d", 24)
	if err := f.saveUndo(uploadID); err != nil {
		t.Fatal(err)
	}
	f.startUndo(uploadID, false)
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	if !srv.hasNode("doc") {
		t.Fatal("the undo trashed a newer version")
	}
	if n := strings.Count(notesOf(&noted), "a file was kept: it changed after you deleted it"); n != 1 {
		t.Fatalf("keep note written %d times: %q", n, notesOf(&noted))
	}
}

// An answer from a record made before the server stored the tag names the node but no ETag: nothing is deleted, the
// file stays, the note says so and the record goes.
func TestUndoWithNodeButNoETagDeletesNothing(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, root := writeTree(t, o)
	_, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir, fileNode("doc", 3))
	srv.trackDeletes()
	api.mu.Lock()
	node := api.children[dir][0]
	api.mu.Unlock()
	api.checkUploadFn = func(context.Context, string) (UploadStatus, error) {
		return UploadStatus{Completed: true, NodeID: node.ID}, nil
	}
	uploadID := "upl_" + strings.Repeat("e", 24)
	if err := f.saveUndo(uploadID); err != nil {
		t.Fatal(err)
	}
	f.startUndo(uploadID, false)
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	if !srv.hasNode("doc") {
		t.Fatal("the undo deleted a file with no version to delete by")
	}
	api.mu.Lock()
	n := len(api.deleteNodes)
	api.mu.Unlock()
	if n != 0 {
		t.Fatalf("DeleteNode called %d times, want 0", n)
	}
	if !strings.Contains(notesOf(&noted), "may still be on the server") {
		t.Fatalf("no note: %q", notesOf(&noted))
	}
}

// A never-committed source is renamed over an existing target (it has a node on the server) whose last piece was given
// up on: the source takes over the target's node, so dropping the target's spool records no undo that could trash it.
func TestRenameRetargetOntoExistingNodeRecordsNoUndo(t *testing.T) {
	sleepUntilClose := func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		return ctx.Err()
	}
	f, api, space := writeTree(t, Options{CacheDir: t.TempDir(), Identity: "rename-no-undo", SpoolQuiet: time.Hour,
		Sleep: sleepUntilClose})
	f.lastPieceWait = 50 * time.Millisecond
	// The upload stays open, so an undo, if one were recorded, would keep its record.
	api.checkUploadFn = func(context.Context, string) (UploadStatus, error) { return UploadStatus{}, nil }
	root, parent := api.folders[0].ID, api.folders[0].RootNodeID
	api.children[root] = []Node{{ID: id.New("nod"), ParentID: parent, Name: "target.txt", Kind: "file", ETag: `"t1"`}}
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
	targetSpool.UploadID = "upl_" + strings.Repeat("f", 24)
	targetSpool.answerPending = true // the last piece is on the wire: this is the state that would record an undo
	f.mu.Unlock()
	if err := f.saveSpool(targetSpool); err != nil {
		t.Fatal(err)
	}
	_, h, errno = f.Create(context.Background(), space, "source.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("pending source")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	if errno := f.Rename(context.Background(), space, "source.txt", space, "target.txt", 0); errno != 0 {
		t.Fatalf("rename errno = %v", errno)
	}
	if f.hasSpool(targetAttr.Ino) {
		t.Fatal("the target's spool was not dropped")
	}
	if got := undoFiles(t, f); len(got) != 0 {
		t.Fatalf("undo records = %v, want none", got)
	}
}

// After the 412 retry deleted the node, the upload's undo must not run: no record, no false note.
func TestUnlinkRetryLeavesNoUndoAndNoFalseNote(t *testing.T) {
	var noted lockedBuffer
	o := uploadTreeOpts()
	o.Notes = &noted
	f, api, srv, parent, ino := existingDocWith(t, o)
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	srv.trackDeletes()
	// As the real server does: once the node is gone the completed answer names no file.
	answered := srv.checkUploadsFn()
	api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		st, err := answered(ctx, key)
		if err == nil && st.Completed && !srv.hasNode("doc") {
			st.NodeID, st.ETag = "", ""
		}
		return st, err
	}
	held := holdAnswer(api)
	held.lose.Store(true)
	saveDoc(t, f, ino, "first")
	waitEntered(t, held.entered)
	if e := f.Unlink(context.Background(), parent, "doc"); e != 0 {
		t.Fatalf("unlink = %v", e)
	}
	close(held.release)
	srv.wantState(t)
	eventually(t, "no undo record left", func() bool { return len(undoFiles(t, f)) == 0 })
	time.Sleep(100 * time.Millisecond)
	if got := notesOf(&noted); strings.Contains(got, "may still be on the server") {
		t.Fatalf("false note: %q", got)
	}
}

// The same rename over a NEW target (made on the mount, never committed, so no node yet) whose last piece is on the
// wire and whose wait gave up: the source takes over no node, the target's upload still makes one, so the spool goes
// with an undo. Once the upload completes the undo deletes that node by its ID and commit ETag, nothing else.
func TestRenameRetargetOverNewTargetKeepsItsUndo(t *testing.T) {
	sleepUntilClose := func(ctx context.Context, _ time.Duration) error {
		<-ctx.Done()
		return ctx.Err()
	}
	f, api, space := writeTree(t, Options{CacheDir: t.TempDir(), Identity: "rename-new-target", SpoolQuiet: time.Hour,
		Sleep: sleepUntilClose})
	f.lastPieceWait = 50 * time.Millisecond
	f.undoWait = 10 * time.Millisecond
	uploadID := "upl_" + strings.Repeat("a", 24)
	madeNode, madeETag := id.New("nod"), `"c1"`
	var completed atomic.Bool
	api.checkUploadFn = func(_ context.Context, key string) (UploadStatus, error) {
		if key == uploadID && completed.Load() {
			return UploadStatus{Completed: true, NodeID: madeNode, ETag: madeETag}, nil
		}
		return UploadStatus{}, nil
	}
	write := func(name, data string) uint64 {
		attr, h, errno := f.Create(context.Background(), space, name)
		if errno != 0 {
			t.Fatal(errno)
		}
		if _, errno = f.Write(h, 0, []byte(data)); errno != 0 {
			t.Fatal(errno)
		}
		if errno = f.Release(h); errno != 0 {
			t.Fatal(errno)
		}
		return attr.Ino
	}
	targetIno := write("target.txt", "pending target data")
	f.mu.Lock()
	targetSpool := f.spools[targetIno]
	targetSpool.UploadID = uploadID
	targetSpool.answerPending = true // the last piece is on the wire and its answer is not here
	f.mu.Unlock()
	if err := f.saveSpool(targetSpool); err != nil {
		t.Fatal(err)
	}
	sourceIno := write("source.txt", "pending source")
	if errno := f.Rename(context.Background(), space, "source.txt", space, "target.txt", 0); errno != 0 {
		t.Fatalf("rename errno = %v", errno)
	}
	if f.hasSpool(targetIno) {
		t.Fatal("the target's spool was not dropped")
	}
	if got := undoFiles(t, f); len(got) != 1 {
		t.Fatalf("undo records = %v, want one", got)
	}
	completed.Store(true)
	eventually(t, "the undo deleting the target's node", func() bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		return len(api.deleteNodes) > 0
	})
	eventually(t, "the undo record going", func() bool { return len(undoFiles(t, f)) == 0 })
	api.mu.Lock()
	nodes, etags := append([]string(nil), api.deleteNodes...), append([]string(nil), api.deleteEtags...)
	api.mu.Unlock()
	if len(nodes) != 1 || nodes[0] != madeNode || etags[0] != madeETag {
		t.Fatalf("deleted %q at %q, want only %q at %q", nodes, etags, madeNode, madeETag)
	}
	if !f.hasSpool(sourceIno) {
		t.Fatal("the source's own upload is gone")
	}
}
