// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/store"
)

const videosPath = "/api/v1/media/videos?"

type videoGroupJSON struct {
	Name         string   `json:"name"`
	SeasonCount  int      `json:"season_count"`
	EpisodeCount int      `json:"episode_count"`
	Year         int      `json:"year"`
	NodeID       string   `json:"node_id"`
	CopyIDs      []string `json:"copy_ids"`
	PosterNodeID string   `json:"poster_node_id"`
}

type episodeJSON struct {
	Node        nodeJSON   `json:"node"`
	Season      int        `json:"season"`
	Episode     int        `json:"episode"`
	LastEpisode int        `json:"last_episode"`
	Title       string     `json:"title"`
	Copies      []nodeJSON `json:"copies"`
}

type seasonJSON struct {
	Season   int           `json:"season"`
	Episodes []episodeJSON `json:"episodes"`
}

type videoResponse struct {
	Groups    []videoGroupJSON `json:"groups"`
	Seasons   []seasonJSON     `json:"seasons"`
	Truncated bool             `json:"truncated"`
}

func videoResult(t *testing.T, rec *httptest.ResponseRecorder) videoResponse {
	t.Helper()
	wantStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("video library response is cacheable")
	}
	return decode[videoResponse](t, rec)
}

func getVideos(t *testing.T, s *Server, cred, query string) videoResponse {
	t.Helper()
	return videoResult(t, call(t, s, "GET", videosPath+query, cred, nil))
}

func getVideosSession(t *testing.T, s *Server, sess testSession, query string) videoResponse {
	t.Helper()
	return videoResult(t, callSession(t, s, sess, "GET", videosPath+query, nil))
}

// putVideo writes a file whose name makes it a video while its bytes are a real image, so the test can ask the
// thumbnail route for it without an ffmpeg child.
func putVideo(t *testing.T, s *Server, cred, fld, p string) nodeJSON {
	t.Helper()
	return putImage(t, s, cred, fld, p, "image/png", pngBytes(t, 40, 40))
}

// putPoster writes a poster image the thumbnail route can decode.
func putPoster(t *testing.T, s *Server, cred, fld, p string) nodeJSON {
	t.Helper()
	return putImage(t, s, cred, fld, p, "image/jpeg", pngBytes(t, 40, 40))
}

func TestVideoLibraryGrouping(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	dir := func(p string) { mkdirs(t, s, key, fld.ID, p) }
	file := func(p string) nodeJSON { return putVideo(t, s, key, fld.ID, p) }
	dir("/Shows/Show One/Season 1")
	dir("/Shows/Show One/Season 2")
	dir("/Shows/Show One/Specials")
	file("/Shows/Show One/Season 1/Show One.S01E01.Pilot.mkv")
	file("/Shows/Show One/Season 1/Show One.S01E01.Pilot.720p.mkv")
	file("/Shows/Show One/Season 1/Show One.S01E02.mkv")
	file("/Shows/Show One/Season 1/Show One.S01E03E04.mkv")
	file("/Shows/Show One/Season 2/Show One.S02E01.mkv")
	file("/Shows/Show One/Specials/Show One.S00E01.mkv")
	dir("/Movies")
	file("/Movies/Party (2019).mp4")
	dir("/Movies/The Film (2001)")
	file("/Movies/The Film (2001)/movie.mkv")
	dir("/Movies/One Film (2002)")
	file("/Movies/One Film (2002)/One Film.mkv")
	file("/Movies/One Film (2002)/sample.mkv")
	dir("/Movies/Parts (2003)")
	file("/Movies/Parts (2003)/part one.mkv")
	file("/Movies/Parts (2003)/part two.mkv")

	shows := getVideos(t, s, key, "group=shows")
	if len(shows.Groups) != 1 || shows.Groups[0].Name != "Show One" ||
		shows.Groups[0].SeasonCount != 3 || shows.Groups[0].EpisodeCount != 5 {
		t.Fatalf("shows %+v", shows.Groups)
	}
	movies := getVideos(t, s, key, "group=movies")
	byName := map[string]videoGroupJSON{}
	for _, g := range movies.Groups {
		byName[g.Name] = g
	}
	if len(movies.Groups) != 3 || byName["Party"].Year != 2019 || byName["The Film"].Year != 2001 || byName["One Film"].Year != 2002 {
		t.Fatalf("movies %+v", movies.Groups)
	}
	if _, ok := byName["Parts"]; ok {
		t.Fatal("a Title (Year) folder of parts is still a movie")
	}
	// The show's rows: Specials last, a multi-episode row, and duplicates as one row with copies.
	seasons := getVideos(t, s, key, url.Values{"show": {"Show One"}}.Encode()).Seasons
	if len(seasons) != 3 || seasons[0].Season != 1 || seasons[1].Season != 2 || seasons[2].Season != 0 {
		t.Fatalf("seasons %+v", seasons)
	}
	if len(seasons[0].Episodes) != 3 {
		t.Fatalf("season one episodes %+v", seasons[0].Episodes)
	}
	first := seasons[0].Episodes[0]
	if first.Episode != 1 || len(first.Copies) != 1 || first.Title != "Pilot" {
		t.Fatalf("duplicate row %+v", first)
	}
	multi := seasons[0].Episodes[2]
	if multi.Episode != 3 || multi.LastEpisode != 4 {
		t.Fatalf("multi-episode row %+v", multi)
	}
}

