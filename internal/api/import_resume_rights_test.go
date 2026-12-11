// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// startInto asks for an import of an upload into folder, as the starter, and returns it, queued.
func startInto(t *testing.T, fx *importFixture, folder, upl string) importJSON {
	t.Helper()
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", map[string]any{"source": "archive",
		"upload": upl, "folder": folder, "on_conflict": "rename"})
	wantStatus(t, rec, http.StatusAccepted)
	return decode[importJSON](t, rec)
}

// startIntoDir asks for an import of an upload into the directory dir, as the starter, and returns it, queued.
func startIntoDir(t *testing.T, fx *importFixture, folder, dir, upl string) importJSON {
	t.Helper()
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", map[string]any{"source": "archive",
		"upload": upl, "folder": folder, "parent": dir, "on_conflict": "rename"})
	wantStatus(t, rec, http.StatusAccepted)
	return decode[importJSON](t, rec)
}

// putGrant gives usr a role on a folder, as the owner does.
func putGrant(t *testing.T, fx *importFixture, folder, usr, role string) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+folder+"/grants/"+usr, fx.key,
		map[string]any{"level": role}), http.StatusOK)
}

// revokeGrant removes usr's grant on a folder, as the owner does.
func revokeGrant(t *testing.T, fx *importFixture, folder, usr string) {
	t.Helper()
	rec := call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+folder+"/grants/"+usr, fx.key, nil)
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: status %d", rec.Code)
	}
}

// countAudit counts the audit entries of one action.
func countAudit(t *testing.T, fx *importFixture, action string) int {
	t.Helper()
	n := 0
	for _, a := range fx.auditActions(t) {
		if a == action {
			n++
		}
	}
	return n
}

// lostIntoTrash starts a paused import into a directory of a team folder, as the starter, then trashes the directory as
// the owner. It returns the import, the directory and the folder; the caller changes the starter's rights next.
func lostIntoTrash(t *testing.T, fx *importFixture) (importJSON, nodeJSON, string) {
	t.Helper()
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	dir := mkdirIn(t, fx, team.ID, "", "Target")
	imp := startIntoDir(t, fx, team.ID, dir.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	if rec := call(t, fx.s, "DELETE", "/api/v1/nodes/"+dir.ID, fx.key, nil); rec.Code/100 != 2 {
		t.Fatalf("trash the target: status %d: %s", rec.Code, rec.Body.String())
	}
	return imp, dir, team.ID
}

// endedRefused checks that the import ended once, as refused: failed with the forbidden code, one import_failed notice,
// and one import.finish audit entry; and that a second resume is a conflict.
func endedRefused(t *testing.T, fx *importFixture, imp importJSON) {
	t.Helper()
	got := fx.get(t, imp.ID)
	if got.State != store.ImportFailed || got.ErrorCode != "forbidden" {
		t.Fatalf("import = state %q code %q, want failed with forbidden", got.State, got.ErrorCode)
	}
	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 1 || rows[0] != store.NotifyImportFailed {
		t.Fatalf("notice rows = %v, want one import_failed", rows)
	}
	if n := countAudit(t, fx, "import.finish"); n != 1 {
		t.Fatalf("import.finish entries = %d, want one", n)
	}
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second resume: status %d, want 409", rec.Code)
	}
}

// TestResumeRefusedForLostRightsEndsTheImport: a paused import whose starter lost the rights to the folder fails at its
// resume, and that end is written like any other: one import_failed notice with the refusal's reason, and the
// import.finish audit entry. The notice shows again, and is mailed, once the starter has the rights back.
func TestResumeRefusedForLostRightsEndsTheImport(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	imp := startInto(t, fx, team.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	revokeGrant(t, fx, team.ID, fx.user.ID)
	// The grant is gone, so the node is not_found to the starter: that answer is pinned, not a range.
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusNotFound)

	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 1 || rows[0] != store.NotifyImportFailed {
		t.Fatalf("notice rows = %v, want one import_failed", rows)
	}
	if !slices.Contains(fx.auditActions(t), "import.finish") {
		t.Fatalf("audit actions %v lack import.finish", fx.auditActions(t))
	}
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportFailed || inbox[0].Reason != "refused" {
		t.Fatalf("inbox = %+v, want the failure with reason refused once the rights are back", inbox)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	if msgs := importMails(fx)[before:]; len(msgs) != 1 || !strings.Contains(msgs[0].Body, "no longer have the rights") {
		t.Fatalf("mails = %+v, want the refusal sentence", msgs)
	}
}

// TestResumeRefusedForDowngradedRightsEndsTheImport: the starter still reaches the team folder, but at read, below the
// editor role an import needs. The resume is refused with 403, and the end is written as in the test above.
func TestResumeRefusedForDowngradedRightsEndsTheImport(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	imp := startInto(t, fx, team.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	putGrant(t, fx, team.ID, fx.user.ID, "read")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusForbidden)

	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 1 || rows[0] != store.NotifyImportFailed {
		t.Fatalf("notice rows = %v, want one import_failed", rows)
	}
	if !slices.Contains(fx.auditActions(t), "import.finish") {
		t.Fatalf("audit actions %v lack import.finish", fx.auditActions(t))
	}
}

// TestResumeRefusedForLostRightsIntoATrashedTargetEndsOnce: the starter's grant was removed, and the target is in the
// trash. The rights are checked first, so the import ends once as refused, and no trash state is told.
func TestResumeRefusedForLostRightsIntoATrashedTargetEndsOnce(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp, _, team := lostIntoTrash(t, fx)
	revokeGrant(t, fx, team, fx.user.ID)
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusNotFound)
	endedRefused(t, fx, imp)
}

