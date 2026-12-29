// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// importInbox lists the notifications of sess, as the list route answers them.
func importInbox(t *testing.T, fx *importFixture, sess testSession) []notifyJSON {
	t.Helper()
	rec := callSession(t, fx.s, sess, "GET", "/api/v1/notifications", nil)
	wantStatus(t, rec, http.StatusOK)
	return decode[listResponse[notifyJSON]](t, rec).Items
}

// importMails is every mail the test server has sent.
func importMails(fx *importFixture) []mail.Message {
	return fx.s.mailer.(*mail.Recorder).Messages()
}

// importPass runs one pass of the mail worker at at, and returns how many mails went.
func importPass(t *testing.T, fx *importFixture, at time.Time) int {
	t.Helper()
	return fx.s.sendNotifications(context.Background(), at)
}

// updateRow runs one statement on the test database. The tests use it to set a user's state, which no route here sets.
func updateRow(t *testing.T, fx *importFixture, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// setImportCancelledBy records who cancelled an import, as the end of a cancel by someone else would find it.
func setImportCancelledBy(t *testing.T, fx *importFixture, impID, who string) {
	t.Helper()
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		im, err := tx.Import(ctx, impID)
		if err != nil {
			return err
		}
		im.CancelledBy = who
		return tx.SaveImport(ctx, im, store.Now())
	}); err != nil {
		t.Fatal(err)
	}
}

// importNoticeRows reads the kinds of the notice rows an import has, as the store holds them (hidden rows included).
func importNoticeRows(t *testing.T, fx *importFixture, impID string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(context.Background(), `SELECT kind FROM import_notifications WHERE import_id = ? ORDER BY kind`, impID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

// later is a time after every import end the test writes, so the worker's pass reaches its rows.
func later() time.Time {
	return time.Now().Add(time.Minute)
}

// TestImportDoneNotifiesTheStarterAndMailsIt: a finished import makes one notice for the person who started it, with the
// archive's name, the folder, the counts; the mail goes once, in their language, with the link to the import's report.
func TestImportDoneNotifiesTheStarterAndMailsIt(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 {
		t.Fatalf("inbox = %+v, want one notice", inbox)
	}
	n := inbox[0]
	if n.Kind != store.NotifyImportDone || n.ImportID != imp.ID || n.ItemName != "photos.zip" || n.FolderName == "" ||
		n.Files != 2 || n.Dirs != 1 || n.Skipped != 0 || n.Reason != "" || n.NodeID == "" {
		t.Fatalf("notice = %+v", n)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || msgs[0].To != fx.user.Email {
		t.Fatalf("mails = %+v, want one to the starter", msgs)
	}
	if !strings.Contains(mail.UnlinkableName(msgs[0].Subject), "photos.zip") || !strings.Contains(msgs[0].Body, "2 files and 1 folder.") ||
		!strings.Contains(msgs[0].Body, "/imports/"+imp.ID) {
		t.Fatalf("mail = %+v, want the name, the counts and the report link", msgs[0])
	}
	if strings.Contains(msgs[0].Body, "photos/a.jpg") || strings.Contains(withoutIDs(msgs[0].Body), "AAA") {
		t.Fatalf("mail carries the names of the archive's entries: %q", msgs[0].Body)
	}
}

// TestImportFailedNotifiesWithItsReason: an import the server fails for a full quota is noticed as failed, with the
// reason key of the quota, and the mail says the quota is full.
func TestImportFailedNotifiesWithItsReason(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	fx.s.importFault = func(stage string) error {
		if stage == "stage" {
			return apierr.New(apierr.QuotaExceeded, "the quota is full")
		}
		return nil
	}
	_ = fx.runJob(t)
	fx.s.importFault = nil
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportFailed || inbox[0].ImportID != imp.ID || inbox[0].Reason != "quota" {
		t.Fatalf("inbox = %+v, want one failed notice for the quota", inbox)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "The quota is full") || !strings.Contains(msgs[0].Subject, "failed") {
		t.Fatalf("mails = %+v, want the failure with the quota sentence", msgs)
	}
}

// TestCancelByTheStarterMakesNoNotice: a cancel by the person who started the import is their own doing, and tells them
// nothing, in the list or by mail.
func TestCancelByTheStarterMakesNoNotice(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/cancel", nil), http.StatusOK)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if inbox := importInbox(t, fx, fx.sess); len(inbox) != 0 {
		t.Fatalf("inbox = %+v, want none", inbox)
	}
	before := len(importMails(fx))
	importPass(t, fx, later())
	if len(importMails(fx)) != before {
		t.Fatalf("a cancel by the starter sent mail: %+v", importMails(fx)[before:])
	}
}

// TestCancelBySomeoneElseMakesAStoppedNotice: a cancel by another person tells the starter that it was stopped, in the
// list and by mail, once, and the notice names the canceller.
func TestCancelBySomeoneElseMakesAStoppedNotice(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	updateRow(t, fx, `UPDATE users SET display_name = 'Bob' WHERE id = ?`, bob.ID)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/cancel", nil), http.StatusOK)
	setImportCancelledBy(t, fx, imp.ID, bob.ID)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportStopped || inbox[0].ImportID != imp.ID {
		t.Fatalf("inbox = %+v, want one stopped notice", inbox)
	}
	if inbox[0].ActorGone || inbox[0].ActorName == "" {
		t.Fatalf("stopped notice = %+v, want the canceller's name", inbox[0])
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	if msgs := importMails(fx)[before:]; len(msgs) != 1 || !strings.Contains(msgs[0].Body, "was stopped. What the import had written") {
		t.Fatalf("mails = %+v, want the stopped mail", msgs)
	}
}

// TestEndWrittenTwiceMakesOneNotice: the end of an import written again, as a retried turn would write it, adds no second
// notice and no second mail.
func TestEndWrittenTwiceMakesOneNotice(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
			im, err := tx.Import(ctx, imp.ID)
			if err != nil {
				return err
			}
			p, err := importPrincipal(im)
			if err != nil {
				return err
			}
			return fx.s.importEnd(ctx, tx, p, im, "done", "", store.Now())
		}); err != nil {
			t.Fatalf("end %d: %v", i, err)
		}
	}
	if inbox := importInbox(t, fx, fx.sess); len(inbox) != 1 {
		t.Fatalf("inbox = %+v, want one notice after two ends", inbox)
	}
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	if sent := importPass(t, fx, later().Add(2*time.Hour)); sent != 0 {
		t.Fatalf("a later pass sent %d more mails for the same import", sent)
	}
}

