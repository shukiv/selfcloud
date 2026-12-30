// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/fsutil"
)

// restoreRig is one mount that stops with a rename inside its last piece's window, and the server it leaves behind.
type restoreRig struct {
	f      *FS
	api    *fakeAPI
	srv    *etagServer
	parent uint64
	opts   Options
	notes  lockedBuffer

	beforeAnswer  func()
	createsBefore int
	pieces        atomic.Int32
}

func newRestoreRig(t *testing.T, existing ...Node) *restoreRig {
	t.Helper()
	r := &restoreRig{}
	o := uploadTreeOpts()
	o.CacheDir = t.TempDir()
	o.Notes = &r.notes
	f, api, root := writeTree(t, o)
	parent, dir := subdir(t, f, root)
	r.f, r.api, r.srv, r.parent, r.opts = f, api, newEtagServer(api, dir, existing...), parent, o
	return r
}

// create writes a new file, syncs it and closes it, which starts its upload.
func (r *restoreRig) create(t *testing.T, name, content string) {
	t.Helper()
	_, h, e := r.f.Create(context.Background(), r.parent, name)
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, r.f, h, content)
	if e = r.f.Fsync(h); e != 0 {
		t.Fatal(e)
	}
	if e = r.f.Release(h); e != 0 {
		t.Fatal(e)
	}
}

func (r *restoreRig) rename(t *testing.T, from, to string) {
	t.Helper()
	if e := r.f.Rename(context.Background(), r.parent, from, r.parent, to, 0); e != 0 {
		t.Fatalf("rename %s -> %s = %v", from, to, e)
	}
}

// stop ends the mount while the last piece is on the wire. Abrupt is a crash: the context is cancelled and the mount is
// dropped without Close. A clean stop is an unmount through Close. release lets a parked request go once it began.
func (r *restoreRig) stop(t *testing.T, abrupt bool, release chan struct{}) {
	t.Helper()
	f := r.f
	if abrupt {
		f.cancel()
		if release != nil {
			close(release)
		}
		f.wg.Wait()
		_ = fsutil.Unlock(f.spoolLock)
		_ = f.spoolLock.Close()
		f.spoolLock = nil
		return
	}
	done := make(chan struct{})
	go func() {
		f.Close()
		close(done)
	}()
	<-f.ctx.Done()
	if release != nil {
		close(release)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("unmount never returned")
	}
}

// remount starts a new mount on the same spool and server.
func (r *restoreRig) remount(t *testing.T) *FS {
	t.Helper()
	r.f = testFS(t, r.api, r.opts)
	return r.f
}

// records reads every spool record on disk, by path.
func (r *restoreRig) records(t *testing.T) map[string]map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(spoolDirectory(r.opts.CacheDir, "https://drive.test\x00user:usr_test"), "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, p := range files {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue // the upload ended and took its record between the listing and the read
		}
		if err != nil {
			t.Fatal(err)
		}
		var rec map[string]any
		if json.Unmarshal(b, &rec) == nil {
			out[p] = rec
		}
	}
	return out
}

// uploadRecord returns the one record that holds an upload, with its path.
func (r *restoreRig) uploadRecord(t *testing.T) (string, map[string]any) {
	t.Helper()
	var path string
	var got map[string]any
	for p, rec := range r.records(t) {
		if s, _ := rec["upload_id"].(string); s != "" {
			if got != nil {
				t.Fatal("two records hold an upload")
			}
			path, got = p, rec
		}
	}
	if got == nil {
		t.Fatalf("no record holds an upload: %v", r.records(t))
	}
	return path, got
}

