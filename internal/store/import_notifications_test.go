// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"
)

// seedImportNotify makes an import of usr_b into fld_n with the archive photos.zip, two files, one folder and one
// skipped entry, in the given state and with the error code, on top of seedNotify.
func seedImportNotify(t *testing.T, s *Store, id, state, code string) {
	t.Helper()
	if _, err := s.w.ExecContext(context.Background(), `INSERT INTO import_jobs (id, job_id, account_id, user_id, source,
		folder_id, on_conflict, state, phase, error_code, archive_name, files, dirs, skipped, created_at, updated_at)
		VALUES (?, 'job_n', 'acc_n', 'usr_b', 'archive', 'fld_n', 'fail', ?, 'done', ?, 'photos.zip', 2, 1, 1, 1000, 1000)`,
		id, state, code); err != nil {
		t.Fatal(err)
	}
}

// importNotice is one import notification of imp for usr_b, on the node nod_n.
func importNotice(n string, imp string, kind string, at time.Time) NewImportNotification {
	return NewImportNotification{ID: "ntf_" + n, AccountID: "acc_n", UserID: "usr_b", Kind: kind, NodeID: "nod_n",
		ImportID: imp, At: at}
}

// TestImportNoticeIsWrittenOncePerKind: the first write of an import's end adds the notification and its outbox row;
// the second write of the same kind for the same import adds nothing and says so.
func TestImportNoticeIsWrittenOncePerKind(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	at := time.UnixMilli(5000)
	var first, second bool
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		if first, err = tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, at), true); err != nil {
			return err
		}
		second, err = tx.InsertImportNotification(ctx, importNotice("i2", "imp_1", NotifyImportDone, at), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !first || second {
		t.Fatalf("inserted = %v then %v, want true then false", first, second)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM import_notifications WHERE import_id = 'imp_1'`); n != 1 {
		t.Fatalf("notifications of the import = %d, want 1", n)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM import_notify_outbox WHERE notification_id = 'ntf_i1' AND state = 'pending'`); n != 1 {
		t.Fatalf("outbox rows = %d, want 1 pending", n)
	}
}

// TestImportNoticeWithoutMailQueuesNoRow: with mail off the notification is still written, and no outbox row is.
func TestImportNoticeWithoutMailQueuesNoRow(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, time.UnixMilli(5000)), false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM import_notifications WHERE import_id = 'imp_1'`); n != 1 {
		t.Fatalf("notifications = %d, want 1", n)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM import_notify_outbox WHERE notification_id = 'ntf_i1'`); n != 0 {
		t.Fatalf("outbox rows = %d, want none", n)
	}
}

// TestImportNoticeNeedsItsNode: when the target node is gone the notification is not written, and the write does not
// fail.
func TestImportNoticeNeedsItsNode(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	n := importNotice("i1", "imp_1", NotifyImportDone, time.UnixMilli(5000))
	n.NodeID = "nod_gone"
	var added bool
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		added, err = tx.InsertImportNotification(ctx, n, true)
		return err
	}); err != nil {
		t.Fatalf("the write failed: %v", err)
	}
	if added {
		t.Fatal("a notification was written for a node that is gone")
	}
}

// TestImportNoticeKindsAreSeparate: the ends of one import never share a key, and an import's failure and its stop are
// their own kinds; the unique key is on (import_id, kind), so a second kind is accepted.
func TestImportNoticeKindsAreSeparate(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "failed", "quota_exceeded")
	ctx := context.Background()
	var a, b bool
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		if a, err = tx.InsertImportNotification(ctx, importNotice("f1", "imp_1", NotifyImportFailed, time.UnixMilli(5000)), false); err != nil {
			return err
		}
		b, err = tx.InsertImportNotification(ctx, importNotice("s1", "imp_1", NotifyImportStopped, time.UnixMilli(5000)), false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !a || !b {
		t.Fatalf("inserted failed=%v stopped=%v, want both", a, b)
	}
}

