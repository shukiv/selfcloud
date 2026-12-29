// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"
)

// TestQuoteVersionETagsMigration: a database at migration 0080 with a version whose tag is unquoted (as a replace of a
// file copied before 0079 left it) and one whose tag is quoted opens with this binary; the unquoted tag gets a fresh
// quoted one, the quoted one stays.
func TestQuoteVersionETagsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at80.db")
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 81 || migs[80].version != 81 {
		t.Fatalf("migration 81 is not in the embedded list (%d migrations)", len(migs))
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
	for _, m := range migs[:80] {
		exec(m.sql)
		exec("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)", m.version, m.name)
	}
	exec(`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_old', 'Old', 'active', 0, 0)`)
	exec(`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_old', 'acc_old', 'Docs', 'docs', 0, 0)`)
	exec(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, etag, created_at, modified_at) VALUES
		('nod_f', 'acc_old', 'fld_old', NULL, 'f', 'f', 'file', '"cur"', 0, 0)`)
	for id, etag := range map[string]string{"ver_bad": "etg_x", "ver_ok": `"abc"`} {
		exec(`INSERT INTO versions (id, account_id, node_id, blob_id, size, etag, created_at, replaced_at)
			VALUES (?, 'acc_old', 'nod_f', 'blb_x', 1, ?, 0, 0)`, id, etag)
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
		if err := s.w.QueryRowContext(ctx, "SELECT etag FROM versions WHERE id = ?", id).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	if got := etag("ver_bad"); !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(got) {
		t.Errorf("fixed tag = %q, want a fresh quoted tag of 32 hex digits", got)
	}
	if got := etag("ver_ok"); got != `"abc"` {
		t.Errorf("quoted tag = %q, want it unchanged", got)
	}
	var n int
	if err := s.w.QueryRowContext(ctx, `SELECT COUNT(*) FROM versions WHERE etag NOT LIKE '"%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("versions with an unquoted tag = %d, %v; want 0", n, err)
	}
}