// TestResumeRefusedForDowngradedRightsIntoATrashedTargetEndsOnce: the starter was downgraded to read, and the target is
// in the trash. The role is checked first, so the import ends once as refused.
func TestResumeRefusedForDowngradedRightsIntoATrashedTargetEndsOnce(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp, _, team := lostIntoTrash(t, fx)
	putGrant(t, fx, team, fx.user.ID, "read")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusForbidden)
	endedRefused(t, fx, imp)
}

// TestExpiredPausedImportNotifiesStoppedWithItsReason: an import paused past its expiry is ended by the system. Its
// starter is told once that it was stopped, with the reason expired. The starter's own cancel stays silent.
func TestExpiredPausedImportNotifiesStoppedWithItsReason(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	n, err := fx.s.store.ExpirePausedImports(context.Background(), time.Now().Add(time.Hour), 10)
	if err != nil || n != 1 {
		t.Fatalf("expire: %d, %v; want 1", n, err)
	}
	if err := fx.runJob(t); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportStopped || inbox[0].Reason != "expired" {
		t.Fatalf("inbox = %+v, want one stopped notice with reason expired", inbox)
	}
	if inbox[0].ActorGone || inbox[0].ActorName != "" {
		t.Fatalf("expired notice = %+v, want no actor", inbox[0])
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	if msgs := importMails(fx)[before:]; len(msgs) != 1 || !strings.Contains(msgs[0].Body, "stayed paused too long") {
		t.Fatalf("mails = %+v, want the expiry sentence", msgs)
	}
}

// TestStarterDisabledAfterTheEndGetsNoMail: a starter who is disabled after the import ended, and before its mail is
// sent, gets no mail. The notice is kept; the mail is not sent.
func TestStarterDisabledAfterTheEndGetsNoMail(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	updateRow(t, fx, `UPDATE users SET status = 'disabled' WHERE id = ?`, fx.user.ID)
	before := len(importMails(fx))
	importPass(t, fx, later())
	for _, m := range importMails(fx)[before:] {
		if m.To == fx.user.Email {
			t.Fatalf("a starter disabled before the send was mailed: %+v", m)
		}
	}
}

// TestAnotherPersonsNoticeIsNotMailed: a notice that names another person is not mailed to them, even when they reach the
// import's folder. The identity check at the send is the guard.
func TestAnotherPersonsNoticeIsNotMailed(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	putGrant(t, fx, team.ID, bob.ID, "write")
	imp := startInto(t, fx, team.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		node, err := tx.ImportTargetNode(ctx, fx.acc.ID, team.ID, "")
		if err != nil {
			return err
		}
		_, err = tx.InsertImportNotification(ctx, store.NewImportNotification{ID: "ntf_bobsnotice1", AccountID: fx.acc.ID,
			UserID: bob.ID, Kind: store.NotifyImportDone, NodeID: node, ImportID: imp.ID, At: store.Now()}, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := len(importMails(fx))
	importPass(t, fx, later())
	for _, m := range importMails(fx)[before:] {
		if m.To == bob.Email {
			t.Fatalf("another person's notice was mailed to them: %+v", m)
		}
	}
}

// TestStarterWhoLostReachGetsNoMail: a starter who no longer reaches the import's folder when the mail is sent gets no
// mail; the notice stays in the store until the reach comes back.
func TestStarterWhoLostReachGetsNoMail(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	putGrant(t, fx, team.ID, fx.user.ID, "write")
	startInto(t, fx, team.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	revokeGrant(t, fx, team.ID, fx.user.ID)
	before := len(importMails(fx))
	importPass(t, fx, later())
	for _, m := range importMails(fx)[before:] {
		if m.To == fx.user.Email {
			t.Fatalf("a starter who lost the folder was mailed: %+v", m)
		}
	}
}