// makeOldFormat rewrites the record as a version without the creation fields wrote it.
func (r *restoreRig) makeOldFormat(t *testing.T) {
	t.Helper()
	path, rec := r.uploadRecord(t)
	if rec["created_name"] != "a.tmp" {
		t.Fatalf("created_name = %v, want the name the upload was created under", rec["created_name"])
	}
	delete(rec, "created_name")
	delete(rec, "created_folder")
	delete(rec, "created_parent")
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// parkLastPiece parks the only piece so a test can rename inside its window. With serverGotPiece the server stores the
// piece and the answer is held (the upload is finished under its creation name); without it the piece is parked before
// the server reads it, so a stop cancels it and the upload stays open. release is nil for the first kind.
func (r *restoreRig) parkLastPiece(serverGotPiece bool) (entered, release chan struct{}) {
	r.srv.checkUploads()
	if serverGotPiece {
		return holdAnswer(r.api).entered, nil
	}
	return blockFirstPiece(r.api)
}

func (r *restoreRig) settle(t *testing.T, f *FS) {
	t.Helper()
	waitNoPendingWithin(t, f, 10*time.Second)
}

func variantName(abrupt, serverGotPiece bool) string {
	name := "clean"
	if abrupt {
		name = "abrupt"
	}
	if serverGotPiece {
		return name + " answer lost"
	}
	return name + " piece not read"
}

// A file renamed in its folder while its last piece is on the wire ends under its new name after the mount stopped
// and started again, whether the server had read the piece or not, and whatever way the mount stopped.
func TestRenameInLastPieceWindowSurvivesStop(t *testing.T) {
	for _, abrupt := range []bool{true, false} {
		for _, serverGotPiece := range []bool{false, true} {
			t.Run(variantName(abrupt, serverGotPiece), func(t *testing.T) {
				r := newRestoreRig(t)
				entered, release := r.parkLastPiece(serverGotPiece)
				r.create(t, "a.tmp", "abc")
				waitEntered(t, entered)
				r.rename(t, "a.tmp", "a")
				r.stop(t, abrupt, release)
				r.settle(t, r.remount(t))
				r.srv.wantState(t, "a=abc")
			})
		}
	}
}

// Editor safe save: write doc.tmp, sync, rename it over doc inside the last piece's window, stop. After the restart doc
// holds the new bytes and no doc.tmp is left.
func TestEditorSafeSaveSurvivesStop(t *testing.T) {
	for _, abrupt := range []bool{true, false} {
		for _, serverGotPiece := range []bool{false, true} {
			t.Run(variantName(abrupt, serverGotPiece), func(t *testing.T) {
				r := newRestoreRig(t, fileNode("doc", 3))
				entered, release := r.parkLastPiece(serverGotPiece)
				r.create(t, "doc.tmp", "newcontent")
				waitEntered(t, entered)
				r.rename(t, "doc.tmp", "doc")
				r.stop(t, abrupt, release)
				r.settle(t, r.remount(t))
				r.srv.wantState(t, "doc=newcontent")
			})
		}
	}
}

// Two renames inside the window: the file ends under the last name, and nothing is left under the first or middle one.
func TestTwoRenamesInLastPieceWindowSurviveStop(t *testing.T) {
	for _, serverGotPiece := range []bool{false, true} {
		t.Run(variantName(true, serverGotPiece), func(t *testing.T) {
			r := newRestoreRig(t)
			entered, release := r.parkLastPiece(serverGotPiece)
			r.create(t, "a.tmp", "abc")
			waitEntered(t, entered)
			r.rename(t, "a.tmp", "mid")
			r.rename(t, "mid", "new")
			r.stop(t, true, release)
			r.settle(t, r.remount(t))
			r.srv.wantState(t, "new=abc")
		})
	}
}

// The record of an upload carries where it was created, keeps it over a rename, and loses it with the upload id.
func TestRecordHoldsCreationNameAndClearsItWithTheUpload(t *testing.T) {
	r := newRestoreRig(t)
	entered, release := r.parkLastPiece(false)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	_, rec := r.uploadRecord(t)
	if rec["created_name"] != "a.tmp" || rec["created_folder"] == "" || rec["created_parent"] == "" {
		t.Fatalf("record = %v, want the creation name, folder and parent", rec)
	}
	r.rename(t, "a.tmp", "a")
	if _, rec = r.uploadRecord(t); rec["created_name"] != "a.tmp" || rec["name"] != "a" {
		t.Fatalf("record after the rename = %v, want name a created as a.tmp", rec)
	}
	close(release)
	waitNoPending(t, r.f)
	// The record file goes just after the spool leaves the pending list.
	until := time.Now().Add(5 * time.Second)
	for len(r.records(t)) != 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if recs := r.records(t); len(recs) != 0 {
		t.Fatalf("records after the upload = %v, want none", recs)
	}
	s := &spoolEntry{spoolRecord: spoolRecord{UploadID: "upl_x", CreatedName: "n", CreatedFolder: "f", CreatedParent: "p"}}
	s.forgetUploadLocked()
	if s.UploadID != "" || s.CreatedName != "" || s.CreatedFolder != "" || s.CreatedParent != "" {
		t.Fatalf("after forgetting the upload the record holds %+v", s.spoolRecord)
	}
}

// A record written before the creation fields existed, whose upload the server finished under its old name: the node
// is moved by id to the recorded name, and nothing is uploaded twice.
func TestOldRecordWithFinishedUploadIsMovedNotDuplicated(t *testing.T) {
	r := newRestoreRig(t)
	entered, _ := r.parkLastPiece(true)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	r.rename(t, "a.tmp", "a")
	r.stop(t, true, nil)
	r.makeOldFormat(t)
	r.settle(t, r.remount(t))
	r.srv.wantState(t, "a=abc")
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.createTargets) != 1 {
		t.Fatalf("uploads created = %+v, want only the first run's", r.api.createTargets)
	}
}

