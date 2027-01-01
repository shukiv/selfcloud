// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"
)

// Notifications (design section 14, slice r, decisions 43 and 171). A notification tells a user that a comment named them
// or replied to their comment, that an item was shared with them, or that someone asked for access to an item they manage.
// It holds IDs, a kind and times: no name and no text. Comment notifications (mention, reply) live in notifications and may
// be mailed through the outbox; share and access-request notifications live in share_notifications and are in-app only
// (decision 182 keeps them in a second table so decision 120's additive rule holds). The reads union the two. Each is
// written in the transaction that writes the comment, the permission or the request.

// Kinds of notification. A mention or a reply names a comment; an import kind names an import and has no comment (design
// section 14, decision 98). The import kinds are how an import ended: done, failed, or stopped by someone else.
const (
	NotifyMention       = "mention"
	NotifyReply         = "reply"
	NotifyShare         = "share"
	NotifyAccessRequest = "access_request"
	// NotifyImportDone tells the person who started an import that it finished.
	NotifyImportDone = "import_done"
	// NotifyImportFailed tells the person who started an import that the server ended it with a failure.
	NotifyImportFailed = "import_failed"
	// NotifyImportStopped tells the person who started an import that someone else cancelled it.
	NotifyImportStopped = "import_stopped"
)

// States of an outbox row.
const (
	OutboxPending = "pending"
	OutboxSent    = "sent"
	OutboxSkipped = "skipped"
	OutboxFailed  = "failed"
)

// Limits of the notification tables. Each is enforced where its rows are written, or by the sweep, and is stated in
// design section 14.
const (
	// NotifyAccountPendingLimit is how many outbox rows one account may hold waiting for mail. Over it no mail is queued
	// for that account's new notifications; the app still gets them, and other accounts are not affected.
	NotifyAccountPendingLimit = 10000
	// NotifyActorPendingLimit is one actor's share of an account's pending mail. Notices without an actor use no share.
	NotifyActorPendingLimit = NotifyAccountPendingLimit / 10
	// NotifyPendingLimit is how many outbox rows may wait for mail at once, over all accounts: a backstop only, so the
	// accounts together cannot exhaust the table. Over it a notification still reaches the app, and no mail is queued
	// for it (decision 43).
	NotifyPendingLimit = 100000
	// NotifyPerUser is how many notifications a user keeps. The oldest go when a new one passes it, in the same write.
	NotifyPerUser = 500
	// NotifyDayCap is how many mails a user may be charged in a rolling day.
	NotifyDayCap = 20
	// NotifyAccountHourCap is how many users of one account may be charged a mail in an hour.
	NotifyAccountHourCap = 200
)

// NewNotification is one notification to write, with its outbox row when mail is queued for it.
type NewNotification struct {
	ID        string
	AccountID string
	UserID    string
	Kind      string
	NodeID    string
	CommentID string
	ActorID   string // "" when the actor is unknown; the reader sees "former member" for a deleted actor
	At        time.Time
}

// NewImportNotification is one import notice to write, with its outbox row when mail is queued for it. It names no
// comment: ImportID, and the import's target NodeID, are what the reader needs.
type NewImportNotification struct {
	ID        string
	AccountID string
	UserID    string
	Kind      string
	NodeID    string
	ImportID  string
	ActorID   string // the canceller for a stopped import; "" otherwise
	At        time.Time
}

// NewShareNotification is one share or access-request notification to write. It names no comment and queues no mail;
// RequestID names the access request it is about, and is "" for a share.
type NewShareNotification struct {
	ID        string
	AccountID string
	UserID    string
	Kind      string
	NodeID    string
	RequestID string
	ActorID   string // "" when the actor is unknown; the reader sees "former member" for a deleted actor
	At        time.Time
}

// NotifyRow is a notification as its reader lists it. The comment is live; the names are not in the row. An import
// notification carries what its import says, read with the row: the archive's name, the target folder, the counts, and the
// code of a failure (ErrorCode), which the reader turns into a reason.
type NotifyRow struct {
	ID        string
	Kind      string
	NodeID    string
	ActorID   string // "" once the actor's user is deleted
	CreatedAt time.Time
	ReadAt    *time.Time
	ImportID  string // "" for a comment or share notification
	Archive   string
	FolderID  string
	ErrorCode string
	// PauseReason is why an import stopped without its starter's cancel: "expired" for a paused import the system ended.
	PauseReason string
	// CancelledBy is the import's recorded canceller, kept after that user is deleted (ActorID becomes empty then), so a
	// stopped notice can tell a recorded canceller who is gone from a stop that named nobody.
	CancelledBy string
	Files       int64
	Dirs        int64
	Skipped     int64
}

