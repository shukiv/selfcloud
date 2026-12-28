// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

const libraryPath = "/api/v1/media/library?"

type libraryResponse struct {
	Groups    []musicGroup   `json:"groups"`
	Tracks    []libraryTrack `json:"tracks"`
	Truncated bool           `json:"truncated"`
	Pending   int            `json:"pending"`
}

func libraryResult(t *testing.T, rec *httptest.ResponseRecorder) libraryResponse {
	t.Helper()
	wantStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("library response is cacheable")
	}
	return decode[libraryResponse](t, rec)
}

func TestMusicLibraryGrouping(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	add := func(name string, entries ...string) string {
		song := putImage(t, s, key, fld.ID, "/"+name+".flac", "audio/flac", flacWithComments(entries...))
		waitTags(t, s, key, song.ID)
		return song.ID
	}
	a := add("a", "ARTIST=Alice", "ALBUMARTIST=Various Artists", "ALBUM=Mix", "GENRE=Rock", "GENRE=Jazz", "DATE=2024", "TRACKNUMBER=2", "LYRICS=private lyric")
	b := add("b", "ARTIST=Bob", "ALBUMARTIST=various   artists", "ALBUM=MIX", "GENRE=Rock", "TRACKNUMBER=1")
	add("c", "ARTIST=Band 10", "ALBUM=Mix", "GENRE=Rock", "DATE=2001")
	add("d", "ARTIST=Band 2", "ALBUM=Z", "DATE=1980")
	add("e", "ARTIST=Band 2", "ALBUM=A", "DATE=1990")
	add("f", "ARTIST=Band 2")
	add("empty", "TITLE=No artist")
	pic := putImage(t, s, key, fld.ID, "/cover.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	waitTags(t, s, key, pic.ID)
	get := func(query string) libraryResponse {
		rec := call(t, s, "GET", libraryPath+query, key, nil)
		if strings.Contains(rec.Body.String(), "private lyric") {
			t.Fatal("library disclosed lyrics")
		}
		return libraryResult(t, rec)
	}
	artists := get("group=artists")
	wantArtists := []musicGroup{
		{Name: "Artist One", TrackCount: 1, AlbumCount: 1, CoverNodeID: pic.ID},
		{Name: "Band 2", TrackCount: 3, AlbumCount: 2},
		{Name: "Band 10", TrackCount: 1, AlbumCount: 1},
		{Name: "Unknown artist", TrackCount: 1},
		{Name: "Various Artists", TrackCount: 2, AlbumCount: 1},
	}
	if artists.Pending != 0 || !reflect.DeepEqual(artists.Groups, wantArtists) {
		t.Fatalf("artists %+v", artists)
	}
	albums := get("group=albums").Groups
	if len(albums) != 5 || albums[0].CoverNodeID != pic.ID ||
		albums[1].Name != "Z" || albums[2].Name != "A" ||
		albums[3].Name != "Mix" || albums[3].AlbumArtist != "Band 10" ||
		albums[4].Name != "Mix" || albums[4].TrackCount != 2 ||
		albums[4].AlbumArtist != "Various Artists" || albums[4].Year != 2024 {
		t.Fatalf("albums %+v", albums)
	}
	genres := get("group=genres").Groups
	if !reflect.DeepEqual(genres, []musicGroup{{Name: "Jazz", TrackCount: 1, AlbumCount: 1}, {Name: "Rock", TrackCount: 3, AlbumCount: 2}}) {
		t.Fatalf("genres %+v", genres)
	}
	tracks := get("album=mix&album_artist=VARIOUS+artists").Tracks
	if len(tracks) != 2 || tracks[0].Node.ID != b || tracks[1].Node.ID != a || tracks[1].Tags.Artist != "Alice" || !tracks[1].Tags.HasLyrics || tracks[1].Tags.State != "ready" {
		t.Fatalf("album tracks %+v", tracks)
	}
	if len(get("genre=Rock").Tracks) != 3 || len(get("artist=Band+2").Tracks) != 3 || len(get("group=artists&artist=Unknown+artist").Tracks) != 1 {
		t.Fatal("wrong track membership")
	}
	for _, q := range []string{"", "group=artist", "artist=", "album=x", "album_artist=y", "group=albums&artist=z", "artist=a&artist=b", "artist=a&genre=b", "genre=%00", "artist=%FF"} {
		wantError(t, call(t, s, "GET", libraryPath+q, key, nil), 400, apierr.InvalidRequest)
	}
}

func TestMusicLibraryVisibilityAndLimit(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	runThumbnails(t, s)
	fx.setPerm(t, fx.a.ID, fx.ann.ID, store.RoleViewer)
	add := func(path string) nodeJSON {
		n := putImage(t, s, fx.key, fx.fld.ID, path, "audio/flac", flacWithComments("ARTIST=Band", "ALBUM=Record", "GENRE=Jazz"))
		waitTags(t, s, fx.key, n.ID)
		return n
	}
	visible := add("/a/one.flac")
	add("/other.flac")
	trashed := add("/a/gone.flac")
	add("/a/b/nested.flac")
	for _, node := range []string{trashed.ID, fx.b.ID} {
		wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+node, fx.key, nil), 204)
	}
	get := func(q string) libraryResponse {
		return libraryResult(t, callSession(t, s, fx.annSess, "GET", libraryPath+q, nil))
	}
	for _, q := range []string{"group=artists", "group=albums", "group=genres"} {
		if got := get(q); len(got.Groups) != 1 || got.Groups[0].TrackCount != 1 || got.Pending != 0 {
			t.Fatalf("%s: %+v", q, got)
		}
	}
	for _, q := range []string{"artist=Band", "album_artist=Band&album=Record", "genre=Jazz"} {
		if got := get(q); len(got.Tracks) != 1 || got.Tracks[0].Node.ID != visible.ID {
			t.Fatalf("%s: %+v", q, got)
		}
	}
	if got := libraryResult(t, call(t, s, "GET", libraryPath+"group=artists", fx.key, nil)); len(got.Groups) != 1 || got.Groups[0].TrackCount != 2 {
		t.Fatalf("account key: %+v", got)
	}
	other := newFolder(t, s, fx.key, fx.acc.ID, "Other")
	tok := mintToken(t, s, fx.key, fx.acc.ID, other.ID, "")
	if got := libraryResult(t, call(t, s, "GET", libraryPath+"group=artists", tok, nil)); len(got.Groups) != 0 {
		t.Fatalf("token: %+v", got)
	}
	// A pending song behind the grant must not affect the visible count.
	wantStatus(t, patchSettings(t, s, fx.admin, map[string]any{"media.library_scan": false}), 200)
	hidden := putImage(t, s, fx.key, fx.fld.ID, "/pending.flac", "audio/flac", flacWithComments("TITLE=Pending"))
	wantStatus(t, patchSettings(t, s, fx.admin, map[string]any{"media.library_scan": true}), 200)
	if got := get("group=artists"); got.Pending != 0 || len(got.Groups) != 1 {
		t.Fatalf("hidden pending song: %+v", got)
	}
	s.bg.Wait() // the reads are queued after the answer, in the background
	n, err := s.store.Node(t.Context(), fx.acc.ID, hidden.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ans, err := s.derivedPool.PeekTags(t.Context(), fx.acc.ID, n.BlobID); err != nil || ans.State == "" {
		t.Fatalf("account backlog skipped a song: %+v %v", ans, err)
	}
	s.libraryLimit = 1
	if got := get("group=artists"); got.Truncated || len(got.Groups) != 1 {
		t.Fatalf("hidden files counted against cap: %+v", got)
	}
	for _, q := range []string{"group=artists", "artist=Band"} {
		if got := libraryResult(t, call(t, s, "GET", libraryPath+q, fx.key, nil)); !got.Truncated || len(got.Groups)+len(got.Tracks) != 0 {
			t.Fatalf("limit: %+v", got)
		}
	}
}

