// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"
)

// TestQuoteCopyETagsMigration: a database at migration 0078 with an unquoted tag (as a chunked copy wrote it), a quoted
// tag and an empty one opens with this binary; the unquoted tag gets a fresh quoted one, the others stay.
func TestQuoteCopyETagsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at78.db")
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 79 || migs[78].version != 79 {
		t.Fatalf("migration 79 is not in the embedded list (%d migrations)", len(migs))
	}
	old, err := sql.Open("sqlite", dsn(path, []string{"busy_timeout(10000)", "foreign_keys(1)", "journal_mode(WAL)"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := old.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	for _, m := range migs[:78] {
		exec(m.sql)
		exec("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)", m.version, m.name)
	}
	exec(`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_old', 'Old', 'active', 0, 0)`)
	exec(`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_old', 'acc_old', 'Docs', 'docs', 0, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, etag, created_at, modified_at) VALUES
		('nod_root', 'acc_old', 'fld_old', NULL, '', '', 'dir', '', 0, 0)`)
	for id, etag := range map[string]string{"nod_bad": "etg_x", "nod_ok": `"abc"`, "nod_dir": "", "nod_dir2": "etg_x"} {
		kind := "file"
		if id == "nod_dir" || id == "nod_dir2" {
			kind = "dir"
		}
		exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, etag, created_at, modified_at)
			VALUES (?, 'acc_old', 'fld_old', 'nod_root', ?, ?, ?, ?, 0, 0)`, id, id, id, kind, etag)
	}
	var journaled int // the inserts above journal the folders; the migration must add nothing
	if err := old.QueryRowContext(ctx, `SELECT COUNT(*) FROM node_changes WHERE node_id IN ('nod_dir', 'nod_dir2')`).Scan(&journaled); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	etag := func(id string) string {
		var e string
		if err := s.w.QueryRowContext(ctx, "SELECT etag FROM nodes WHERE id = ?", id).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	if got := etag("nod_bad"); !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(got) {
		t.Errorf("fixed tag = %q, want a fresh quoted tag of 32 hex digits", got)
	}
	if got := etag("nod_ok"); got != `"abc"` {
		t.Errorf("quoted tag = %q, want it unchanged", got)
	}
	if got := etag("nod_dir"); got != "" {
		t.Errorf("empty tag = %q, want it unchanged", got)
	}
	if got := etag("nod_dir2"); got != "etg_x" {
		t.Errorf("folder tag = %q, want it left alone", got)
	}
	var n int
	if err := s.w.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE kind = 'file' AND etag <> '' AND etag NOT LIKE '"%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("files with an unquoted tag = %d, %v; want 0", n, err)
	}
	if err := s.w.QueryRowContext(ctx, `SELECT COUNT(*) FROM node_changes WHERE node_id IN ('nod_dir', 'nod_dir2')`).Scan(&n); err != nil || n != journaled {
		t.Errorf("journal rows for the folders = %d, %v; want the %d from before", n, err, journaled)
	}
}