// InsertNotifications writes one account's notifications from one actor. With mail enabled it queues a pending row
// for each until a limit is reached. The remaining notifications are still written. Each user keeps at most
// NotifyPerUser notifications, the oldest removed in the same write.
func (tx *Tx) InsertNotifications(ctx context.Context, rows []NewNotification, mail bool) error {
	if len(rows) == 0 {
		return nil
	}
	// commentNotices uses the same account and comment author for every mention and reply, so read the limits once.
	room := 0
	if mail {
		var err error
		if room, err = tx.mailRoom(ctx, rows[0].AccountID, rows[0].ActorID); err != nil {
			return err
		}
	}
	for i, n := range rows {
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO notifications
			(id, account_id, user_id, kind, node_id, comment_id, actor_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			n.ID, n.AccountID, n.UserID, n.Kind, n.NodeID, n.CommentID, nullString(n.ActorID), millis(n.At)); err != nil {
			return err
		}
		if i < room {
			if _, err := tx.q.ExecContext(ctx, `INSERT INTO notify_outbox
				(account_id, user_id, notification_id, state, next_attempt_at, created_at)
				VALUES (?, ?, ?, 'pending', ?, ?)`,
				n.AccountID, n.UserID, n.ID, millis(n.At), millis(n.At)); err != nil {
				return err
			}
		}
		if err := tx.capNotifications(ctx, n.UserID); err != nil {
			return err
		}
	}
	return nil
}

// mailRoom returns how many rows this batch can queue before reaching any pending limit.
func (tx *Tx) mailRoom(ctx context.Context, accountID, actorID string) (int, error) {
	account, err := tx.countAccountPending(ctx, accountID, tx.notifyAccountPendingLimit)
	if err != nil || account >= tx.notifyAccountPendingLimit {
		return 0, err
	}
	room := tx.notifyAccountPendingLimit - account
	if actorID != "" {
		actor, err := tx.countActorPending(ctx, accountID, actorID, tx.notifyActorPendingLimit)
		if err != nil || actor >= tx.notifyActorPendingLimit {
			return 0, err
		}
		room = min(room, tx.notifyActorPendingLimit-actor)
	}
	all, err := tx.countOutboxPending(ctx, tx.notifyPendingLimit)
	if err != nil {
		return 0, err
	}
	return min(room, tx.notifyPendingLimit-all), nil
}