// TestDisabledStarterGetsNoNotice: a starter who is disabled before the import ends is told nothing.
func TestDisabledStarterGetsNoNotice(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	updateRow(t, fx, `UPDATE users SET status = 'disabled' WHERE id = ?`, fx.user.ID)
	_ = fx.runJob(t)
	got, err := fx.s.store.Import(context.Background(), imp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.ImportDone && got.State != store.ImportFailed {
		t.Fatalf("the import is %s, want it ended", got.State)
	}
	before := len(importMails(fx))
	importPass(t, fx, later())
	if len(importMails(fx)) != before {
		t.Fatalf("a disabled starter was mailed: %+v", importMails(fx)[before:])
	}
	if rows := importNoticeRows(t, fx, imp.ID); len(rows) != 0 {
		t.Fatalf("a disabled starter has %v", rows)
	}
}

// TestAnotherMemberGetsNothing: a member of the account who did not start the import is told nothing about it, in the
// list or by mail.
func TestAnotherMemberGetsNothing(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, bobSess := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	if inbox := importInbox(t, fx, bobSess); len(inbox) != 0 {
		t.Fatalf("another member's inbox = %+v, want none", inbox)
	}
	importPass(t, fx, later())
	for _, m := range importMails(fx) {
		if m.To == bob.Email {
			t.Fatalf("another member was mailed: %+v", m)
		}
	}
}

// TestImportMailIsInTheStartersLanguage: the mail is written in the language of the person who started the import.
func TestImportMailIsInTheStartersLanguage(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	updateRow(t, fx, `UPDATE users SET locale = 'he' WHERE id = ?`, fx.user.ID)
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || !strings.Contains(msgs[0].Subject, "הייבוא") {
		t.Fatalf("mails = %+v, want the Hebrew subject", msgs)
	}
}

// TestImportNoticeWithCommentsOffStillShows: the account's comments switch hides the comment notices; an import notice is
// not a comment, and it stays in the list and is mailed.
func TestImportNoticeWithCommentsOffStillShows(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SetCommentsOn(context.Background(), fx.acc.ID, false, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	if inbox := importInbox(t, fx, fx.sess); len(inbox) != 1 {
		t.Fatalf("inbox = %+v, want the import notice", inbox)
	}
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
}

// TestImportMailsShareTheHourlyBudget: two imports that end in one hour are mailed one at a time: the second waits for the
// hour, as any second mail of the user does.
func TestImportMailsShareTheHourlyBudget(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run one: %v", err)
	}
	fx.startOK(t, fx.archive(t, "two.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run two: %v", err)
	}
	at := later()
	if sent := importPass(t, fx, at); sent != 1 {
		t.Fatalf("first pass sent %d, want 1", sent)
	}
	if sent := importPass(t, fx, at.Add(10*time.Minute)); sent != 0 {
		t.Fatalf("a pass in the same hour sent %d, want none", sent)
	}
	if sent := importPass(t, fx, at.Add(61*time.Minute)); sent != 1 {
		t.Fatalf("a pass after the hour sent %d, want 1", sent)
	}
}

// TestImportNoticeWithoutMailerQueuesNoMail: with no mail configured the notice is still written and no mail row is made.
func TestImportNoticeWithoutMailerQueuesNoMail(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	fx.s.mailer = nil
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	if inbox := importInbox(t, fx, fx.sess); len(inbox) != 1 {
		t.Fatalf("inbox = %+v, want the notice", inbox)
	}
	if sent := importPass(t, fx, later()); sent != 0 {
		t.Fatalf("sent %d with no mailer", sent)
	}
}

// TestImportWithoutArchiveNameIsMailedWithAFallback: an import that was running at the upgrade has no archive name. Its
// mail names the archive by a word of its own, and the subject reads as a sentence.
func TestImportWithoutArchiveNameIsMailedWithAFallback(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	updateRow(t, fx, `UPDATE import_jobs SET archive_name = '' WHERE id = ?`, imp.ID)
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || strings.Contains(msgs[0].Subject, "of  ") || !strings.Contains(msgs[0].Subject, "an archive") {
		t.Fatalf("mail = %+v, want the subject with the archive fallback", msgs)
	}
}

// TestMixedCommentAndImportRowsMakeOneDigest: a user with pending comment rows and a pending import row is mailed once in
// one pass, the comments as one digest; the import row waits for the next hour under the same budget.
func TestMixedCommentAndImportRowsMakeOneDigest(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	ctx := context.Background()
	at := time.Now().Add(-time.Minute)
	root, err := fx.s.store.RootNode(ctx, fx.acc.ID, fx.folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for _, c := range []string{"cmt_mix1", "cmt_mix2"} {
			if err := tx.InsertComment(ctx, &store.Comment{ID: c, AccountID: fx.acc.ID, NodeID: root.ID, AuthorID: bob.ID,
				Body: "hi", CreatedAt: at}); err != nil {
				return err
			}
		}
		return tx.InsertNotifications(ctx, []store.NewNotification{
			{ID: "ntf_mix1", AccountID: fx.acc.ID, UserID: fx.user.ID, Kind: store.NotifyMention, NodeID: root.ID,
				CommentID: "cmt_mix1", ActorID: bob.ID, At: at},
			{ID: "ntf_mix2", AccountID: fx.acc.ID, UserID: fx.user.ID, Kind: store.NotifyReply, NodeID: root.ID,
				CommentID: "cmt_mix2", ActorID: bob.ID, At: at},
		}, true)
	}); err != nil {
		t.Fatal(err)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want one digest", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || !strings.Contains(msgs[0].Subject, "mentions and replies") {
		t.Fatalf("mails = %+v, want one digest for the comments", msgs)
	}
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var pending int
	if err := db.QueryRow(`SELECT COUNT(*) FROM import_notify_outbox WHERE state = 'pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending import rows = %d, want the import row waiting for the next hour", pending)
	}
}

// TestImportNoticeNamesTheTargetNotTheSpace: a starter whose only access is an editor grant on a directory inside a team
// space sees that directory's name in the notice and its mail, never the space's name above the reader's reach.
func TestImportNoticeNamesTheTargetNotTheSpace(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	space := newFolder(t, fx.s, fx.key, fx.acc.ID, "Space Only")
	dir := mkdirIn(t, fx, space.ID, "", "Inner")
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+dir.ID+"/permissions/"+fx.user.ID, fx.key,
		map[string]any{"role": "editor", "notify": false}), http.StatusOK)
	imp := startIntoDir(t, fx, space.ID, dir.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].ImportID != imp.ID || inbox[0].FolderName != "Inner" {
		t.Fatalf("inbox = %+v, want one notice naming the target directory Inner", inbox)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 {
		t.Fatalf("mails = %+v, want one", msgs)
	}
	if !strings.Contains(msgs[0].Body, "Inner") {
		t.Fatalf("mail = %q, want the target directory's name", msgs[0].Body)
	}
	for _, text := range []string{msgs[0].Subject, msgs[0].Body} {
		if strings.Contains(text, "Space Only") {
			t.Fatalf("the mail names the space above the reader's reach: %q", text)
		}
	}
}

// TestImportNoticeAtTheSpaceRootNamesTheSpace: an import at a team space's root names the space, which is its target.
func TestImportNoticeAtTheSpaceRootNamesTheSpace(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	space := newFolder(t, fx.s, fx.key, fx.acc.ID, "Space Root")
	putGrant(t, fx, space.ID, fx.user.ID, "write")
	imp := startInto(t, fx, space.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].ImportID != imp.ID || inbox[0].FolderName != "Space Root" {
		t.Fatalf("inbox = %+v, want one notice naming the space root", inbox)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, later()); sent != 1 {
		t.Fatalf("mails sent = %d, want 1", sent)
	}
	if msgs := importMails(fx)[before:]; len(msgs) != 1 || !strings.Contains(msgs[0].Body, "Space Root") {
		t.Fatalf("mails = %+v, want the space's name", msgs)
	}
}

// TestImportNoticeNamesTheTargetFromItsCurrentPlace: the target moved to another folder after the import, and the notice
// still names the node, read from where it is now.
func TestImportNoticeNamesTheTargetFromItsCurrentPlace(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	dir := mkdirIn(t, fx, fx.folder, "", "Before")
	imp := startIntoDir(t, fx, fx.folder, dir.ID, fx.archive(t, "photos.zip", zipArchive(t, photosZip)))
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	elsewhere := newFolder(t, fx.s, fx.key, fx.acc.ID, "Elsewhere")
	putGrant(t, fx, elsewhere.ID, fx.user.ID, "write")
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", fx.key,
		map[string]any{"folder": elsewhere.ID}), http.StatusOK)
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].ImportID != imp.ID || inbox[0].FolderName != "Before" {
		t.Fatalf("inbox = %+v, want the moved target named Before", inbox)
	}
}

// TestAStoppedNoticeWhoseCancellerWasDeletedShowsActorGone: a stopped import whose recorded canceller's user is gone shows
// actor_gone and no name; a stop that named nobody (the expiry) does not.
func TestAStoppedNoticeWhoseCancellerWasDeletedShowsActorGone(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	imp := fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/cancel", nil), http.StatusOK)
	setImportCancelledBy(t, fx, imp.ID, bob.ID)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+bob.ID+"?delete_files=true", fx.key, nil),
		http.StatusNoContent)
	inbox := importInbox(t, fx, fx.sess)
	if len(inbox) != 1 || inbox[0].Kind != store.NotifyImportStopped {
		t.Fatalf("inbox = %+v, want one stopped notice", inbox)
	}
	if !inbox[0].ActorGone || inbox[0].ActorName != "" {
		t.Fatalf("stopped notice = %+v, want actor_gone with no name", inbox[0])
	}
}

// TestAnOlderImportNoticeIsMailedBeforeNewerComments: the mail budget is spent oldest first across both kinds, so an
// import notice is not left to age out behind newer comment notices.
func TestAnOlderImportNoticeIsMailedBeforeNewerComments(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	bob, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	fx.startOK(t, fx.archive(t, "photos.zip", zipArchive(t, photosZip)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("run: %v", err)
	}
	ctx := context.Background()
	at := time.Now().Add(30 * time.Second)
	root, err := fx.s.store.RootNode(ctx, fx.acc.ID, fx.folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for _, c := range []string{"cmt_new1", "cmt_new2"} {
			if err := tx.InsertComment(ctx, &store.Comment{ID: c, AccountID: fx.acc.ID, NodeID: root.ID, AuthorID: bob.ID,
				Body: "hi", CreatedAt: at}); err != nil {
				return err
			}
		}
		return tx.InsertNotifications(ctx, []store.NewNotification{
			{ID: "ntf_new1", AccountID: fx.acc.ID, UserID: fx.user.ID, Kind: store.NotifyMention, NodeID: root.ID,
				CommentID: "cmt_new1", ActorID: bob.ID, At: at},
			{ID: "ntf_new2", AccountID: fx.acc.ID, UserID: fx.user.ID, Kind: store.NotifyReply, NodeID: root.ID,
				CommentID: "cmt_new2", ActorID: bob.ID, At: at},
		}, true)
	}); err != nil {
		t.Fatal(err)
	}
	before := len(importMails(fx))
	if sent := importPass(t, fx, time.Now().Add(2*time.Minute)); sent != 1 {
		t.Fatalf("mails sent = %d, want the older import notice", sent)
	}
	msgs := importMails(fx)[before:]
	if len(msgs) != 1 || !strings.Contains(mail.UnlinkableName(msgs[0].Subject), "photos.zip") ||
		strings.Contains(msgs[0].Subject, "mentions and replies") {
		t.Fatalf("mails = %+v, want the import notice first", msgs)
	}
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var pending int
	if err := db.QueryRow(`SELECT COUNT(*) FROM notify_outbox WHERE state = 'pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 2 {
		t.Fatalf("pending comment rows = %d, want the two newer comments waiting", pending)
	}
}
