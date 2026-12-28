// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestWebhookURLSetByMigrationKeepsRows: a database at migration 0077 with an endpoint opens with this binary; the endpoint
// survives and reads url_set_by and secret_set_by as NULL, so only created_by matches it in a hold.
func TestWebhookURLSetByMigrationKeepsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at77.db")
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 78 || migs[77].version != 78 {
		t.Fatalf("migration 78 is not in the embedded list (%d migrations)", len(migs))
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
	for _, m := range migs[:77] {
		exec(m.sql)
		exec("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, 0)", m.version, m.name)
	}
	exec(`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_old', 'Old', 'active', 0, 0)`)
	exec(`INSERT INTO webhook_endpoints (id, account_id, url, state, secret_enc, created_by, created_at, updated_at)
		VALUES ('whk_old', 'acc_old', 'https://hooks.example.com/in', 'active', x'01', 'key_old', 0, 0)`)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	got, err := s.WebhookEndpoint(ctx, "acc_old", "whk_old")
	if err != nil || got.CreatedBy != "key_old" || got.URLSetBy != "" || got.SecretSetBy != "" {
		t.Fatalf("migrated endpoint = %+v, %v", got, err)
	}
	var urlNull, secretNull bool
	if err := s.w.QueryRowContext(ctx, "SELECT url_set_by IS NULL, secret_set_by IS NULL FROM webhook_endpoints WHERE id = 'whk_old'").Scan(&urlNull, &secretNull); err != nil || !urlNull || !secretNull {
		t.Fatalf("url_set_by and secret_set_by are not both NULL on the old row (%v, %v, %v)", urlNull, secretNull, err)
	}
}
