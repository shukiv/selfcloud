// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigration0071KeepsExistingAudioTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "before.db")
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", dsn(path, []string{"busy_timeout(10000)", "foreign_keys(1)", "journal_mode(WAL)"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	if _, err := old.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migs[:70] {
		if _, err := old.ExecContext(ctx, m.sql); err != nil {
			t.Fatalf("migration %03d: %v", m.version, err)
		}
		if _, err := old.ExecContext(ctx, `INSERT INTO schema_migrations (version,name,applied_at) VALUES (?,?,0)`, m.version, m.name); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO accounts (id,name,status,created_at,updated_at) VALUES ('acc_before','Before','active',0,0)`,
		`INSERT INTO blobs (id,account_id,size,sha256,state,created_at) VALUES ('blb_before','acc_before',1,'00','live',0)`,
		`INSERT INTO audio_tags (blob_id,account_id,title,artist,album,duration_ms) VALUES ('blb_before','acc_before','Keep','Artist','Album',10)`,
	} {
		if _, err := old.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.r.QueryContext(ctx, `SELECT title,album_artist,genres,track_no,track_total,disc_no,disc_total,year FROM audio_tags WHERE blob_id='blb_before'`)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if !got.Next() {
		t.Fatal("existing audio tag row is missing")
	}
	var title, albumArtist, genres string
	var track, trackTotal, disc, discTotal, year int
	if err := got.Scan(&title, &albumArtist, &genres, &track, &trackTotal, &disc, &discTotal, &year); err != nil {
		t.Fatal(err)
	}
	if title != "Keep" || albumArtist != "" || genres != "" || track != 0 || trackTotal != 0 || disc != 0 || discTotal != 0 || year != 0 {
		t.Fatalf("migrated row: %q %q %q %d/%d %d/%d %d", title, albumArtist, genres, track, trackTotal, disc, discTotal, year)
	}
}