func TestVideoLibraryQueryValidation(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, _ := uploadSetup(t)
	for _, q := range []string{"", "group=show", "group=shows&show=One", "group=shows&group=movies",
		"show=One&show=Two", "show=%00", "show=+", "show=%FF", "artist=One", "group=%FF"} {
		wantError(t, call(t, s, "GET", videosPath+q, key, nil), 400, apierr.InvalidRequest)
	}
	if got := getVideos(t, s, key, "group=shows"); len(got.Groups) != 0 || got.Truncated {
		t.Fatalf("empty shows %+v", got)
	}
	if got := getVideos(t, s, key, "group=movies"); len(got.Groups) != 0 || got.Truncated {
		t.Fatalf("empty movies %+v", got)
	}
	if got := getVideos(t, s, key, url.Values{"show": {"Unknown"}}.Encode()); len(got.Seasons) != 0 {
		t.Fatalf("unknown show %+v", got.Seasons)
	}
}

func TestVideoLibraryLimit(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	mkdirs(t, s, key, fld.ID, "/Show/Season 1")
	putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E01.mkv")
	putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E02.mkv")
	s.videoLimit = 1
	for _, q := range []string{"group=shows", "group=movies", url.Values{"show": {"Show"}}.Encode()} {
		got := getVideos(t, s, key, q)
		if !got.Truncated || len(got.Groups)+len(got.Seasons) != 0 {
			t.Fatalf("%s: %+v", q, got)
		}
	}
}

func TestVideoLibraryVisibility(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	runThumbnails(t, s)
	mkdirs(t, s, fx.key, fx.fld.ID, "/a/b/Inside/Season 1")
	putVideo(t, s, fx.key, fx.fld.ID, "/a/b/Inside/Season 1/Inside.S01E01.mkv")
	mkdirs(t, s, fx.key, fx.fld.ID, "/a/c/Outside/Season 1")
	putVideo(t, s, fx.key, fx.fld.ID, "/a/c/Outside/Season 1/Outside.S01E01.mkv")
	gone := mkdirs(t, s, fx.key, fx.fld.ID, "/a/b/Gone Show")
	mkdirs(t, s, fx.key, fx.fld.ID, "/a/b/Gone Show/Season 1")
	putVideo(t, s, fx.key, fx.fld.ID, "/a/b/Gone Show/Season 1/Gone Show.S01E01.mkv")
	fx.setPerm(t, fx.b.ID, fx.ann.ID, store.RoleViewer)

	if got := getVideos(t, s, fx.key, "group=shows"); len(got.Groups) != 3 {
		t.Fatalf("account key before the trash: %+v", got.Groups)
	}
	if got := getVideosSession(t, s, fx.annSess, "group=shows"); len(got.Groups) != 2 || got.Groups[0].Name != "Gone Show" && got.Groups[1].Name != "Gone Show" {
		t.Fatalf("ann: %+v", got.Groups)
	}
	tok := mintToken(t, s, fx.key, fx.acc.ID, fx.fld.ID, fx.ann.ID)
	if got := getVideos(t, s, tok, "group=shows"); len(got.Groups) != 2 {
		t.Fatalf("delegated token: %+v", got.Groups)
	}
	other := newFolder(t, s, fx.key, fx.acc.ID, "Other")
	if got := getVideos(t, s, mintToken(t, s, fx.key, fx.acc.ID, other.ID, ""), "group=shows"); len(got.Groups) != 0 {
		t.Fatalf("token elsewhere: %+v", got.Groups)
	}
	// A trashed subtree is hidden from the scan.
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+gone.ID, fx.key, nil), 204)
	if got := getVideos(t, s, fx.key, "group=shows"); len(got.Groups) != 2 {
		t.Fatalf("account key after the trash: %+v", got.Groups)
	}
	// A staged space is hidden too.
	staged := newFolder(t, s, fx.key, fx.acc.ID, "Staged")
	mkdirs(t, s, fx.key, staged.ID, "/Staged Show/Season 1")
	putVideo(t, s, fx.key, staged.ID, "/Staged Show/Season 1/Staged Show.S01E01.mkv")
	stageFolder(t, s, fx.acc.ID, staged.ID)
	if got := getVideos(t, s, fx.key, "group=shows"); len(got.Groups) != 2 {
		t.Fatalf("staged space reached the scan: %+v", got.Groups)
	}
	// The groups are search's candidates: with search off the library is off too.
	wantStatus(t, patchSettings(t, s, fx.admin, map[string]any{"search.enabled": false}), 200)
	wantError(t, call(t, s, "GET", videosPath+"group=shows", fx.key, nil), 404, apierr.NotFound)
}

