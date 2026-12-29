// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// An upload undo covers one race: the last piece of an upload has been written in full, the server therefore completes
// the upload whatever the mount does, and the file was deleted or replaced locally before its answer came. The mount
// waits for that answer first (settleLastPiece); when the wait runs out it drops the spool anyway and writes an undo
// record next to the spool records: "move the node this upload made to the Trash, if it completed". The record lives
// in the spool directory, so a mount that stops with an undo pending runs it again at the next mount (initSpool);
// until then nothing runs, and the file stays on the server. While the mount is up the undo keeps asking: fast at
// first (backoff 2 s to 20 s for undoCapMax), then every undoSlowEvery, until the upload is settled. It must not stop
// after the fast phase: the server keeps a completed upload's answer only until the upload's deadline, a mount stays
// up for days, and the last piece is given up on exactly when the network is slow, so the fast phase tends to fall in
// the same outage. The loop ends by itself: an open upload is swept at its deadline and then answers ErrGone. The undo
// names the node by the ID and ETag of the upload's own completed answer, never by name, and uses the same DeleteNode a
// normal unlink uses (the Trash, so the file can be restored). A node someone else changed since then has another
// ETag: the server answers 412, the file stays and a note says so.

const (
	undoExt = ".undo"
	// undoCapMax bounds the fast phase of an undo; after it the undo asks every undoSlowEvery until it is settled or
	// the mount stops (the record stays then, and the next mount resumes it).
	undoCapMax     = 2 * time.Minute
	undoSlowEvery  = 5 * time.Minute
	undoBackoffMin = 2 * time.Second
	undoBackoffMax = 20 * time.Second
)

type undoRecord struct {
	UploadID string `json:"upload_id"`
}

func (f *FS) undoPath(uploadID string) string { return filepath.Join(f.spoolDir, uploadID+undoExt) }

// saveUndo writes the undo record the way a spool record is written: a private temporary file, synced, renamed into
// place, and the directory synced.
func (f *FS) saveUndo(uploadID string) error {
	b, err := json.Marshal(undoRecord{UploadID: uploadID})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.spoolDir, ".record-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err = tmp.Write(b); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, f.undoPath(uploadID)); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(f.spoolDir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (f *FS) removeUndo(uploadID string) { _ = os.Remove(f.undoPath(uploadID)) }

// restoreUndos returns the upload IDs of the undo records in entries. A record that does not parse, or whose name and
// content disagree, is ignored.
func (f *FS) restoreUndos(entries []os.DirEntry) []string {
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), undoExt) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(f.spoolDir, e.Name()))
		if err != nil {
			continue
		}
		var rec undoRecord
		if json.Unmarshal(b, &rec) != nil || !id.Valid("upl", rec.UploadID) || rec.UploadID+undoExt != e.Name() {
			continue
		}
		out = append(out, rec.UploadID)
	}
	return out
}

// startUndo runs the undo of uploadID in the background, once at a time per upload.
// restored is true for an undo found at mount start.
func (f *FS) startUndo(uploadID string, restored bool) {
	f.mu.Lock()
	if f.ctx.Err() != nil || f.undos[uploadID] {
		f.mu.Unlock()
		return
	}
	if f.undos == nil {
		f.undos = map[string]bool{}
	}
	f.undos[uploadID] = true
	f.wg.Add(1)
	f.mu.Unlock()
	go f.runUndo(uploadID, restored)
}

type undoResult int

const (
	undoDone  undoResult = iota // nothing left to do: the record goes
	undoRetry                   // the upload is still open, or the server did not answer: ask again
	undoKeep                    // not allowed for now: keep the record, run it again at the next mount
)

// runUndo asks the server about the upload until it is settled or the mount stops: fast for undoCapMax, then every
// undoSlowEvery. It holds no lock across a network call.
func (f *FS) runUndo(uploadID string, restored bool) {
	defer f.wg.Done()
	defer func() {
		f.mu.Lock()
		delete(f.undos, uploadID)
		f.mu.Unlock()
	}()
	limit, wait, slow := f.undoCap, f.undoWait, f.undoSlow
	if limit <= 0 {
		limit = undoCapMax
	}
	if wait <= 0 {
		wait = undoBackoffMin
	}
	if slow <= 0 {
		slow = undoSlowEvery
	}
	deadline := time.Now().Add(limit)
	for {
		res, answered := f.undoOnce(uploadID, restored)
		if answered {
			restored = false // the note belongs to the first real answer, not to a network error
		}
		if res == undoDone {
			f.removeUndo(uploadID)
		}
		if res != undoRetry {
			return
		}
		if time.Now().Add(wait).After(deadline) {
			wait = slow
		}
		timer := time.NewTimer(wait)
		select {
		case <-f.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if wait != slow {
			wait = min(wait*2, undoBackoffMax)
		}
	}
}

// undoOnce asks once. firstRestored marks the first answer of an undo found at mount start. The bool reports whether
// the server answered CheckUpload at all; a network error is no answer.
func (f *FS) undoOnce(uploadID string, firstRestored bool) (undoResult, bool) {
	ctx, cancel := context.WithTimeout(f.ctx, f.o.MetaTimeout)
	defer cancel()
	st, err := f.api.CheckUpload(ctx, uploadID)
	answered := err == nil || errors.Is(err, ErrGone) || errors.Is(err, ErrNotFound) || undoDenied(err)
	switch {
	case errors.Is(err, ErrGone), errors.Is(err, ErrNotFound):
		if firstRestored {
			// The server may have swept the answer while the mount was down, and the deleted file stayed.
			f.noteEvent("a file deleted before the mount stopped may still be on the server")
		}
		return undoDone, answered // expired, deleted or never finished: the server holds nothing of it
	case undoDenied(err):
		return undoKeep, answered
	case err != nil:
		return undoRetry, answered
	case !st.Completed:
		return undoRetry, answered
	case st.NodeID == "" || st.ETag == "":
		// The answer names no file this caller may delete (or, from an older server, no version of it to delete by):
		// say so, never drop it silently and never delete without a version.
		f.noteEvent("a deleted file may still be on the server and could not be removed")
		return undoDone, answered
	}
	err = f.api.DeleteNode(ctx, st.NodeID, st.ETag)
	switch {
	case err == nil, errors.Is(err, ErrNotFound):
		return undoDone, answered
	case errors.Is(err, ErrPrecondition):
		f.noteEvent("a file was kept: it changed after you deleted it")
		return undoDone, answered
	case undoDenied(err):
		return undoKeep, answered
	}
	return undoRetry, answered
}

// undoDenied reports an answer that says the sign-in or its rights are not enough now.
func undoDenied(err error) bool {
	return errors.Is(err, ErrForbidden) || usageUnauthorized(err)
}
