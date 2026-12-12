// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
)

// TestImportNotifyMigrationKeepsEveryRowAndAddsTheImportTables runs the real runner up to 63, seeds a comment
// notification, a share notification and their outbox rows, then applies 64. Every row survives, the import columns
// read with their defaults, the import tables are made, the list query reads both kinds side by side, and deleting an
// import, a node or a user removes the import notice and its pending mail.
func TestImportNotifyMigrationKeepsEveryRowAndAddsTheImportTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 64 || migs[63].version != 64 {
		t.Fatalf("migration 64 is not in the embedded list (%d migrations)", len(migs))
	}

	path := filepath.Join(t.TempDir(), "at63.db")
	w, err := sql.Open("sqlite", dsn(path, []string{"busy_timeout(10000)", "foreign_keys(1)", "synchronous(NORMAL)", "journal_mode(WAL)"}, "immediate"))
	if err != nil {
		t.Fatal(err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	t.Cleanup(func() { w.Close() })
	s := &Store{w: w, r: w, log: slog.New(slog.DiscardHandler)}

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := w.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := w.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}

	exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT    NOT NULL,
		applied_at INTEGER NOT NULL
	)`)
	if err := s.applyMigrations(ctx, migs[:63]); err != nil {
		t.Fatal(err)
	}
	if v, err := s.SchemaVersion(ctx); err != nil || v != 63 {
		t.Fatalf("schema version = %d (%v), want 63", v, err)
	}

	exec(`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_n', 'N', 'active', 0, 0)`)
	exec(`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_n', 'acc_n', 'Docs', 'docs', 0, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
		VALUES ('nod_n', 'acc_n', 'fld_n', NULL, 'Report', 'report', 'file', 0, 0)`)
	exec(`INSERT INTO users (id, account_id, email, email_key, display_name, role, status, created_at, updated_at)
		VALUES ('usr_a', 'acc_n', 'a@example.test', 'a@example.test', 'Ann', 'member', 'active', 0, 0)`)
	exec(`INSERT INTO users (id, account_id, email, email_key, display_name, role, status, created_at, updated_at)
		VALUES ('usr_b', 'acc_n', 'b@example.test', 'b@example.test', 'Bob', 'member', 'active', 0, 0)`)
	exec(`INSERT INTO comments (id, account_id, node_id, author_id, body, created_at) VALUES ('cmt_1', 'acc_n', 'nod_n', 'usr_a', 'hi', 1000)`)
	exec(`INSERT INTO notifications (id, account_id, user_id, kind, node_id, comment_id, actor_id, created_at)
		VALUES ('ntf_1', 'acc_n', 'usr_b', 'mention', 'nod_n', 'cmt_1', 'usr_a', 1000)`)
	exec(`INSERT INTO notify_outbox (account_id, user_id, notification_id, state, next_attempt_at, created_at)
		VALUES ('acc_n', 'usr_b', 'ntf_1', 'pending', 1000, 1000)`)
	exec(`INSERT INTO share_notifications (id, account_id, user_id, kind, node_id, actor_id, created_at)
		VALUES ('ntf_sh', 'acc_n', 'usr_b', 'share', 'nod_n', 'usr_a', 1500)`)
	// An import row written before 64 has none of the three new columns: it must read with their defaults afterwards.
	exec(`INSERT INTO import_jobs (id, job_id, account_id, user_id, source, folder_id, on_conflict, state, phase, created_at, updated_at)
		VALUES ('imp_0', 'job_0', 'acc_n', 'usr_b', 'archive', 'fld_n', 'fail', 'done', 'done', 500, 500)`)

	if err := s.applyMigrations(ctx, migs[63:64]); err != nil {
		t.Fatalf("migration 64: %v", err)
	}
	if v, err := s.SchemaVersion(ctx); err != nil || v != 64 {
		t.Fatalf("schema version = %d (%v), want 64", v, err)
	}
	if err := s.applyMigrations(ctx, migs[64:66]); err != nil {
		t.Fatalf("migration from 0064: %v", err)
	}
	var ifMatch string
	if err := w.QueryRowContext(ctx, "SELECT if_match FROM uploads WHERE id = 'missing'").Scan(&ifMatch); err != sql.ErrNoRows {
		t.Fatalf("querying if_match on the 0064 database returned %v, want the column query to succeed", err)
	}
	if v, err := s.SchemaVersion(ctx); err != nil || v != 66 {
		t.Fatalf("schema version after 0066 = %d (%v), want 66", v, err)
	}

	if n := count(`SELECT COUNT(*) FROM notifications WHERE id = 'ntf_1' AND kind = 'mention' AND comment_id = 'cmt_1'`); n != 1 {
		t.Fatalf("the comment notification did not survive: %d rows", n)
	}
	if n := count(`SELECT COUNT(*) FROM notify_outbox WHERE notification_id = 'ntf_1' AND state = 'pending'`); n != 1 {
		t.Fatalf("the outbox row of the comment notification did not survive: %d rows", n)
	}
	if n := count(`SELECT COUNT(*) FROM share_notifications WHERE id = 'ntf_sh'`); n != 1 {
		t.Fatalf("the share notification did not survive: %d rows", n)
	}
	if n := count(`SELECT COUNT(*) FROM import_jobs WHERE id = 'imp_0' AND archive_name = '' AND dirs = 0 AND cancelled_by = ''`); n != 1 {
		t.Fatalf("an import row from before 64 does not read with the defaults of its new columns: %d rows", n)
	}
	if n := count(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'import_notifications_node'
		AND tbl_name = 'import_notifications'`); n != 1 {
		t.Fatalf("the import notice's node index is missing: %d rows", n)
	}

	exec(`INSERT INTO import_jobs (id, job_id, account_id, user_id, source, folder_id, on_conflict, state, phase,
		archive_name, files, dirs, skipped, created_at, updated_at)
		VALUES ('imp_1', 'job_1', 'acc_n', 'usr_b', 'archive', 'fld_n', 'fail', 'done', 'done', 'photos.zip', 2, 1, 1, 2000, 2000)`)
	exec(`INSERT INTO import_notifications (id, account_id, user_id, kind, node_id, import_id, created_at)
		VALUES ('ntf_i1', 'acc_n', 'usr_b', 'import_done', 'nod_n', 'imp_1', 2000)`)
	exec(`INSERT INTO import_notify_outbox (account_id, user_id, notification_id, state, next_attempt_at, created_at)
		VALUES ('acc_n', 'usr_b', 'ntf_i1', 'pending', 2000, 2000)`)
	if _, err := w.ExecContext(ctx, `INSERT INTO import_notifications (id, account_id, user_id, kind, node_id, import_id, created_at)
		VALUES ('ntf_i2', 'acc_n', 'usr_b', 'import_done', 'nod_n', 'imp_1', 2000)`); err == nil {
		t.Fatal("a second import_done for the same import was accepted; the (import_id, kind) key must refuse it")
	}

	// The list query reads the three tables together, with the import's name, folder and counts.
	rows, err := s.NotificationsPage(ctx, "acc_n", "usr_b", Page{Limit: 10})
	if err != nil {
		t.Fatalf("the list query after the migration: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("list rows = %+v, want the comment, the share and the import notice", rows)
	}
	var importRow *NotifyRow
	for i := range rows {
		if rows[i].ID == "ntf_i1" {
			importRow = &rows[i]
		}
	}
	if importRow == nil || importRow.ImportID != "imp_1" || importRow.Archive != "photos.zip" ||
		importRow.FolderID != "fld_n" || importRow.Files != 2 || importRow.Dirs != 1 || importRow.Skipped != 1 {
		t.Fatalf("import row = %+v, want the import's name, folder and counts", importRow)
	}

	notice := func(name, importID, nodeID, userID string) {
		t.Helper()
		exec(`INSERT INTO import_jobs (id, job_id, account_id, user_id, source, folder_id, on_conflict, state, phase, created_at, updated_at)
			VALUES (?, 'job_c', 'acc_n', ?, 'archive', 'fld_n', 'fail', 'done', 'done', 3000, 3000)`, importID, userID)
		exec(`INSERT INTO import_notifications (id, account_id, user_id, kind, node_id, import_id, created_at)
			VALUES (?, 'acc_n', ?, 'import_done', ?, ?, 3000)`, "ntf_"+name, userID, nodeID, importID)
		exec(`INSERT INTO import_notify_outbox (account_id, user_id, notification_id, state, next_attempt_at, created_at)
			VALUES ('acc_n', ?, ?, 'pending', 3000, 3000)`, userID, "ntf_"+name)
	}
	gone := func(name string) {
		t.Helper()
		if n := count(`SELECT COUNT(*) FROM import_notifications WHERE id = ?`, "ntf_"+name); n != 0 {
			t.Fatalf("the import notice survived the %s delete: %d rows", name, n)
		}
		if n := count(`SELECT COUNT(*) FROM import_notify_outbox WHERE notification_id = ?`, "ntf_"+name); n != 0 {
			t.Fatalf("the pending mail survived the %s delete: %d rows", name, n)
		}
	}

	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
		VALUES ('nod_c1', 'acc_n', 'fld_n', 'nod_n', 'One', 'one', 'dir', 0, 0)`)
	notice("c1", "imp_c1", "nod_c1", "usr_b")
	exec(`DELETE FROM import_jobs WHERE id = 'imp_c1'`)
	gone("c1")

	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
		VALUES ('nod_c2', 'acc_n', 'fld_n', 'nod_n', 'Two', 'two', 'dir', 0, 0)`)
	notice("c2", "imp_c2", "nod_c2", "usr_b")
	exec(`DELETE FROM nodes WHERE id = 'nod_c2'`)
	gone("c2")

	exec(`INSERT INTO users (id, account_id, email, email_key, display_name, role, status, created_at, updated_at)
		VALUES ('usr_c3', 'acc_n', 'c3@example.test', 'c3@example.test', 'Cara', 'member', 'active', 0, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
		VALUES ('nod_c3', 'acc_n', 'fld_n', 'nod_n', 'Three', 'three', 'dir', 0, 0)`)
	notice("c3", "imp_c3", "nod_c3", "usr_c3")
	exec(`DELETE FROM users WHERE id = 'usr_c3'`)
	gone("c3")

	exec(`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at)
		VALUES ('fld_c4', 'acc_n', 'Gone', 'gone', 0, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
		VALUES ('nod_c4', 'acc_n', 'fld_c4', NULL, 'Gone', 'gone', 'dir', 0, 0)`)
	exec(`INSERT INTO import_jobs (id, job_id, account_id, user_id, source, folder_id, on_conflict, state, phase, created_at, updated_at)
		VALUES ('imp_c4', 'job_c', 'acc_n', 'usr_b', 'archive', 'fld_c4', 'fail', 'done', 'done', 3000, 3000)`)
	exec(`INSERT INTO import_notifications (id, account_id, user_id, kind, node_id, import_id, created_at)
		VALUES ('ntf_c4', 'acc_n', 'usr_b', 'import_done', 'nod_c4', 'imp_c4', 3000)`)
	exec(`INSERT INTO import_notify_outbox (account_id, user_id, notification_id, state, next_attempt_at, created_at)
		VALUES ('acc_n', 'usr_b', 'ntf_c4', 'pending', 3000, 3000)`)
	exec(`DELETE FROM folders WHERE id = 'fld_c4'`)
	gone("c4")
}