func TestVideoLibraryRefusesVisitor(t *testing.T) {
	parallelUnlessRace(t)
	fx := newAnyoneFixture(t)
	video := putVideo(t, fx.s, fx.key, fx.fld.ID, "/clip.mp4")
	_, secret := fx.makeAnyone(t, video.ID, nil)
	visitor := fx.visitAnyone(t, secret, "")
	wantError(t, call(t, fx.s, "GET", videosPath+"group=shows", visitor, nil), 403, apierr.Forbidden)
}

func TestVideoLibraryHidesUnreachedFolderNames(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	showFolder := mkdirs(t, s, fx.key, fx.fld.ID, "/Secret Show")
	seasonFolder := mkdirs(t, s, fx.key, fx.fld.ID, "/Secret Show/Season 1")
	episode := putVideo(t, s, fx.key, fx.fld.ID, "/Secret Show/Season 1/S01E02.mkv")
	mkdirs(t, s, fx.key, fx.fld.ID, "/Secret (2019)")
	movie := putVideo(t, s, fx.key, fx.fld.ID, "/Secret (2019)/movie.mkv")
	// ann reaches only the two files.
	fx.setPerm(t, episode.ID, fx.ann.ID, store.RoleViewer)
	fx.setPerm(t, movie.ID, fx.ann.ID, store.RoleViewer)
	// bob reaches only the season folder; its parent, the show folder, stays out of reach.
	fx.setPerm(t, seasonFolder.ID, fx.bob.ID, store.RoleViewer)
	// The controls: the whole team root, and the show folder alone.
	full, fullSess := verifiedUser(t, s, fx.key, fx.acc.ID, "full@example.com")
	fx.setPerm(t, fx.rootOf(t, fx.fld.ID), full.ID, store.RoleViewer)
	showUser, showSess := verifiedUser(t, s, fx.key, fx.acc.ID, "show@example.com")
	fx.setPerm(t, showFolder.ID, showUser.ID, store.RoleViewer)

	// A token for a member who reaches everything, confined to the season folder: the show folder lies outside it.
	scoped := mintFor(t, s, fx.key, fx.acc.ID, map[string]any{"folders": []string{fx.fld.ID}, "node": seasonFolder.ID,
		"user": full.ID})
	for _, q := range []string{"group=shows", "group=movies"} {
		rec := call(t, s, "GET", videosPath+q, scoped, nil)
		for _, g := range videoResult(t, rec).Groups {
			if g.Name == "Secret Show" || g.Name == "Secret" {
				t.Fatalf("season-scoped token %s: group %+v", q, g)
			}
		}
		if body := rec.Body.String(); strings.Contains(withoutIDs(body), "Secret") {
			t.Fatalf("season-scoped token %s leaks a folder name: %s", q, body)
		}
	}

	refused := func(label string, get func(query string) *httptest.ResponseRecorder) {
		t.Helper()
		for _, q := range []string{"group=shows", "group=movies"} {
			rec := get(q)
			if got := videoResult(t, rec); len(got.Groups) != 0 {
				t.Fatalf("%s %s: %+v", label, q, got.Groups)
			}
			if body := rec.Body.String(); strings.Contains(withoutIDs(body), "Secret") {
				t.Fatalf("%s %s leaks a folder name: %s", label, q, body)
			}
		}
	}
	refused("ann's session", func(q string) *httptest.ResponseRecorder {
		return callSession(t, s, fx.annSess, "GET", videosPath+q, nil)
	})
	refused("ann's file-only token", func(q string) *httptest.ResponseRecorder {
		return call(t, s, "GET", videosPath+q, mintToken(t, s, fx.key, fx.acc.ID, fx.fld.ID, fx.ann.ID), nil)
	})
	refused("bob's season-folder-only session", func(q string) *httptest.ResponseRecorder {
		return callSession(t, s, fx.bobSess, "GET", videosPath+q, nil)
	})
	refused("bob's season-folder-only token", func(q string) *httptest.ResponseRecorder {
		return call(t, s, "GET", videosPath+q, mintToken(t, s, fx.key, fx.acc.ID, fx.fld.ID, fx.bob.ID), nil)
	})

	shows := func(label string, groups []videoGroupJSON) {
		t.Helper()
		if len(groups) != 1 || groups[0].Name != "Secret Show" {
			t.Fatalf("%s shows: %+v", label, groups)
		}
	}
	movies := func(label string, groups []videoGroupJSON) {
		t.Helper()
		if len(groups) != 1 || groups[0].Name != "Secret" || groups[0].Year != 2019 {
			t.Fatalf("%s movies: %+v", label, groups)
		}
	}
	keyShows := getVideos(t, s, fx.key, "group=shows").Groups
	shows("account key", keyShows)
	movies("account key", getVideos(t, s, fx.key, "group=movies").Groups)
	shows("a member with the team root", getVideosSession(t, s, fullSess, "group=shows").Groups)
	movies("a member with the team root", getVideosSession(t, s, fullSess, "group=movies").Groups)
	shows("a member with the show folder", getVideosSession(t, s, showSess, "group=shows").Groups)
}