func TestMusicLibraryRefusesVisitor(t *testing.T) {
	parallelUnlessRace(t)
	fx := newAnyoneFixture(t)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	_, secret := fx.makeAnyone(t, song.ID, nil)
	visitor := fx.visitAnyone(t, secret, "")
	wantError(t, call(t, fx.s, "GET", libraryPath+"group=artists", visitor, nil), 403, apierr.Forbidden)
}

func TestMusicLibraryBulkLimit(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, nil)
	p := seedMusicLibrary(t, t.Context(), s, 520, false)
	lib, err := s.readLibrary(t.Context(), p, 520)
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.reads) != 500 || lib.pending != 520 {
		t.Fatalf("read candidates %d pending %d", len(lib.reads), lib.pending)
	}
}

func TestMusicLibraryLiveSwitchAndFullUploadQueue(t *testing.T) {
	parallelUnlessRace(t)
	// A queue of 2 keeps one place for bulk reads (three quarters, at least one place left for thumbnails).
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Derived.Queue = 2 })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Music")
	fld := newFolder(t, s, key, acc.ID, "Songs")
	check := func(id, want string) {
		t.Helper()
		n, err := s.store.Node(t.Context(), acc.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		ans, err := s.derivedPool.PeekTags(t.Context(), acc.ID, n.BlobID)
		if err != nil || ans.State != want {
			t.Fatalf("read %s = %+v, %v, want %q", id, ans, err, want)
		}
	}
	upload := func(name string) string {
		upl := uploadID(t, createUpload(t, s, key, 3, md("folder", fld.ID, "name", name, "mime_type", "audio/mpeg")))
		rec := piece(t, s, key, upl, 0, "abc", nil)
		wantStatus(t, rec, 204)
		return rec.Header().Get(nodeHeader)
	}
	check(upload("first.mp3"), store.DerivedPending)
	check(upload("full.mp3"), "")
	s = newAuthServer(t, &mail.Recorder{})
	admin = adminKey(t, s)
	acc, key = newAccount(t, s, admin, "Music")
	fld = newFolder(t, s, key, acc.ID, "Songs")
	toggle := func(on bool) {
		wantStatus(t, patchSettings(t, s, admin, map[string]any{"media.library_scan": on}), 200)
	}
	move := moveLibraryClock(s)
	toggle(false)
	unread := upload("off.mp3")
	old := putImage(t, s, key, fld.ID, "/old.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	withPreviousRead(t, s, acc.ID, old.ID, "Previous")
	get := func() libraryResponse {
		return libraryResult(t, call(t, s, "GET", libraryPath+"artist=Unknown+artist", key, nil))
	}
	got := get()
	if got.Pending != 1 || len(got.Tracks) != 2 || got.Tracks[0].Tags.Title != "Previous" && got.Tracks[1].Tags.Title != "Previous" {
		t.Fatalf("scan off: %+v", got)
	}
	s.bg.Wait() // anything a call queued is queued by now
	check(unread, "")
	check(old.ID, "")
	toggle(true)
	wantStatus(t, rawCall(t, s, "HEAD", libraryPath+"group=artists", key, "", nil), 200)
	s.bg.Wait()
	check(unread, "")
	// An open served from a scan under a minute old queues nothing: the scan that filled the cache queued its reads.
	move(libraryCacheTTL + time.Second)
	get()
	s.bg.Wait() // the reads are queued after the answer, in the background
	check(unread, store.DerivedPending)
	check(old.ID, store.DerivedPending)
	// The groups are search's candidates: with search off the library is off too.
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"search.enabled": false}), 200)
	wantError(t, call(t, s, "GET", libraryPath+"group=artists", key, nil), 404, apierr.NotFound)
}