// An old record whose finished upload already sits under the recorded name (no rename) is finished as it stands: moving
// a node onto its own name would make a conflict copy.
func TestOldRecordWithFinishedUploadUnderItsNameIsKept(t *testing.T) {
	r := newRestoreRig(t)
	entered, _ := r.parkLastPiece(true)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	r.stop(t, true, nil)
	r.makeOldFormat(t)
	r.settle(t, r.remount(t))
	r.srv.wantState(t, "a.tmp=abc")
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.moveTargets) != 0 {
		t.Fatalf("moves = %+v, want none", r.api.moveTargets)
	}
}

// An old record whose upload is still open: the upload is deleted and started again under the recorded name.
func TestOldRecordWithOpenUploadRestartsUnderRecordedName(t *testing.T) {
	r := newRestoreRig(t)
	entered, release := r.parkLastPiece(false)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	_, rec := r.uploadRecord(t)
	old, _ := rec["upload_id"].(string)
	r.rename(t, "a.tmp", "a")
	r.stop(t, true, release)
	r.makeOldFormat(t)
	r.settle(t, r.remount(t))
	r.srv.wantState(t, "a=abc")
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.createTargets) != 2 || r.api.createTargets[1].Name != "a" {
		t.Fatalf("uploads created = %+v, want the first run's and a new one under a", r.api.createTargets)
	}
	deleted := false
	for _, id := range r.api.deleteCalls {
		deleted = deleted || id == old
	}
	if !deleted || r.srv.ups[old] != nil {
		t.Fatalf("open upload %s was not deleted: deletes %v", old, r.api.deleteCalls)
	}
}