// TestImportNoticesAreListedWithTheirImport: the list and the unread count carry an import notification with its
// archive, its folder, its counts and its failure code; a comment notification whose comment is a tombstone stays out,
// and an import one is not hidden by that.
func TestImportNoticesAreListedWithTheirImport(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "failed", "quota_exceeded")
	ctx := context.Background()
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertImportNotification(ctx, importNotice("f1", "imp_1", NotifyImportFailed, time.UnixMilli(5000)), false)
		if err != nil {
			return err
		}
		return tx.InsertNotifications(ctx, []NewNotification{notifyAt("1", time.UnixMilli(4000))}, false)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.ExecContext(ctx, `UPDATE comments SET deleted_at = 6000, body = '' WHERE id = 'cmt_1'`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.NotificationsPage(ctx, "acc_n", "usr_b", Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the import notice only (the mention's comment is a tombstone)", rows)
	}
	r := rows[0]
	if r.Kind != NotifyImportFailed || r.ImportID != "imp_1" || r.Archive != "photos.zip" || r.FolderID != "fld_n" ||
		r.ErrorCode != "quota_exceeded" || r.Files != 2 || r.Dirs != 1 || r.Skipped != 1 || r.NodeID != "nod_n" {
		t.Fatalf("row = %+v", r)
	}
	unread, err := s.UnreadNewest(ctx, "acc_n", "usr_b", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(unread) != 1 || unread[0].ImportID != "imp_1" {
		t.Fatalf("unread = %+v, want the import notice", unread)
	}
}

// TestImportNoticeIsClaimedWithItsImport: the mail claim hands the import's ID and its source to the worker, and a
// comment notice's import ID is empty and its source is the comment outbox.
func TestImportNoticeIsClaimedWithItsImport(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, time.UnixMilli(5000)), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ClaimMail(ctx, time.UnixMilli(6000), time.Minute, 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ImportID != "imp_1" || jobs[0].Kind != NotifyImportDone || jobs[0].CommentID != "" {
		t.Fatalf("claimed = %+v, want the import notice alone", jobs)
	}
	if jobs[0].Source != MailSourceImport {
		t.Fatalf("source = %q, want the import outbox", jobs[0].Source)
	}
}

// TestImportKindsAreTheirOwnTable: the import table accepts only the import kinds, and the comment table refuses them.
func TestImportKindsAreTheirOwnTable(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO import_notifications (id, account_id, user_id, kind, node_id, import_id, created_at)
			VALUES ('ntf_x1', 'acc_n', 'usr_b', 'mention', 'nod_n', 'imp_1', 1)`,
		`INSERT INTO notifications (id, account_id, user_id, kind, node_id, comment_id, created_at)
			VALUES ('ntf_x2', 'acc_n', 'usr_b', 'import_done', 'nod_n', 'cmt_n', 1)`,
	} {
		if _, err := s.w.ExecContext(ctx, q); err == nil {
			t.Fatalf("the schema accepted %s", q)
		}
	}
}

// TestMixedOutboxesShareOneClaimAndKeepTheirRows: a comment row and an import row for one user are claimed together; an
// outcome on the import row, whose outbox id is the same number as the comment row's in the other table, leaves the
// comment row alone.
func TestMixedOutboxesShareOneClaimAndKeepTheirRows(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	at := time.UnixMilli(7000)
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertNotifications(ctx, []NewNotification{notifyAt("1", at)}, true); err != nil {
			return err
		}
		_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, at), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ClaimMail(ctx, at, time.Minute, 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("claimed = %+v, want the comment and the import row", jobs)
	}
	var comment, imported *MailJob
	for i := range jobs {
		switch jobs[i].Source {
		case MailSourceComment:
			comment = &jobs[i]
		case MailSourceImport:
			imported = &jobs[i]
		}
	}
	if comment == nil || imported == nil {
		t.Fatalf("claimed = %+v, want one row of each source", jobs)
	}
	if comment.OutboxID != imported.OutboxID {
		t.Fatalf("outbox ids %d and %d do not collide; the test would not prove the source is read",
			comment.OutboxID, imported.OutboxID)
	}
	if err := s.FinishMail(ctx, NotifyOutcome{Source: MailSourceImport, OutboxID: imported.OutboxID,
		Lease: imported.Lease, State: OutboxSent, At: at}); err != nil {
		t.Fatal(err)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM import_notify_outbox WHERE state = 'sent'`); n != 1 {
		t.Fatalf("import outbox sent rows = %d, want 1", n)
	}
	if n := notifyCount(t, s, `SELECT COUNT(*) FROM notify_outbox WHERE state = 'pending'`); n != 1 {
		t.Fatalf("comment outbox pending rows = %d, want 1", n)
	}
}

// TestExpireAndPruneReachBothOutboxes: expiring old pending mail and pruning finished mail reach the import outbox as
// the comment outbox.
func TestExpireAndPruneReachBothOutboxes(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	at := time.UnixMilli(8000)
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertNotifications(ctx, []NewNotification{notifyAt("1", at)}, true); err != nil {
			return err
		}
		_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, at), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE notify_outbox SET created_at = 0`, `UPDATE import_notify_outbox SET created_at = 0`} {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.ExpireMail(ctx, at, at, 100)
	if err != nil || n != 2 {
		t.Fatalf("expire = %d, %v; want both pending rows", n, err)
	}
	for _, q := range []string{`UPDATE notify_outbox SET finished_at = 0`, `UPDATE import_notify_outbox SET finished_at = 0`} {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	n, err = s.PruneMailRows(ctx, at, 100)
	if err != nil || n != 2 {
		t.Fatalf("prune mail = %d, %v; want both finished rows", n, err)
	}
}

// TestPruneNotificationsReachesAllThreeTables: the retention sweep removes old comment, share and import
// notifications, and the import outbox row goes with its notification.
func TestPruneNotificationsReachesAllThreeTables(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	seedImportNotify(t, s, "imp_1", "done", "")
	ctx := context.Background()
	old, recent := time.UnixMilli(1000), time.UnixMilli(9000)
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertNotifications(ctx, []NewNotification{notifyAt("1", old)}, true); err != nil {
			return err
		}
		if err := tx.InsertShareNotifications(ctx, []NewShareNotification{{ID: "ntf_sh", AccountID: "acc_n",
			UserID: "usr_b", Kind: NotifyShare, NodeID: "nod_n", ActorID: "usr_a", At: old}}); err != nil {
			return err
		}
		_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, old), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneNotifications(ctx, recent, 100)
	if err != nil || n != 3 {
		t.Fatalf("prune = %d, %v; want one row from each table", n, err)
	}
	if got := notifyCount(t, s, `SELECT COUNT(*) FROM import_notifications`); got != 0 {
		t.Fatalf("import notifications left = %d, want none", got)
	}
	if got := notifyCount(t, s, `SELECT COUNT(*) FROM import_notify_outbox WHERE notification_id = 'ntf_i1'`); got != 0 {
		t.Fatalf("the outbox row of a pruned import notification was kept: %d", got)
	}
}
