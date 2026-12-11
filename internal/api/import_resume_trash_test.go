// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// refusalOf reads the error code and the details of an error answer.
func refusalOf(t *testing.T, body []byte) (string, map[string]any) {
	t.Helper()
	var out struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("error body: %v: %s", err, body)
	}
	return out.Error.Code, out.Error.Details
}

// TestResumeIntoATrashedTargetKeepsItPaused: a target directory in the trash is not lost rights. The resume is refused
// with 409 and the reason target_in_trash, the import stays paused, and no notice is written. Restoring the directory lets
// the resume go on.
func TestResumeIntoATrashedTargetKeepsItPaused(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	dir := mkdirIn(t, fx, fx.folder, "", "Target")
	imp := startIntoDir(t, fx, fx.folder, dir.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	if rec := call(t, fx.s, "DELETE", "/api/v1/nodes/"+dir.ID, fx.key, nil); rec.Code/100 != 2 {
		t.Fatalf("trash the target: status %d: %s", rec.Code, rec.Body.String())
	}

	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil)
	wantStatus(t, rec, http.StatusConflict)
	if code, details := refusalOf(t, rec.Body.Bytes()); code != "conflict" || details["reason"] != "target_in_trash" {
		t.Fatalf("refusal = %q %v, want conflict with reason target_in_trash", code, details)
	}
	if state := fx.get(t, imp.ID).State; state != store.ImportPaused {
		t.Fatalf("state = %q after a refused resume, want paused", state)
	}
	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 0 {
		t.Fatalf("notice rows = %v after a refused resume, want none", rows)
	}

	if rec := call(t, fx.s, "POST", "/api/v1/nodes/"+dir.ID+"/restore", fx.key, nil); rec.Code/100 != 2 {
		t.Fatalf("restore the target: status %d: %s", rec.Code, rec.Body.String())
	}
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusOK)
	if state := fx.get(t, imp.ID).State; state == store.ImportPaused {
		t.Fatalf("state is still paused after the resume of a restored target")
	}
}

// TestPausedImportWithATrashedTargetExpires: an import left paused while its target stays in the trash expires as any
// paused import does, and its starter is told it was stopped, with the reason expired. The notice is hidden while the
// target is in the trash and shows after a restore.
func TestPausedImportWithATrashedTargetExpires(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	dir := mkdirIn(t, fx, fx.folder, "", "Target")
	imp := startIntoDir(t, fx, fx.folder, dir.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	if rec := call(t, fx.s, "DELETE", "/api/v1/nodes/"+dir.ID, fx.key, nil); rec.Code/100 != 2 {
		t.Fatalf("trash the target: status %d", rec.Code)
	}
	if n, err := fx.s.store.ExpirePausedImports(context.Background(), time.Now().Add(time.Hour), 10); err != nil || n != 1 {
		t.Fatalf("expire: %d, %v; want 1", n, err)
	}
	if err := fx.runJob(t); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	// The notice is written. A notice names its target node, so the bell shows it only while the starter reaches that
	// node: a target in the trash hides it, and it shows again when the target is restored.
	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 1 || rows[0] != store.NotifyImportStopped {
		t.Fatalf("notice rows = %v, want one import_stopped", rows)
	}
	if inbox := importInbox(t, fx, fx.sess); len(inbox) != 0 {
		t.Fatalf("inbox = %+v while the target is in the trash, want none", inbox)
	}
	before := len(importMails(fx))
	importPass(t, fx, later())
	if len(importMails(fx)) != before {
		t.Fatalf("a notice whose target is in the trash was mailed: %+v", importMails(fx)[before:])
	}
	if rec := call(t, fx.s, "POST", "/api/v1/nodes/"+dir.ID+"/restore", fx.key, nil); rec.Code/100 != 2 {
		t.Fatalf("restore the target: status %d", rec.Code)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportStopped || inbox[0].Reason != "expired" {
		t.Fatalf("inbox = %+v after the restore, want one stopped notice with reason expired", inbox)
	}
	// The mail row was skipped while the target was trashed: a restore shows the notice again but does not bring the
	// skipped mail back.
	if sent := importPass(t, fx, later()); sent != 0 {
		t.Fatalf("mails sent = %d after the restore, want none for a row skipped while trashed", sent)
	}
}