func TestVideoLibraryPosterOrder(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	mkdirs(t, s, key, fld.ID, "/Shows/Order Show/Season 1")
	seasonPoster := putPoster(t, s, key, fld.ID, "/Shows/Order Show/Season 1/poster.jpg")
	putPoster(t, s, key, fld.ID, "/Shows/Order Show/folder.jpg")
	putVideo(t, s, key, fld.ID, "/Shows/Order Show/Season 1/Order Show.S01E01.mkv")
	mkdirs(t, s, key, fld.ID, "/Shows/Flat Show")
	flatPoster := putPoster(t, s, key, fld.ID, "/Shows/Flat Show/poster.jpg")
	putVideo(t, s, key, fld.ID, "/Shows/Flat Show/Flat Show.S01E01.mkv")

	byName := map[string]videoGroupJSON{}
	for _, g := range getVideos(t, s, key, "group=shows").Groups {
		byName[g.Name] = g
	}
	if byName["Order Show"].PosterNodeID != seasonPoster.ID {
		t.Fatalf("season poster not preferred: %+v", byName["Order Show"])
	}
	if byName["Flat Show"].PosterNodeID != flatPoster.ID {
		t.Fatalf("show folder poster: %+v", byName["Flat Show"])
	}
	for _, g := range byName {
		wantStatus(t, waitThumb(t, s, key, nil, g.PosterNodeID, 0), http.StatusOK)
	}
}

func TestVideoLibraryPosterLooseMovie(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	mkdirs(t, s, key, fld.ID, "/Movies")
	putPoster(t, s, key, fld.ID, "/Movies/folder.jpg")
	video := putVideo(t, s, key, fld.ID, "/Movies/Party (2019).mkv")
	groups := getVideos(t, s, key, "group=movies").Groups
	if len(groups) != 1 || groups[0].PosterNodeID != video.ID {
		t.Fatalf("a loose movie took its folder's image: %+v", groups)
	}
	wantStatus(t, waitThumb(t, s, key, nil, groups[0].PosterNodeID, 0), http.StatusOK)
}

func TestVideoLibraryPosterSingleVideoGrant(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	runThumbnails(t, s)
	title := mkdirs(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)")
	putPoster(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)/poster.jpg")
	video := putVideo(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)/Title (2019).mkv")
	fx.setPerm(t, video.ID, fx.ann.ID, store.RoleViewer)
	tok := mintToken(t, s, fx.key, fx.acc.ID, fx.fld.ID, fx.ann.ID)
	groups := getVideos(t, s, tok, "group=movies").Groups
	if len(groups) != 1 || groups[0].PosterNodeID != video.ID {
		t.Fatalf("a single-video grant got the folder's poster: %+v", groups)
	}
	if groups[0].NodeID != video.ID || groups[0].PosterNodeID == title.ID {
		t.Fatalf("group %+v", groups[0])
	}
	wantStatus(t, waitThumb(t, s, tok, nil, groups[0].PosterNodeID, 0), http.StatusOK)
}

