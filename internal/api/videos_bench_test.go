// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// BenchmarkVideoLibraryAtLimit groups the whole set the limit allows: search candidates, the owner's reach checks,
// name parsing, grouping, the poster lookup and the poster images' own reach checks. Only fixture creation is untimed.
func BenchmarkVideoLibraryAtLimit(b *testing.B) {
	benchmarkVideoLibrary(b, videoLimit)
}

// BenchmarkVideoLibraryAt150 groups one and a half times the limit.
func BenchmarkVideoLibraryAt150(b *testing.B) {
	benchmarkVideoLibrary(b, videoLimit*3/2)
}

func benchmarkVideoLibrary(b *testing.B, count int) {
	ctx := b.Context()
	s := newAuthServer(b, nil)
	p, shows, movies := seedVideoLibrary(b, ctx, s, count)
	b.ReportAllocs()
	for b.Loop() {
		lib, err := s.readVideoLibrary(ctx, p, count)
		if err != nil {
			b.Fatal(err)
		}
		if lib.truncated || len(lib.shows) != shows || len(lib.movies) != movies {
			b.Fatalf("incomplete library: truncated=%t shows=%d want %d movies=%d want %d",
				lib.truncated, len(lib.shows), shows, len(lib.movies), movies)
		}
		for _, g := range lib.shows {
			if g.PosterNodeID == "" {
				b.Fatalf("show %q has no poster", g.Name)
			}
		}
		for _, g := range lib.movies {
			if g.PosterNodeID == "" {
				b.Fatalf("movie %q has no poster", g.Name)
			}
		}
	}
}

// seedVideoLibrary writes one team folder of shows and movies by SQL. It returns the account key principal and the
// number of show and movie groups the fixture must produce.
func seedVideoLibrary(b testing.TB, ctx context.Context, s *Server, count int) (*auth.Principal, int, int) {
	b.Helper()
	now := store.Now()
	acc := &store.Account{ID: id.New("acc"), Name: "Video", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now, TokensNotBefore: now}
	u := &store.User{ID: id.New("usr"), AccountID: acc.ID, Email: "owner@example.org", EmailKey: "owner@example.org", Role: auth.RoleOwner, Status: store.UserActive, CreatedAt: now, UpdatedAt: now}
	fld := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Videos", NameKey: "videos", CreatedAt: now, UpdatedAt: now}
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
	movies := count / 2
	shows := (count - movies) / 30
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
	stmt, err := tx.Prepare(`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, size, etag,
		created_at, modified_at, blob_id, mime_type, type_group) VALUES (?,?,?,?,?,?,?,?,?,0,0,NULL,?,?)`)
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()
	node := func(id, parent, name, kind, mime, group string) {
		b.Helper()
		size := 0
		etag := ""
		if kind == "file" {
			size, etag = 100, "e"
		}
		if _, err := stmt.Exec(id, acc.ID, fld.ID, parent, name, strings.ToLower(name), kind, size, etag, mime, group); err != nil {
			b.Fatal(err)
		}
	}
	var videoIDs []string
	for i := range shows {
		show := fmt.Sprintf("Show %03d", i)
		showID := fmt.Sprintf("nod_show_%06d", i)
		node(showID, root.ID, show, "dir", "", "")
		node(fmt.Sprintf("nod_showposter_%06d", i), showID, "poster.jpg", "file", "image/jpeg", "image")
		for season := 1; season <= 3; season++ {
			seasonID := fmt.Sprintf("nod_season_%06d_%d", i, season)
			node(seasonID, showID, fmt.Sprintf("Season %d", season), "dir", "", "")
			if season%2 == 1 {
				node(fmt.Sprintf("nod_seasonposter_%06d_%d", i, season), seasonID, "poster.jpg", "file", "image/jpeg", "image")
			}
			for episode := 1; episode <= 10; episode++ {
				vid := fmt.Sprintf("nod_episode_%06d_%d_%02d", i, season, episode)
				node(vid, seasonID, fmt.Sprintf("%s.S%02dE%02d.mkv", show, season, episode), "file", "video/x-matroska", "video")
				videoIDs = append(videoIDs, vid)
			}
		}
	}
	for i := range movies {
		title := fmt.Sprintf("Title %05d (2001)", i)
		movieID := fmt.Sprintf("nod_movie_%06d", i)
		node(movieID, root.ID, title, "dir", "", "")
		vid := fmt.Sprintf("nod_moviefile_%06d", i)
		node(vid, movieID, title+".mkv", "file", "video/x-matroska", "video")
		videoIDs = append(videoIDs, vid)
		if i%2 == 0 {
			node(fmt.Sprintf("nod_movieposter_%06d", i), movieID, "poster.jpg", "file", "image/jpeg", "image")
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	// The scan reads search's name rows, so index the videos as an upload would.
	tx, err = db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	index, err := tx.Prepare(`INSERT INTO search_names (node_id, account_id, kind, ext) VALUES (?,?,'file','mkv')`)
	if err != nil {
		b.Fatal(err)
	}
	defer index.Close()
	for _, vid := range videoIDs {
		if _, err := index.Exec(vid, acc.ID); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return &auth.Principal{Kind: auth.KindUser, AccountID: acc.ID, ID: u.ID, UserID: u.ID, Role: u.Role}, shows, movies
}