// An old record whose CheckUpload fails: nothing is deleted and nothing restarts; the record stays for the next try.
func TestOldRecordWhoseCheckFailsIsKeptAndRetried(t *testing.T) {
	r := newRestoreRig(t)
	entered, _ := r.parkLastPiece(true)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	r.rename(t, "a.tmp", "a")
	r.stop(t, true, nil)
	r.makeOldFormat(t)
	_, rec := r.uploadRecord(t)
	kept, _ := rec["upload_id"].(string)
	real := r.srv.checkUploadsFn()
	var calls atomic.Int32
	second, gate := make(chan struct{}), make(chan struct{})
	r.api.checkUploadFn = func(ctx context.Context, key string) (UploadStatus, error) {
		switch calls.Add(1) {
		case 1:
			return UploadStatus{}, ErrTransient
		case 2:
			close(second)
			<-gate
		}
		return real(ctx, key)
	}
	f := r.remount(t)
	select {
	case <-second:
	case <-time.After(10 * time.Second):
		t.Fatal("the failed check was never retried")
	}
	r.api.mu.Lock()
	deletes, creates := append([]string(nil), r.api.deleteCalls...), len(r.api.createTargets)
	r.api.mu.Unlock()
	if len(deletes) != 0 || creates != 1 {
		t.Fatalf("after the failed check: deletes %v, uploads created %d; want nothing deleted or restarted", deletes, creates)
	}
	if _, rec = r.uploadRecord(t); rec["upload_id"] != kept {
		t.Fatalf("record upload_id = %v, want %s kept", rec["upload_id"], kept)
	}
	close(gate)
	r.settle(t, f)
	r.srv.wantState(t, "a=abc")
}

// moveHook wraps the server model's MoveNode. before runs first and may return an error in place of the move;
// after runs when the move was made and may return an error in place of its answer (the move still stands).
type moveHook struct {
	calls         atomic.Int32
	before, after func(ctx context.Context, n int) error
}

func (r *restoreRig) hookMoves(h *moveHook) {
	real := r.api.moveNodeFn
	r.api.moveNodeFn = func(ctx context.Context, node, etag string, t MoveTarget) (Node, error) {
		n := int(h.calls.Add(1))
		if h.before != nil {
			if err := h.before(ctx, n); err != nil {
				return Node{}, err
			}
		}
		out, err := real(ctx, node, etag, t)
		if err == nil && h.after != nil {
			if aerr := h.after(ctx, n); aerr != nil {
				return Node{}, aerr
			}
		}
		return out, err
	}
}

// renameCase is the plain rename (a.tmp -> a) and the rename over an existing doc (doc.tmp -> doc).
type renameCase struct {
	name, tmp, final, content string
	existing                  []Node
	want                      string
}

func renameCases() []renameCase {
	return []renameCase{
		{"plain", "a.tmp", "a", "abc", nil, "a=abc"},
		{"over", "doc.tmp", "doc", "newcontent", []Node{fileNode("doc", 3)}, "doc=newcontent"},
	}
}

// renameThenAnswer creates tc.tmp, renames it inside the last piece's window and lets the answer through, so the move
// starts. It returns once the answer was released.
func (r *restoreRig) renameThenAnswer(t *testing.T, tc renameCase) {
	t.Helper()
	held := holdAnswer(r.api)
	r.srv.checkUploads()
	r.create(t, tc.tmp, tc.content)
	waitEntered(t, held.entered)
	r.rename(t, tc.tmp, tc.final)
	if r.beforeAnswer != nil {
		r.beforeAnswer()
	}
	close(held.release)
}

// watchUploads starts counting the uploads and pieces a later mount sends.
func (r *restoreRig) watchUploads() {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	r.createsBefore = len(r.api.createTargets)
	r.api.uploadPieceBeforeFn = func(context.Context, string, int64, int64) { r.pieces.Add(1) }
}

// wantNoNewUpload checks the mount since watchUploads made no upload and sent no piece: only the move was retried.
func (r *restoreRig) wantNoNewUpload(t *testing.T) {
	t.Helper()
	r.api.mu.Lock()
	creates := len(r.api.createTargets) - r.createsBefore
	r.api.mu.Unlock()
	if creates != 0 || r.pieces.Load() != 0 {
		t.Fatalf("the next mount created %d uploads and sent %d pieces, want none", creates, r.pieces.Load())
	}
}

func (r *restoreRig) wantNoRecords(t *testing.T) {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for len(r.records(t)) != 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if recs := r.records(t); len(recs) != 0 {
		t.Fatalf("records left = %v, want none", recs)
	}
}