func TestVideoLibraryPosterFolderWithoutImage(t *testing.T) {
	parallelUnlessRace(t)
	fx := newSharingFixture(t)
	s := fx.s
	runThumbnails(t, s)
	title := mkdirs(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)")
	poster := putPoster(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)/poster.jpg")
	video := putVideo(t, s, fx.key, fx.fld.ID, "/videos/Title (2019)/movie.mkv")
	fx.setPerm(t, title.ID, fx.ann.ID, store.RoleViewer)
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+poster.ID, fx.key, nil), 204)
	groups := getVideosSession(t, s, fx.annSess, "group=movies").Groups
	if len(groups) != 1 || groups[0].PosterNodeID != video.ID {
		t.Fatalf("a trashed image was used: %+v", groups)
	}
	wantStatus(t, waitThumb(t, s, "", &fx.annSess, groups[0].PosterNodeID, 0), http.StatusOK)
}

func TestVideoLibraryShowLeavesOutEpisodeTrashedAfterTheScan(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, nil)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Videos")
	fld := newFolder(t, s, key, acc.ID, "Videos")
	ctx := t.Context()
	mkdirs(t, s, key, fld.ID, "/Show/Season 1")
	putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E01.mkv")
	gone := putVideo(t, s, key, fld.ID, "/Show/Season 1/Show.S01E02.mkv")
	p := &auth.Principal{Kind: auth.KindAccountKey, AccountID: acc.ID, ID: "key_test"}
	lib, err := s.readVideoLibrary(ctx, p, s.videoLimit)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.videoSeasons(ctx, p, lib, covers.NormalisePart("Show"))
	if err != nil || len(before) != 1 || len(before[0].Episodes) != 2 {
		t.Fatalf("before the trash: %+v, %v", before, err)
	}
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+gone.ID, key, nil), 204)
	after, err := s.videoSeasons(ctx, p, lib, covers.NormalisePart("Show"))
	if err != nil || len(after) != 1 || len(after[0].Episodes) != 1 {
		t.Fatalf("after the trash: %+v, %v", after, err)
	}
	for _, ep := range after[0].Episodes {
		if ep.Node.ID == gone.ID {
			t.Fatal("an episode trashed after the scan is listed")
		}
	}
}

// stageFolder marks a space staged directly: no route creates one, and only the scan's search candidates care.
func stageFolder(t *testing.T, s *Server, accountID, folderID string) {
	t.Helper()
	db, err := sql.Open("sqlite", s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE folders SET staged = 1 WHERE account_id = ? AND id = ?", accountID, folderID); err != nil {
		t.Fatal(err)
	}
}

// movieByName finds one movie group by display name.
func movieByName(groups []videoGroupJSON, name string) (videoGroupJSON, bool) {
	for _, g := range groups {
		if g.Name == name {
			return g, true
		}
	}
	return videoGroupJSON{}, false
}

func TestVideoLibrarySelfMarkedCopiesInMovieFolder(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	mkdirs(t, s, key, fld.ID, "/Film (2019)")
	putVideo(t, s, key, fld.ID, "/Film (2019)/Film (2019).mkv")
	putVideo(t, s, key, fld.ID, "/Film (2019)/Film (2019).2160p.mkv")
	movies := getVideos(t, s, key, "group=movies").Groups
	if len(movies) != 1 || movies[0].Name != "Film" || movies[0].Year != 2019 || len(movies[0].CopyIDs) != 1 {
		t.Fatalf("want one movie with one copy, got %+v", movies)
	}
}

func TestVideoLibraryFolderOfPartsIsNoMovie(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	mkdirs(t, s, key, fld.ID, "/Film (2019)")
	putVideo(t, s, key, fld.ID, "/Film (2019)/cd1.mkv")
	putVideo(t, s, key, fld.ID, "/Film (2019)/cd2.mkv")
	if movies := getVideos(t, s, key, "group=movies").Groups; len(movies) != 0 {
		t.Fatalf("a folder of parts is a movie: %+v", movies)
	}
}

func TestVideoLibrarySelfMarkedMovieBesideABonus(t *testing.T) {
	parallelUnlessRace(t)
	s, key, _, fld := uploadSetup(t)
	runThumbnails(t, s)
	mkdirs(t, s, key, fld.ID, "/Film (2019)")
	putVideo(t, s, key, fld.ID, "/Film (2019)/Film (2019).mkv")
	bonus := putVideo(t, s, key, fld.ID, "/Film (2019)/bonus.mkv")
	movies := getVideos(t, s, key, "group=movies").Groups
	g, ok := movieByName(movies, "Film")
	if len(movies) != 1 || !ok || len(g.CopyIDs) != 0 || g.NodeID == bonus.ID {
		t.Fatalf("want one Film card without the bonus, got %+v", movies)
	}
}
