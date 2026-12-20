// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// BenchmarkMusicLibrary50000 includes search candidates, the owner's reach checks,
// stored tag reads, album counts and sorting. Only fixture creation is untimed.
func BenchmarkMusicLibrary50000(b *testing.B) {
	benchmarkMusicLibrary(b, 50000)
}

func BenchmarkMusicLibraryAtLimit(b *testing.B) {
	benchmarkMusicLibrary(b, libraryLimit)
}

func benchmarkMusicLibrary(b *testing.B, count int) {
	ctx := b.Context()
	s := newAuthServer(b, nil)
	p := seedMusicLibrary(b, ctx, s, count, true)
	b.ReportAllocs()
	for b.Loop() {
		lib, err := s.readLibrary(ctx, p, count)
		if err != nil {
			b.Fatal(err)
		}
		if lib.truncated || lib.pending != 0 || len(lib.byKind["albums"]()) != count/10 {
			b.Fatal("incomplete library")
		}
	}
}

func seedMusicLibrary(b testing.TB, ctx context.Context, s *Server, count int, ready bool) *auth.Principal {
	b.Helper()
	now := store.Now()
	acc := &store.Account{ID: id.New("acc"), Name: "Music", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now, TokensNotBefore: now}
	u := &store.User{ID: id.New("usr"), AccountID: acc.ID, Email: "owner@example.org", EmailKey: "owner@example.org", Role: auth.RoleOwner, Status: store.UserActive, CreatedAt: now, UpdatedAt: now}
	fld := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Music", NameKey: "music", CreatedAt: now, UpdatedAt: now}
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		if err := tx.InsertUser(ctx, u); err != nil {
			return err
		}
		return tx.InsertFolder(ctx, fld, u.ID)
	}); err != nil {
		b.Fatal(err)
	}
	root, err := s.store.RootNode(ctx, acc.ID, fld.ID)
	if err != nil {
		b.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.cfg.Store.Path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	must := func(q string, args ...any) {
		if _, err := tx.Exec(q, args...); err != nil {
			b.Fatal(err)
		}
	}
	must(`CREATE TEMP TABLE songs AS WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM seq WHERE i+1<?)
		SELECT i,printf('nod_%026d',i) AS node,printf('blb_%026d',i) AS blob,printf('song %05d.flac',i) AS name FROM seq`, count)
	must(`INSERT INTO blobs(id,account_id,size,sha256,state,created_at)
		SELECT blob,?,100,'','live',0 FROM songs`, acc.ID)
	must(`INSERT INTO nodes(id,account_id,folder_id,parent_id,name,name_key,kind,size,etag,created_at,modified_at,blob_id,mime_type,type_group)
		SELECT node,?,?,?,name,name,'file',100,'e',0,0,blob,'audio/flac','audio' FROM songs`, acc.ID, fld.ID, root.ID)
	must(`INSERT INTO search_names(node_id,account_id,kind,ext) SELECT node,?,'file','flac' FROM songs`, acc.ID)
	if ready {
		must(`INSERT INTO derived(id,account_id,blob_id,kind,converter,state,created_at,last_used_at)
		SELECT 'drv_'||i,?,blob,'audio_tags',?,'ready',0,0 FROM songs`, acc.ID, s.derivedPool.TagsConverter())
		must(`INSERT INTO audio_tags(blob_id,account_id,title,artist,album,genres,year,track_no)
		SELECT blob,?,name,'Artist '||(i/100),'Album '||(i/10),'Rock',2000+i/10%20,i%10+1 FROM songs`, acc.ID)
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return &auth.Principal{Kind: auth.KindUser, AccountID: acc.ID, ID: u.ID, UserID: u.ID, Role: u.Role}
}
