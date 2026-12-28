// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// moveLibraryClock gives the server a clock the test moves with the returned function.
func moveLibraryClock(s *Server) func(time.Duration) {
	base := time.Now()
	var offset atomic.Int64
	s.libraryClock = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	return func(d time.Duration) { offset.Add(int64(d)) }
}

const musicAlbumQuery = "album_artist=Band&album=Record"

func addCachedSong(t *testing.T, s *Server, key, fld, path string) nodeJSON {
	t.Helper()
	n := putImage(t, s, key, fld, path, "audio/flac", flacWithComments("ARTIST=Band", "ALBUM=Record", "GENRE=Jazz"))
	waitTags(t, s, key, n.ID)
	return n
}

func TestMusicLibraryOpenUsesScanForAMinute(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	move := moveLibraryClock(s)
	addCachedSong(t, s, key, fld.ID, "/one.flac")
	if got := libraryResult(t, call(t, s, "GET", libraryPath+"group=albums", key, nil)); len(got.Groups) != 1 {
		t.Fatalf("albums %+v", got)
	}
	added := addCachedSong(t, s, key, fld.ID, "/two.flac")
	move(59 * time.Second)
	if got := libraryResult(t, call(t, s, "GET", libraryPath+musicAlbumQuery, key, nil)); len(got.Tracks) != 1 {
		t.Fatalf("open within a minute lists %d tracks, want 1", len(got.Tracks))
	}
	move(2 * time.Second)
	got := libraryResult(t, call(t, s, "GET", libraryPath+musicAlbumQuery, key, nil))
	if len(got.Tracks) != 2 {
		t.Fatalf("open after a minute lists %d tracks, want 2", len(got.Tracks))
	}
	found := false
	for _, tr := range got.Tracks {
		found = found || tr.Node.ID == added.ID
	}
	if !found {
		t.Fatal("the new song is missing after the cache expired")
	}
}

func TestMusicLibraryOpenLeavesOutASongTrashedAfterTheList(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	moveLibraryClock(s)
	addCachedSong(t, s, key, fld.ID, "/one.flac")
	gone := addCachedSong(t, s, key, fld.ID, "/two.flac")
	libraryResult(t, call(t, s, "GET", libraryPath+"group=albums", key, nil))
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+gone.ID, key, nil), 204)
	got := libraryResult(t, call(t, s, "GET", libraryPath+musicAlbumQuery, key, nil))
	if len(got.Tracks) != 1 || got.Tracks[0].Node.ID == gone.ID {
		t.Fatalf("open lists %+v", got.Tracks)
	}
}

func TestMusicLibraryCacheIsPerScope(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	runThumbnails(t, s)
	moveLibraryClock(s)
	fx.setPerm(t, fx.a.ID, fx.ann.ID, store.RoleViewer)
	visible := addCachedSong(t, s, fx.key, fx.fld.ID, "/a/one.flac")
	addCachedSong(t, s, fx.key, fx.fld.ID, "/other.flac")
	if got := libraryResult(t, call(t, s, "GET", libraryPath+"group=albums", fx.key, nil)); got.Groups[0].TrackCount != 2 {
		t.Fatalf("account key albums %+v", got.Groups)
	}
	got := libraryResult(t, callSession(t, s, fx.annSess, "GET", libraryPath+musicAlbumQuery, nil))
	if len(got.Tracks) != 1 || got.Tracks[0].Node.ID != visible.ID {
		t.Fatalf("ann sees %+v", got.Tracks)
	}
	// ann's list fills her own entry; bob, who has no grant, opens the same album and sees none of it.
	libraryResult(t, callSession(t, s, fx.annSess, "GET", libraryPath+"group=albums", nil))
	if got := libraryResult(t, callSession(t, s, fx.bobSess, "GET", libraryPath+musicAlbumQuery, nil)); len(got.Tracks) != 0 {
		t.Fatalf("bob sees %+v", got.Tracks)
	}
	s.musicCache.mu.Lock()
	entries := len(s.musicCache.m)
	s.musicCache.mu.Unlock()
	if entries != 3 {
		t.Fatalf("%d cache entries for key, ann and bob, want 3", entries)
	}
}

func TestVideoLibraryShowOpenUsesScanForAMinute(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	move := moveLibraryClock(s)
	mkdirs(t, s, key, fld.ID, "/Show/Season 1")
	putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E01.mkv")
	if got := getVideos(t, s, key, "group=shows"); len(got.Groups) != 1 {
		t.Fatalf("shows %+v", got.Groups)
	}
	putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E02.mkv")
	move(59 * time.Second)
	if got := getVideos(t, s, key, "show=Show"); len(got.Seasons) != 1 || len(got.Seasons[0].Episodes) != 1 {
		t.Fatalf("open within a minute: %+v", got.Seasons)
	}
	move(2 * time.Second)
	if got := getVideos(t, s, key, "show=Show"); len(got.Seasons) != 1 || len(got.Seasons[0].Episodes) != 2 {
		t.Fatalf("open after a minute: %+v", got.Seasons)
	}
}

func TestLibraryCacheHoldsAtMostEightEntries(t *testing.T) {
	t.Parallel()
	var c libraryCache[int]
	now := time.Now()
	for i := range 9 {
		c.put("k"+strconv.Itoa(i), i, now.Add(time.Duration(i)*time.Second))
	}
	at := now.Add(10 * time.Second)
	if _, ok := c.get("k0", at); ok {
		t.Fatal("the oldest entry survived the ninth insert")
	}
	for i := 1; i < 9; i++ {
		if v, ok := c.get("k"+strconv.Itoa(i), at); !ok || v != i {
			t.Fatalf("k%d = %d, %v", i, v, ok)
		}
	}
	if _, ok := c.get("k8", now.Add(8*time.Second+libraryCacheTTL)); ok {
		t.Fatal("an entry older than the TTL was served")
	}
	// Expired entries go first: after the TTL a new key evicts them, not a live one.
	late := now.Add(libraryCacheTTL + 8*time.Second)
	c.put("fresh", 99, late)
	if v, ok := c.get("fresh", late); !ok || v != 99 || len(c.m) > libraryCacheMax {
		t.Fatalf("fresh = %d, %v, %d entries", v, ok, len(c.m))
	}
}