func TestMusicLibraryTracksLeaveOutASongTrashedAfterTheScan(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, nil)
	ctx := t.Context()
	p := seedMusicLibrary(t, ctx, s, 10, true)
	lib, err := s.readLibrary(ctx, p, 10)
	if err != nil {
		t.Fatal(err)
	}
	album := libraryQuery{"albums", covers.Key("Artist 0", "Album 0")}
	tracks, err := s.libraryTracks(ctx, p, lib, album)
	if err != nil || len(tracks) != 10 {
		t.Fatalf("before the trash: %d tracks, %v", len(tracks), err)
	}
	gone := tracks[3].Node.ID
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		return tx.TrashNode(ctx, p.AccountID, gone, p.UserID, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	tracks, err = s.libraryTracks(ctx, p, lib, album)
	if err != nil || len(tracks) != 9 {
		t.Fatalf("after the trash: %d tracks, %v", len(tracks), err)
	}
	for _, tr := range tracks {
		if tr.Node.ID == gone {
			t.Fatal("a song trashed after the scan is listed")
		}
	}
}

func TestMusicLibraryAnswersBeforeQueueingReads(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Music")
	fld := newFolder(t, s, key, acc.ID, "Songs")
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"media.library_scan": false}), 200)
	var blobs []string
	for _, name := range []string{"/one.mp3", "/two.mp3", "/three.mp3"} {
		n := putImage(t, s, key, fld.ID, name, "audio/mpeg", audioFixture(t, "tag24.mp3"))
		node, err := s.store.Node(t.Context(), acc.ID, n.ID)
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, node.BlobID)
	}
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"media.library_scan": true}), 200)
	queueing, release := make(chan struct{}, 1), make(chan struct{})
	s.libraryReadHook = func() {
		select {
		case queueing <- struct{}{}:
		default:
		}
		<-release
	}
	requests := make(chan context.Context, 2)
	opened, closed := make(chan struct{}, 4), make(chan struct{}, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Context()
		s.Handler().ServeHTTP(w, r)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened <- struct{}{}
		case http.StateClosed:
			closed <- struct{}{}
		}
	}
	srv.Start()
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer srv.Close()
	defer releaseOnce() // before Close, which waits for a held request
	// One connection, kept alive, as a reverse proxy keeps one: the second request can only use the first one's.
	tr := &http.Transport{MaxConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	get := func(what string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+libraryPath+"group=artists", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: no answer while a queued read is held: %v", what, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("%s: the answer waited for the queued reads: %v", what, err)
		}
		var got libraryResponse
		if err := json.Unmarshal(body, &got); err != nil || resp.StatusCode != 200 || got.Pending != 3 || len(got.Groups) != 1 {
			t.Fatalf("%s: answer %d %s: %v", what, resp.StatusCode, body, err)
		}
	}
	wait := func(c <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(30 * time.Second):
			t.Fatal(what)
		}
	}
	// The whole body arrives while the queued read is still held.
	get("first request")
	wait(queueing, "no read was queued after the answer")
	// That read is still held, yet the handler has returned: the same connection answers the next request.
	get("second request on the same connection")
	if len(opened) != 1 {
		t.Fatalf("%d connections, want the one kept alive", len(opened))
	}
	// The client closes the connection; the reads both requests started are still queued.
	tr.CloseIdleConnections()
	wait(closed, "the server did not see the client leave")
	for range 2 {
		wait((<-requests).Done(), "a request's context is still live after the client left")
	}
	releaseOnce()
	srv.Close()
	s.bg.Wait()
	for _, blob := range blobs {
		if ans, err := s.derivedPool.PeekTags(t.Context(), acc.ID, blob); err != nil || ans.State != store.DerivedPending {
			t.Fatalf("read of %s = %+v, %v after the client left", blob, ans, err)
		}
	}
}