// InsertImportNotification writes the notification of an import's end, with its outbox row when mail is true, in the
// caller's write. It is idempotent: an import has one notification of each kind, so a second write of the same end adds
// nothing and reports false. It adds nothing either when the target node is gone (a folder or directory removed while the
// import ran), since the notification could not name it.
func (tx *Tx) InsertImportNotification(ctx context.Context, n NewImportNotification, mail bool) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `INSERT INTO import_notifications
		(id, account_id, user_id, kind, node_id, import_id, actor_id, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM nodes WHERE id = ? AND account_id = ?)
		ON CONFLICT (import_id, kind) DO NOTHING`,
		n.ID, n.AccountID, n.UserID, n.Kind, n.NodeID, n.ImportID, nullString(n.ActorID), millis(n.At),
		n.NodeID, n.AccountID)
	if err != nil {
		return false, err
	}
	added, err := res.RowsAffected()
	if err != nil || added == 0 {
		return false, err
	}
	room := 0
	if mail {
		if room, err = tx.mailRoom(ctx, n.AccountID, n.ActorID); err != nil {
			return false, err
		}
	}
	if room > 0 {
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO import_notify_outbox
			(account_id, user_id, notification_id, state, next_attempt_at, created_at)
			VALUES (?, ?, ?, 'pending', ?, ?)`,
			n.AccountID, n.UserID, n.ID, millis(n.At), millis(n.At)); err != nil {
			return false, err
		}
	}
	if err := tx.capNotifications(ctx, n.UserID); err != nil {
		return false, err
	}
	return true, nil
}

// InsertShareNotifications writes share and access-request notifications in the caller's write. They queue no mail.
// A share notice is not written while the user still has an unread share notice for the same item (decision 182); the
// lookup uses the share_notifications_unread index by name, so that index must not be renamed or dropped. Each user
// keeps at most NotifyPerUser notifications over the two tables, the oldest removed in the same write.
func (tx *Tx) InsertShareNotifications(ctx context.Context, rows []NewShareNotification) error {
	for _, n := range rows {
		res, err := tx.q.ExecContext(ctx, `INSERT INTO share_notifications
			(id, account_id, user_id, kind, node_id, request_id, actor_id, created_at)
			SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8
			WHERE ?4 <> 'share' OR NOT EXISTS (
				SELECT 1 FROM share_notifications INDEXED BY share_notifications_unread
				WHERE account_id = ?2 AND user_id = ?3 AND kind = ?4 AND node_id = ?5 AND read_at IS NULL
			)`,
			n.ID, n.AccountID, n.UserID, n.Kind, n.NodeID, nullString(n.RequestID), nullString(n.ActorID), millis(n.At))
		if err != nil {
			return err
		}
		added, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if added == 0 {
			continue
		}
		if err := tx.capNotifications(ctx, n.UserID); err != nil {
			return err
		}
	}
	return nil
}

// countOutboxPending counts the pending outbox rows, reading at most limit of them.
func (tx *Tx) countOutboxPending(ctx context.Context, limit int) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, countOutboxPendingSQL, limit).Scan(&n)
	return n, err
}

// countAccountPending counts the pending outbox rows of one account, reading at most limit of them.
func (tx *Tx) countAccountPending(ctx context.Context, accountID string, limit int) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, countAccountPendingSQL, accountID, accountID, limit).Scan(&n)
	return n, err
}

// countActorPending counts one actor's pending rows in this account, including leased rows and import stops.
func (tx *Tx) countActorPending(ctx context.Context, accountID, actorID string, limit int) (int, error) {
	var n int
	if err := tx.q.QueryRowContext(ctx, countActorPendingSQL, accountID, actorID, accountID, actorID, limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pending mail for actor: %w", err)
	}
	return n, nil
}

// capNotifications removes the notifications of a user beyond NotifyPerUser, the oldest first, over the three tables. It
// reads at most one row past the cap, so its cost does not grow with the user's history. The oldest ids are read once and
// removed from whichever table holds them, so the three tables share one cap.
func (tx *Tx) capNotifications(ctx context.Context, userID string) error {
	var n int
	if err := tx.q.QueryRowContext(ctx, countUserNotifySQL, userID, userID, userID, NotifyPerUser+1).Scan(&n); err != nil {
		return err
	}
	if n <= NotifyPerUser {
		return nil
	}
	rows, err := tx.q.QueryContext(ctx, oldestUserNotifySQL, userID, userID, userID, n-NotifyPerUser)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if _, err := tx.q.ExecContext(ctx, "DELETE FROM notifications WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := tx.q.ExecContext(ctx, "DELETE FROM share_notifications WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := tx.q.ExecContext(ctx, "DELETE FROM import_notifications WHERE id = ?", id); err != nil {
			return err
		}
	}
	return nil
}

// The statements that more than one function uses, or that the plan test reads. Each is a constant, so the plan test reads
// the statement the store runs.
const (
	countOutboxPendingSQL = `SELECT COUNT(*) FROM (
		SELECT 1 FROM notify_outbox WHERE state = 'pending'
		UNION ALL
		SELECT 1 FROM import_notify_outbox WHERE state = 'pending' LIMIT ?)`
	// countAccountPendingSQL reads one account's pending rows through notify_outbox_account (account_id, state).
	countAccountPendingSQL = `SELECT COUNT(*) FROM (
		SELECT 1 FROM notify_outbox WHERE account_id = ? AND state = 'pending'
		UNION ALL
		SELECT 1 FROM import_notify_outbox WHERE account_id = ? AND state = 'pending' LIMIT ?)`
	// Start with the account's pending rows in each outbox and look up each notification by its primary key.
	countActorPendingSQL = `SELECT COUNT(*) FROM (
		SELECT 1 FROM notify_outbox o JOIN notifications n ON n.id = o.notification_id
		WHERE o.account_id = ? AND o.state = 'pending' AND n.actor_id = ?
		UNION ALL
		SELECT 1 FROM import_notify_outbox o JOIN import_notifications n ON n.id = o.notification_id
		WHERE o.account_id = ? AND o.state = 'pending' AND n.actor_id = ? LIMIT ?)`
	countUserNotifySQL = `SELECT COUNT(*) FROM (
		SELECT 1 FROM notifications WHERE user_id = ?
		UNION ALL
		SELECT 1 FROM share_notifications WHERE user_id = ?
		UNION ALL
		SELECT 1 FROM import_notifications WHERE user_id = ?
		LIMIT ?)`
	// oldestUserNotifySQL names the oldest notifications of a user over the three tables, and capNotifications removes
	// them. The ids are read once, then deleted, so the three deletes share one oldest set.
	oldestUserNotifySQL = `SELECT id FROM (
		SELECT id, created_at FROM notifications WHERE user_id = ?
		UNION ALL
		SELECT id, created_at FROM share_notifications WHERE user_id = ?
		UNION ALL
		SELECT id, created_at FROM import_notifications WHERE user_id = ?
		ORDER BY created_at ASC, id ASC LIMIT ?)`
	// accountHourSQL counts the users of an account charged since a time, reading at most a cap of them.
	accountHourSQL = `SELECT COUNT(*) FROM (SELECT 1 FROM notify_prefs WHERE account_id = ? AND last_mail_at > ? LIMIT ?)`
	// claimUserRowsSQL is the due pending rows of one user in the comments' outbox, with what a mail needs of each.
	claimUserRowsSQL = `SELECT o.id, o.account_id, o.user_id, o.notification_id, n.kind, n.node_id,
			COALESCE(n.comment_id, ''), COALESCE(n.actor_id, ''), o.attempts, o.created_at
		FROM notify_outbox o JOIN notifications n ON n.id = o.notification_id
		WHERE o.user_id = ? AND o.state = 'pending' AND o.next_attempt_at <= ?
			AND (o.lease_until IS NULL OR o.lease_until <= ?)
		ORDER BY o.next_attempt_at, o.id LIMIT ?`
	// claimImportRowsSQL is the same for an import's outbox. Its id is in another table, so a claim names its source and
	// the updates follow it.
	claimImportRowsSQL = `SELECT o.id, o.account_id, o.user_id, o.notification_id, n.kind, n.node_id,
			n.import_id, COALESCE(n.actor_id, ''), o.attempts, o.created_at
		FROM import_notify_outbox o JOIN import_notifications n ON n.id = o.notification_id
		WHERE o.user_id = ? AND o.state = 'pending' AND o.next_attempt_at <= ?
			AND (o.lease_until IS NULL OR o.lease_until <= ?)
		ORDER BY o.next_attempt_at, o.id LIMIT ?`
	pruneNotifySQL = `DELETE FROM notifications WHERE id IN (
		SELECT id FROM notifications WHERE created_at < ? LIMIT ?)`
	pruneShareSQL = `DELETE FROM share_notifications WHERE id IN (
		SELECT id FROM share_notifications WHERE created_at < ? LIMIT ?)`
	pruneImportSQL = `DELETE FROM import_notifications WHERE id IN (
		SELECT id FROM import_notifications WHERE created_at < ? LIMIT ?)`
	expireMailSQL = `UPDATE notify_outbox SET state = 'skipped', last_error = 'expired',
		finished_at = ?, lease_until = NULL WHERE id IN (
		SELECT id FROM notify_outbox WHERE state = 'pending' AND created_at < ?
			AND (lease_until IS NULL OR lease_until <= ?) LIMIT ?)`
	expireImportMailSQL = `UPDATE import_notify_outbox SET state = 'skipped', last_error = 'expired',
		finished_at = ?, lease_until = NULL WHERE id IN (
		SELECT id FROM import_notify_outbox WHERE state = 'pending' AND created_at < ?
			AND (lease_until IS NULL OR lease_until <= ?) LIMIT ?)`
	pruneMailSQL = `DELETE FROM notify_outbox WHERE id IN (
		SELECT id FROM notify_outbox WHERE state IN ('sent', 'skipped', 'failed') AND finished_at < ? LIMIT ?)`
	pruneImportMailSQL = `DELETE FROM import_notify_outbox WHERE id IN (
		SELECT id FROM import_notify_outbox WHERE state IN ('sent', 'skipped', 'failed') AND finished_at < ? LIMIT ?)`
)

// notifyCols is the column list of the comment and share notification reads, in the order scanNotify reads it. The
// import columns are empty: those tables have no import.
const notifyCols = `n.id, n.kind, n.node_id, COALESCE(n.actor_id, ''), n.created_at, n.read_at,
	'' AS import_id, '' AS archive_name, '' AS folder_id, '' AS error_code, '' AS pause_reason, '' AS cancelled_by,
	0 AS files, 0 AS dirs, 0 AS skipped`

// importNotifyCols is the column list of the import notification reads, in the same order. The import's row carries what
// the notice says.
const importNotifyCols = `n.id, n.kind, n.node_id, COALESCE(n.actor_id, ''), n.created_at, n.read_at,
	n.import_id, ij.archive_name, ij.folder_id, ij.error_code, ij.pause_reason, ij.cancelled_by, ij.files, ij.dirs, ij.skipped`

// scanNotify reads one row of notifyCols or importNotifyCols.
func scanNotify(rows interface{ Scan(...any) error }) (NotifyRow, error) {
	var r NotifyRow
	var created int64
	var read sql.NullInt64
	if err := rows.Scan(&r.ID, &r.Kind, &r.NodeID, &r.ActorID, &created, &read, &r.ImportID, &r.Archive, &r.FolderID,
		&r.ErrorCode, &r.PauseReason, &r.CancelledBy, &r.Files, &r.Dirs, &r.Skipped); err != nil {
		return r, err
	}
	r.CreatedAt = fromMillis(created)
	if read.Valid {
		t := fromMillis(read.Int64)
		r.ReadAt = &t
	}
	return r, nil
}

// notificationsSQL is the query of NotificationsPage, with the cursor clause when cursored. It unions the comment, the
// share and the import notifications, so the page and its cursor treat the three tables as one. A notification of a
// comment that is a tombstone is left out: the comment is gone for its readers.
func notificationsSQL(cursored bool) string {
	cursor := ""
	if cursored {
		cursor = ` AND (n.created_at < ? OR (n.created_at = ? AND n.id < ?))`
	}
	return `SELECT ` + notifyCols + ` FROM notifications n
		JOIN comments c ON c.id = n.comment_id
		WHERE n.account_id = ? AND n.user_id = ? AND c.deleted_at IS NULL` + cursor + `
		UNION ALL
		SELECT ` + notifyCols + ` FROM share_notifications n
		WHERE n.account_id = ? AND n.user_id = ?` + cursor + `
		UNION ALL
		SELECT ` + importNotifyCols + ` FROM import_notifications n
		JOIN import_jobs ij ON ij.id = n.import_id
		WHERE n.account_id = ? AND n.user_id = ?` + cursor + `
		ORDER BY created_at DESC, id DESC LIMIT ?`
}

// NotificationsPage lists a user's notifications, newest first, p.Limit at a time. The rows carry no name and no text;
// the caller checks reach to each node before it shows one.
func (s *Store) NotificationsPage(ctx context.Context, accountID, userID string, p Page) ([]NotifyRow, error) {
	var cursorArgs []any
	if p.Cursor != "" {
		parts, err := decodeCursor(p.Cursor, 2)
		if err != nil {
			return nil, err
		}
		at, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return nil, ErrBadCursor
		}
		cursorArgs = []any{at, at, parts[1]}
	}
	// The account and user filter each branch of the union, and the cursor clause does too.
	args := []any{accountID, userID}
	args = append(args, cursorArgs...)
	args = append(args, accountID, userID)
	args = append(args, cursorArgs...)
	args = append(args, accountID, userID)
	args = append(args, cursorArgs...)
	args = append(args, p.Limit)
	return s.queryNotify(ctx, notificationsSQL(p.Cursor != ""), args...)
}

// NotificationCursor is the cursor that resumes NotificationsPage after row r.
func NotificationCursor(r NotifyRow) string {
	return encodeCursor(strconv.FormatInt(millis(r.CreatedAt), 10), r.ID)
}

// unreadSQL is the query of UnreadNewest. It unions the three tables; the partial indexes notifications_unread,
// share_notifications_unread and import_notifications_unread answer it.
const unreadSQL = `SELECT ` + notifyCols + ` FROM notifications n
	JOIN comments c ON c.id = n.comment_id
	WHERE n.account_id = ? AND n.user_id = ? AND n.read_at IS NULL AND c.deleted_at IS NULL
	UNION ALL
	SELECT ` + notifyCols + ` FROM share_notifications n
	WHERE n.account_id = ? AND n.user_id = ? AND n.read_at IS NULL
	UNION ALL
	SELECT ` + importNotifyCols + ` FROM import_notifications n
	JOIN import_jobs ij ON ij.id = n.import_id
	WHERE n.account_id = ? AND n.user_id = ? AND n.read_at IS NULL
	ORDER BY created_at DESC, id DESC LIMIT ?`

// UnreadNewest returns up to limit unread notifications of a user, newest first. The count the bell shows is made from
// these, after the reach check, so it reads at most limit rows whatever the user's history.
func (s *Store) UnreadNewest(ctx context.Context, accountID, userID string, limit int) ([]NotifyRow, error) {
	return s.queryNotify(ctx, unreadSQL, accountID, userID, accountID, userID, accountID, userID, limit)
}

// queryNotify runs a notification query and reads its rows.
func (s *Store) queryNotify(ctx context.Context, query string, args ...any) ([]NotifyRow, error) {
	rows, err := s.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotifyRow
	for rows.Next() {
		r, err := scanNotify(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkNotificationRead sets the read time of a notification of the user in the account. The id lives in one of the three
// tables, so the write tries each. Another user's notification, and one of another account, are ErrNotFound: the write
// touches the caller's own rows only.
func (tx *Tx) MarkNotificationRead(ctx context.Context, accountID, userID, id string, at time.Time) error {
	res, err := tx.q.ExecContext(ctx, `UPDATE notifications SET read_at = COALESCE(read_at, ?)
		WHERE account_id = ? AND user_id = ? AND id = ?`, millis(at), accountID, userID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		return nil
	}
	res, err = tx.q.ExecContext(ctx, `UPDATE share_notifications SET read_at = COALESCE(read_at, ?)
		WHERE account_id = ? AND user_id = ? AND id = ?`, millis(at), accountID, userID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		return nil
	}
	return rowsAffected(tx.q.ExecContext(ctx, `UPDATE import_notifications SET read_at = COALESCE(read_at, ?)
		WHERE account_id = ? AND user_id = ? AND id = ?`, millis(at), accountID, userID, id))
}

// NotifyEmailOn reports whether a user's email is on. A user with no preference row has it on.
func (s *Store) NotifyEmailOn(ctx context.Context, userID string) (bool, error) {
	return notifyEmailOn(ctx, s.r, userID)
}

// NotifyEmailOn is Store.NotifyEmailOn read inside the transaction.
func (tx *Tx) NotifyEmailOn(ctx context.Context, userID string) (bool, error) {
	return notifyEmailOn(ctx, tx.q, userID)
}

func notifyEmailOn(ctx context.Context, q querier, userID string) (bool, error) {
	var on int64
	err := q.QueryRowContext(ctx, "SELECT email FROM notify_prefs WHERE user_id = ?", userID).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return on == 1, err
}

// SetNotifyEmail sets a user's email switch. It keeps the user's mail budget, which an upsert does not touch.
func (tx *Tx) SetNotifyEmail(ctx context.Context, accountID, userID string, on bool, at time.Time) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO notify_prefs (user_id, account_id, email, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET email = excluded.email, updated_at = excluded.updated_at`,
		userID, accountID, boolInt(on), millis(at))
	return err
}