// The mount stops while the move of the finished upload runs: the record survives, and the next mount finishes the
// rename, with no conflict copy.
func TestStopDuringRenameMoveKeepsRecord(t *testing.T) {
	for _, tc := range renameCases() {
		for _, abrupt := range []bool{true, false} {
			t.Run(tc.name+"/"+variantName(abrupt, true), func(t *testing.T) {
				r := newRestoreRig(t, tc.existing...)
				moving := make(chan struct{})
				r.hookMoves(&moveHook{before: func(ctx context.Context, n int) error {
					if n != 1 {
						return nil
					}
					close(moving)
					<-ctx.Done()
					return ctx.Err()
				}})
				r.renameThenAnswer(t, tc)
				select {
				case <-moving:
				case <-time.After(10 * time.Second):
					t.Fatal("the move never started")
				}
				r.stop(t, abrupt, nil)
				r.uploadRecord(t) // the record survives the stop
				r.watchUploads()
				r.settle(t, r.remount(t))
				r.srv.wantState(t, tc.want)
				r.wantNoRecords(t)
				r.wantNoNewUpload(t)
			})
		}
	}
}

// A move that fails with an error a retry may fix (a transient one, then a plain server error) is tried again in the
// same run, and the file ends under its new name.
func TestTransientMoveFailureRetries(t *testing.T) {
	for _, tc := range renameCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestoreRig(t, tc.existing...)
			h := &moveHook{before: func(_ context.Context, n int) error {
				switch n {
				case 1:
					return ErrTransient
				case 2:
					return &client.APIError{Status: 503}
				}
				return nil
			}}
			r.hookMoves(h)
			r.renameThenAnswer(t, tc)
			r.settle(t, r.f)
			r.srv.wantState(t, tc.want)
			r.wantNoRecords(t)
			if got := h.calls.Load(); got != 3 {
				t.Fatalf("moves tried = %d, want 3", got)
			}
		})
	}
}

// The move reached the server but its answer was lost and the mount stopped: the next mount sees the node under its
// name and does not move it again (a second rename-over would make a conflict copy).
func TestMoveThatLandedIsNotRepeated(t *testing.T) {
	for _, tc := range renameCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestoreRig(t, tc.existing...)
			landed := make(chan struct{})
			h := &moveHook{after: func(ctx context.Context, n int) error {
				if n != 1 {
					return nil
				}
				close(landed)
				<-ctx.Done()
				return ctx.Err()
			}}
			r.hookMoves(h)
			r.renameThenAnswer(t, tc)
			select {
			case <-landed:
			case <-time.After(10 * time.Second):
				t.Fatal("the move never landed")
			}
			r.stop(t, true, nil)
			r.uploadRecord(t) // the mount cannot know the move landed, so the record stays
			r.watchUploads()
			r.settle(t, r.remount(t))
			r.srv.wantState(t, tc.want)
			r.wantNoRecords(t)
			r.wantNoNewUpload(t)
			if got := h.calls.Load(); got != 1 {
				t.Fatalf("moves made = %d, want only the one that landed", got)
			}
		})
	}
}

// A finished upload that names no node: the record goes on the way any lost upload does, and is not left failing.
func TestOldRecordFinishedWithoutNodeGoesOn(t *testing.T) {
	r := newRestoreRig(t)
	entered, _ := r.parkLastPiece(true)
	r.create(t, "a.tmp", "abc")
	waitEntered(t, entered)
	r.stop(t, true, nil)
	r.makeOldFormat(t)
	var checks atomic.Int32
	r.api.checkUploadFn = func(context.Context, string) (UploadStatus, error) {
		checks.Add(1)
		return UploadStatus{Completed: true}, nil
	}
	r.settle(t, r.remount(t))
	r.srv.wantState(t, "a.tmp=abc")
	r.wantNoRecords(t)
	if checks.Load() == 0 {
		t.Fatal("the upload was never checked")
	}
}

