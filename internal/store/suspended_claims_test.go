// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"database/sql"
	"testing"
	"time"
)

func setClaimAccountStatus(t *testing.T, s *Store, accountID, status string) {
	t.Helper()
	_, err := s.w.ExecContext(t.Context(), "UPDATE accounts SET status = ? WHERE id = ?", status, accountID)
	if err != nil {
		t.Fatal(err)
	}
}

type queuedRow struct {
	state       string
	attempts    int
	nextAttempt int64
	lease       sql.NullInt64
}

func readQueuedRow(t *testing.T, s *Store, table, accountID string) queuedRow {
	t.Helper()
	var row queuedRow
	err := s.r.QueryRowContext(t.Context(), `SELECT state, attempts, next_attempt_at, lease_until FROM `+table+
		` WHERE account_id = ?`, accountID).Scan(&row.state, &row.attempts, &row.nextAttempt, &row.lease)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestClaimMailSkipsSuspendedAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source, table, notification string
	}{
		{MailSourceComment, "notify_outbox", "ntf_1"},
		{MailSourceImport, "import_notify_outbox", "ntf_i1"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			s := openTest(t)
			seedNotify(t, s)
			seedOtherAccount(t, s)
			ctx := t.Context()
			at := Now()
			earlier := at.Add(-time.Minute)
			if tc.source == MailSourceImport {
				seedImportNotify(t, s, "imp_1", "done", "")
			}
			if err := s.Write(ctx, func(tx *Tx) error {
				if err := tx.InsertNotifications(ctx, []NewNotification{{ID: "ntf_m", AccountID: "acc_m", UserID: "usr_m",
					Kind: NotifyMention, NodeID: "nod_m", CommentID: "cmt_m", ActorID: "usr_m", At: at}}, true); err != nil {
					return err
				}
				if tc.source == MailSourceImport {
					_, err := tx.InsertImportNotification(ctx, importNotice("i1", "imp_1", NotifyImportDone, earlier), true)
					return err
				}
				return tx.InsertNotifications(ctx, []NewNotification{notifyAt("1", earlier)}, true)
			}); err != nil {
				t.Fatal(err)
			}

			setClaimAccountStatus(t, s, "acc_n", AccountSuspended)
			before := readQueuedRow(t, s, tc.table, "acc_n")
			jobs, err := s.ClaimMail(ctx, at, time.Minute, 1, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 1 || jobs[0].NotificationID != "ntf_m" {
				t.Fatalf("claimed %+v, want only the active account's ntf_m", jobs)
			}
			if after := readQueuedRow(t, s, tc.table, "acc_n"); after != before {
				t.Fatalf("suspended mail changed from %+v to %+v", before, after)
			}

			setClaimAccountStatus(t, s, "acc_n", AccountActive)
			jobs, err = s.ClaimMail(ctx, at, time.Minute, 1, 10)
			if err != nil || len(jobs) != 1 || jobs[0].NotificationID != tc.notification || jobs[0].Source != tc.source {
				t.Fatalf("after reactivation got %+v, %v, want %s", jobs, err, tc.notification)
			}
		})
	}
}

func TestClaimWebhookJobsSkipsSuspendedAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		limit int
	}{
		{"one slot", 1},
		{"room for both", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTest(t)
			ctx := t.Context()
			a := newAccountRow(t, s, "A")
			b := newAccountRow(t, s, "B")
			one := newEndpointRow(t, s, a, "https://a.example.com/in", "file.created")
			two := newEndpointRow(t, s, b, "https://b.example.com/in", "file.created")
			at := Now()
			emitFile(t, s, a, "a", at.Add(-time.Minute))
			emitFile(t, s, b, "b", at)

			setClaimAccountStatus(t, s, a, AccountSuspended)
			before := readQueuedRow(t, s, "webhook_deliveries", a)
			jobs, err := s.ClaimWebhookJobs(ctx, at, time.Minute, tc.limit, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 1 || jobs[0].EndpointID != two.ID {
				t.Fatal("expected only the active account's webhook delivery")
			}
			if after := readQueuedRow(t, s, "webhook_deliveries", a); after != before {
				t.Fatalf("suspended delivery changed from %+v to %+v", before, after)
			}

			setClaimAccountStatus(t, s, a, AccountActive)
			jobs, err = s.ClaimWebhookJobs(ctx, at, time.Minute, tc.limit, "")
			if err != nil || len(jobs) != 1 || jobs[0].EndpointID != one.ID {
				t.Fatalf("after reactivation got %d jobs, %v, want the first endpoint's delivery", len(jobs), err)
			}
		})
	}
}