// Mail sources, naming the outbox a claimed row belongs to. The two outboxes have ids of their own, which may be equal,
// so every write after a claim names the table.
const (
	MailSourceComment = "comment"
	MailSourceImport  = "import"
)

// MailJob is one outbox row a worker has claimed, with what its mail needs. Lease is the lease the claim wrote; an
// outcome applies only while the row still holds that lease.
type MailJob struct {
	OutboxID       int64
	AccountID      string
	UserID         string
	NotificationID string
	Kind           string
	NodeID         string
	CommentID      string
	ActorID        string
	Attempts       int
	Lease          int64
	// Source names the outbox the row is in: MailSourceComment or MailSourceImport.
	Source string
	// CreatedAt is when the row was queued. A row older than the mail's age limit is not sent.
	CreatedAt time.Time
	// ImportID is the import of an import notification, and "" for a comment notification.
	ImportID string
}

// claimUsersSQL ranks the users with a due pending row in either outbox, one account after another, and leaves out the
// users whose mail budget is spent, so a worker does not claim rows it must hand back. The budget is checked again when
// a mail is charged. It also leaves out the users of a suspended account: their rows wait, unchanged, until the account
// is active again.
const claimUsersSQL = `WITH due AS (
	SELECT o.user_id AS user_id, o.account_id AS account_id, o.next_attempt_at AS nat
	FROM notify_outbox o
	WHERE o.state = 'pending' AND o.next_attempt_at <= ? AND (o.lease_until IS NULL OR o.lease_until <= ?)
	UNION ALL
	SELECT o.user_id, o.account_id, o.next_attempt_at
	FROM import_notify_outbox o
	WHERE o.state = 'pending' AND o.next_attempt_at <= ? AND (o.lease_until IS NULL OR o.lease_until <= ?)
), ready AS (
	SELECT d.user_id AS user_id, d.account_id AS account_id, MIN(d.nat) AS nat
	FROM due d
	JOIN accounts a ON a.id = d.account_id AND a.status != 'suspended'
	LEFT JOIN notify_prefs p ON p.user_id = d.user_id
	WHERE (p.last_mail_at IS NULL OR p.last_mail_at <= ?)
		AND (p.mail_day_start IS NULL OR p.mail_day_start <= ? OR p.mail_day_count < ?)
	GROUP BY d.user_id, d.account_id
), ranked AS (
	SELECT user_id, nat, ROW_NUMBER() OVER (PARTITION BY account_id ORDER BY nat, user_id) AS rnk FROM ready
)
SELECT user_id FROM ranked ORDER BY rnk, nat, user_id LIMIT ?`