// A node the server no longer has (or a refused move) keeps today's way: a note, the old node stays, the spool ends.
func TestMoveOfMissingNodeFinishesWithNote(t *testing.T) {
	r := newRestoreRig(t)
	r.hookMoves(&moveHook{before: func(context.Context, int) error { return ErrNotFound }})
	r.renameThenAnswer(t, renameCases()[0])
	r.settle(t, r.f)
	r.srv.wantState(t, "a.tmp=abc")
	r.wantNoRecords(t)
	if !strings.Contains(notesOf(&r.notes), "could not be renamed on the server") {
		t.Fatalf("notes = %q, want the rename failure", notesOf(&r.notes))
	}
}

// The list that checks the base version of a rename-over fails once: no conflict copy is made, the record stays, and the
// retry in the same run puts the new bytes on doc.
func TestListFailureBeforeRenameOverRetries(t *testing.T) {
	tc := renameCases()[1]
	r := newRestoreRig(t, tc.existing...)
	var armed, failed atomic.Bool
	r.api.childrenFn = func(_ context.Context, parent string) ([]Node, error) {
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		if armed.Load() && parent == r.srv.dir && failed.CompareAndSwap(false, true) {
			return nil, &client.APIError{Status: 503}
		}
		return append([]Node(nil), r.api.children[parent]...), nil
	}
	r.beforeAnswer = func() { armed.Store(true) }
	r.renameThenAnswer(t, tc)
	r.settle(t, r.f)
	r.srv.wantState(t, tc.want)
	r.wantNoRecords(t)
	if !failed.Load() {
		t.Fatal("the list never failed")
	}
}

// A move the server answers with an error that a retry may fix (500, or 401 while the token is not working) is tried
// again by the existing loop, the record stays meanwhile, and the file lands under its new name.
func TestMoveAnsweredWithRetryableStatusLands(t *testing.T) {
	for _, status := range []int{500, 401} {
		for _, tc := range renameCases() {
			t.Run(fmt.Sprintf("%d/%s", status, tc.name), func(t *testing.T) {
				r := newRestoreRig(t, tc.existing...)
				var keptAtRetry atomic.Bool
				h := &moveHook{}
				h.before = func(_ context.Context, n int) error {
					switch n {
					case 1:
						return &client.APIError{Status: status}
					case 2:
						keptAtRetry.Store(len(r.records(t)) == 1)
					}
					return nil
				}
				r.hookMoves(h)
				r.renameThenAnswer(t, tc)
				r.settle(t, r.f)
				r.srv.wantState(t, tc.want)
				r.wantNoRecords(t)
				if got := h.calls.Load(); got != 2 {
					t.Fatalf("moves tried = %d, want 2", got)
				}
				if !keptAtRetry.Load() {
					t.Fatal("the record was not kept between the failed move and its retry")
				}
			})
		}
	}
}

// A move the server refuses with a 400: one note, the spool ends, no move is tried again (not in later backoff periods,
// not after a remount), and the file stays under its old name.
func TestMoveRefusedWith400IsNotedAndNotRetried(t *testing.T) {
	r := newRestoreRig(t)
	h := &moveHook{before: func(context.Context, int) error { return &client.APIError{Status: 400} }}
	r.hookMoves(h)
	r.renameThenAnswer(t, renameCases()[0])
	r.settle(t, r.f)
	r.srv.wantState(t, "a.tmp=abc")
	r.wantNoRecords(t)
	time.Sleep(300 * time.Millisecond) // the fake clock sleeps instantly: a retry loop would try again many times
	r.stop(t, false, nil)
	r.settle(t, r.remount(t))
	if got := h.calls.Load(); got != 1 {
		t.Fatalf("moves tried = %d, want only the first", got)
	}
	if got := strings.Count(notesOf(&r.notes), "could not be renamed on the server"); got != 1 {
		t.Fatalf("notes = %q, want one rename failure", notesOf(&r.notes))
	}
}