// ClaimMail claims the due pending mail of up to users users at at, and at most perUser rows of each, under a lease of
// lease. One write does it, so two claims never hold one row. The rows come back grouped by user, the users ranked by
// account, so one account's backlog does not take every claim of another's.
func (s *Store) ClaimMail(ctx context.Context, at time.Time, lease time.Duration, users, perUser int) ([]MailJob, error) {
	var out []MailJob
	err := s.Write(ctx, func(tx *Tx) error {
		now := millis(at)
		dayCut := millis(at.Add(-24 * time.Hour))
		hourCut := millis(at.Add(-time.Hour))
		rows, err := tx.q.QueryContext(ctx, claimUsersSQL, now, now, now, now, hourCut, dayCut, NotifyDayCap, users)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var u string
			if err := rows.Scan(&u); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, u)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		leaseUntil := millis(at.Add(lease))
		for _, u := range ids {
			got, err := tx.claimUserMail(ctx, u, now, leaseUntil, perUser)
			if err != nil {
				return err
			}
			out = append(out, got...)
		}
		return nil
	})
	return out, err
}

// claimUserMail leases up to perUser due pending rows of one user over the two outboxes, and returns them with what each
// mail needs. It reads both, orders them by when they were queued, and leases only what it returns.
func (tx *Tx) claimUserMail(ctx context.Context, userID string, now, leaseUntil int64, perUser int) ([]MailJob, error) {
	comment, err := tx.claimRows(ctx, claimUserRowsSQL, MailSourceComment, userID, now, perUser)
	if err != nil {
		return nil, err
	}
	imported, err := tx.claimRows(ctx, claimImportRowsSQL, MailSourceImport, userID, now, perUser)
	if err != nil {
		return nil, err
	}
	out := append(comment, imported...)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		if out[i].OutboxID != out[j].OutboxID {
			return out[i].OutboxID < out[j].OutboxID
		}
		return out[i].Source < out[j].Source
	})
	if len(out) > perUser {
		out = out[:perUser]
	}
	for i := range out {
		out[i].Lease = leaseUntil
		if err := tx.leaseMail(ctx, out[i].Source, out[i].OutboxID, leaseUntil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// claimRows reads up to limit due pending rows from one outbox.
func (tx *Tx) claimRows(ctx context.Context, query, source, userID string, now int64, limit int) ([]MailJob, error) {
	rows, err := tx.q.QueryContext(ctx, query, userID, now, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MailJob
	for rows.Next() {
		var j MailJob
		var created int64
		if err := rows.Scan(&j.OutboxID, &j.AccountID, &j.UserID, &j.NotificationID, &j.Kind, &j.NodeID,
			&j.CommentID, &j.ActorID, &j.Attempts, &created); err != nil {
			return nil, err
		}
		j.Source = source
		j.CreatedAt = fromMillis(created)
		if source == MailSourceImport {
			j.ImportID = j.CommentID
			j.CommentID = ""
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// leaseMail sets the lease of one outbox row in its own table.
func (tx *Tx) leaseMail(ctx context.Context, source string, id, leaseUntil int64) error {
	table := "notify_outbox"
	if source == MailSourceImport {
		table = "import_notify_outbox"
	}
	_, err := tx.q.ExecContext(ctx, `UPDATE `+table+` SET lease_until = ? WHERE id = ?`, leaseUntil, id)
	return err
}

// ChargeMail charges one mail to a user's budget at at, or says why it may not go. The hour allows one mail per user; the
// day allows NotifyDayCap in a rolling day; the account allows NotifyAccountHourCap users to be charged in an hour. A
// refused charge says when the next one may come (retry). Two instances cannot both pass: the charge is one write.
func (s *Store) ChargeMail(ctx context.Context, accountID, userID string, at time.Time) (ok bool, reason string, retry time.Time, err error) {
	err = s.Write(ctx, func(tx *Tx) error {
		var e error
		ok, reason, retry, e = tx.chargeMail(ctx, accountID, userID, at)
		return e
	})
	return ok, reason, retry, err
}

// chargeMail is ChargeMail inside a write.
func (tx *Tx) chargeMail(ctx context.Context, accountID, userID string, at time.Time) (bool, string, time.Time, error) {
	if _, err := tx.q.ExecContext(ctx, `INSERT OR IGNORE INTO notify_prefs (user_id, account_id, updated_at)
		VALUES (?, ?, ?)`, userID, accountID, millis(at)); err != nil {
		return false, "", time.Time{}, err
	}
	var last, dayStart sql.NullInt64
	var dayCount int
	if err := tx.q.QueryRowContext(ctx, `SELECT last_mail_at, mail_day_start, mail_day_count
		FROM notify_prefs WHERE user_id = ?`, userID).Scan(&last, &dayStart, &dayCount); err != nil {
		return false, "", time.Time{}, err
	}
	if last.Valid && fromMillis(last.Int64).Add(time.Hour).After(at) {
		return false, "hour", fromMillis(last.Int64).Add(time.Hour), nil
	}
	if !dayStart.Valid || !fromMillis(dayStart.Int64).Add(24*time.Hour).After(at) {
		dayStart = sql.NullInt64{Int64: millis(at), Valid: true}
		dayCount = 0
	}
	if dayCount >= NotifyDayCap {
		return false, "day", fromMillis(dayStart.Int64).Add(24 * time.Hour), nil
	}
	var mailed int
	if err := tx.q.QueryRowContext(ctx, accountHourSQL, accountID, millis(at.Add(-time.Hour)),
		NotifyAccountHourCap).Scan(&mailed); err != nil {
		return false, "", time.Time{}, err
	}
	if mailed >= NotifyAccountHourCap {
		return false, "account", at.Add(10 * time.Minute), nil
	}
	_, err := tx.q.ExecContext(ctx, `UPDATE notify_prefs SET last_mail_at = ?, mail_day_start = ?, mail_day_count = ?,
		updated_at = ? WHERE user_id = ?`, millis(at), dayStart.Int64, dayCount+1, millis(at), userID)
	return err == nil, "", time.Time{}, err
}

// NotifyOutcome is what a worker records for one claimed row. Its write applies only while the row holds Lease.
type NotifyOutcome struct {
	OutboxID int64
	Lease    int64
	// Source names the outbox the row is in: MailSourceComment or MailSourceImport.
	Source string
	State  string // OutboxSent, OutboxSkipped, OutboxFailed, or "" to put the row back for a later try
	Reason string // a fixed code, at most 40 characters
	At     time.Time
	// NextAt is when a row put back, or one that failed and is retried, is due next.
	NextAt time.Time
	// Attempt is set when the row's send was tried and failed. It adds one to the row's attempts, whatever the state.
	Attempt bool
}

// FinishMail records one outcome. A row whose lease has ended, because it was claimed again, changes nothing. The write
// names the row's own table: the two outboxes have ids of their own, which may be equal.
func (s *Store) FinishMail(ctx context.Context, o NotifyOutcome) error {
	return s.Write(ctx, func(tx *Tx) error {
		table := "notify_outbox"
		if o.Source == MailSourceImport {
			table = "import_notify_outbox"
		}
		switch {
		case o.State == OutboxSent || o.State == OutboxSkipped || o.State == OutboxFailed:
			_, err := tx.q.ExecContext(ctx, `UPDATE `+table+` SET state = ?, lease_until = NULL, last_error = ?,
				finished_at = ?, attempts = attempts + ? WHERE id = ? AND lease_until = ?`,
				o.State, o.Reason, millis(o.At), boolInt(o.Attempt), o.OutboxID, o.Lease)
			return err
		default:
			_, err := tx.q.ExecContext(ctx, `UPDATE `+table+` SET lease_until = NULL, next_attempt_at = ?,
				last_error = ?, attempts = attempts + ? WHERE id = ? AND lease_until = ?`,
				millis(o.NextAt), o.Reason, boolInt(o.Attempt), o.OutboxID, o.Lease)
			return err
		}
	})
}

// PruneNotifications removes the notifications created before cutoff, batch at a time from each of the three tables, with
// their outbox rows. It returns how many rows all three lost together.
func (s *Store) PruneNotifications(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	var n int64
	err := s.Write(ctx, func(tx *Tx) error {
		res, err := tx.q.ExecContext(ctx, pruneNotifySQL, millis(cutoff), batch)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		res, err = tx.q.ExecContext(ctx, pruneShareSQL, millis(cutoff), batch)
		if err != nil {
			return err
		}
		m, err := res.RowsAffected()
		n += m
		if err != nil {
			return err
		}
		res, err = tx.q.ExecContext(ctx, pruneImportSQL, millis(cutoff), batch)
		if err != nil {
			return err
		}
		m, err = res.RowsAffected()
		n += m
		return err
	})
	return n, err
}

// ExpireMail ends the pending mail created before cutoff as skipped, batch at a time. Mail that has waited this long is
// not worth sending late, and this bounds how long a row waits.
func (s *Store) ExpireMail(ctx context.Context, cutoff, at time.Time, batch int) (int64, error) {
	var n int64
	err := s.Write(ctx, func(tx *Tx) error {
		// A row a worker holds is left alone: its send is in flight, and its outcome decides the row.
		res, err := tx.q.ExecContext(ctx, expireMailSQL, millis(at), millis(cutoff), millis(at), batch)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		res, err = tx.q.ExecContext(ctx, expireImportMailSQL, millis(at), millis(cutoff), millis(at), batch)
		if err != nil {
			return err
		}
		m, err := res.RowsAffected()
		n += m
		return err
	})
	return n, err
}

// PruneMailRows removes the finished outbox rows (sent, skipped or failed) that finished before cutoff, batch at a time.
func (s *Store) PruneMailRows(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	var n int64
	err := s.Write(ctx, func(tx *Tx) error {
		res, err := tx.q.ExecContext(ctx, pruneMailSQL, millis(cutoff), batch)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		if err != nil {
			return err
		}
		res, err = tx.q.ExecContext(ctx, pruneImportMailSQL, millis(cutoff), batch)
		if err != nil {
			return err
		}
		m, err := res.RowsAffected()
		n += m
		return err
	})
	return n, err
}
