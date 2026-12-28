// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Grouping the video library into TV shows and movies (decision 286). Membership comes from file and folder names only:
// the scan reads no probe, cache or tag. The groups are search's video candidates, so they see what search sees and
// follow its reach rules. A group carries poster_node_id, and the web asks the existing thumbnail route for that node;
// there is no poster route of its own.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/videoname"
)

// videoLimit is the most visible videos one call groups (decision 286: see the benchmark in videos_bench_test.go).
const videoLimit = 12000

// videoQueryMaxRunes is the longest one value of a video query.
const videoQueryMaxRunes = 256

type videoLibrary struct {
	truncated bool
	shows     []videoShowGroup
	movies    []videoMovieGroup
	// scanned is the scan's private list; it is not part of the answer.
	scanned []videoEntry
	// episodes are the show's grouped rows, by show key, for a single show's answer.
	episodes map[string][]episodeRow
}

type videoEntry struct {
	nodeID  string
	name    string
	parsed  videoname.Result
	lineage store.NodeLineage
}

type episodeRow struct {
	entries []videoEntry // sorted by name; the first is the row's file and the rest are its copies
}

type videoShowGroup struct {
	Name         string `json:"name"`
	SeasonCount  int    `json:"season_count"`
	EpisodeCount int    `json:"episode_count"`
	PosterNodeID string `json:"poster_node_id"`
	key          string
	first        videoEntry
}

type videoMovieGroup struct {
	Name         string   `json:"name"`
	Year         int      `json:"year"`
	NodeID       string   `json:"node_id"`
	CopyIDs      []string `json:"copy_ids"`
	PosterNodeID string   `json:"poster_node_id"`
	first        videoEntry
}

type videoEpisode struct {
	Node        nodeJSON   `json:"node"`
	Season      int        `json:"season"`
	Episode     int        `json:"episode"`
	LastEpisode int        `json:"last_episode"`
	Title       string     `json:"title"`
	Copies      []nodeJSON `json:"copies"`
}

type videoSeason struct {
	Season   int            `json:"season"`
	Episodes []videoEpisode `json:"episodes"`
}

type videoQuery struct {
	group   string // "shows" or "movies"
	showKey string // a show key, or ""
}

func parseVideoQuery(v url.Values) (videoQuery, error) {
	invalid := apierr.New(apierr.InvalidRequest, "choose group=shows, group=movies, or a show name")
	if err := checkQueryValues(v, func(string) int { return videoQueryMaxRunes }, invalid); err != nil {
		return videoQuery{}, err
	}
	switch {
	case v.Has("group") && len(v) == 1:
		switch v.Get("group") {
		case "shows", "movies":
			return videoQuery{group: v.Get("group")}, nil
		}
	case v.Has("show") && len(v) == 1:
		return videoQuery{showKey: covers.NormalisePart(v.Get("show"))}, nil
	}
	return videoQuery{}, invalid
}

func (s *Server) handleVideoLibrary(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := callerCheck(p); err != nil {
		return err
	}
	// The groups are made of search's candidates, so the library is off with search, as the Songs list is.
	if !s.settings().Search.Enabled {
		return apierr.New(apierr.NotFound, "search is not turned on for this server")
	}
	if err := searchPrincipalCheck(p); err != nil {
		return err
	}
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return apierr.New(apierr.InvalidRequest, "invalid video library query")
	}
	query, err := parseVideoQuery(v)
	if err != nil {
		return err
	}
	if err := s.rateLimit("search", string(p.Kind)+":"+p.ID); err != nil {
		return err
	}
	if err := s.rateLimit("search.account", p.AccountID); err != nil {
		return err
	}
	ctx := r.Context()
	flightKey := libraryFlightKey(p)
	var lib *videoLibrary
	cached := false
	if query.showKey != "" { // opening one show may use a scan under a minute old; the lists always scan
		lib, cached = s.videoCache.get(flightKey, s.libraryClock())
	}
	if !cached {
		result, err, _ := s.videoFlights.Do(flightKey, func() (any, error) {
			// The scan is shared: one caller leaving must not fail the others. The cap and the deadline bound its work.
			scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), libraryTimeout)
			defer cancel()
			lib, err := s.readVideoLibrary(scanCtx, p, s.videoLimit)
			if err == nil {
				s.videoCache.put(flightKey, lib, s.libraryClock())
			}
			return lib, err
		})
		if errors.Is(err, context.DeadlineExceeded) {
			return apierr.New(apierr.Unavailable, "the video library took too long to read; try again later")
		}
		if err != nil {
			return fmt.Errorf("read video library: %w", err)
		}
		lib = result.(*videoLibrary)
	}
	out := map[string]any{"truncated": lib.truncated}
	switch {
	case query.showKey != "":
		seasons, err := s.videoSeasons(ctx, p, lib, query.showKey)
		if err != nil {
			return fmt.Errorf("read video seasons: %w", err)
		}
		out["seasons"] = seasons
	case query.group == "movies":
		out["groups"] = lib.movies
	default:
		out["groups"] = lib.shows
	}
	body, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("encode video library: %w", err)
	}
	writeJSON(w, http.StatusOK, json.RawMessage(body))
	return nil
}

// readVideoLibrary scans the caller's visible videos in one snapshot, parses their names, groups them and finds their
// posters. The poster image's own reach is checked in that same snapshot, so a refused image never becomes an ID.
func (s *Server) readVideoLibrary(ctx context.Context, p *auth.Principal, limit int) (*videoLibrary, error) {
	lib := &videoLibrary{shows: []videoShowGroup{}, movies: []videoMovieGroup{}, episodes: map[string][]episodeRow{}}
	within := ""
	if p.Token != nil {
		within = p.Token.Node
	}
	err := s.scanLibrary(ctx, p, "video", libraryScanHandlers{
		batch: func(ctx context.Context, q store.Querier, ids []string, visible map[string]bool) (bool, error) {
			ids = slices.DeleteFunc(ids, func(id string) bool { return !visible[id] })
			if len(ids) == 0 {
				return false, nil
			}
			lineages, err := store.NodeLineageIn(ctx, q, p.AccountID, ids)
			if err != nil {
				return false, err
			}
			// A parent folder's name reaches the caller only when the caller reaches that folder. Read the reach of
			// the batch's parents and grandparents in this snapshot, and blank what it does not cover before parsing.
			var folderIDs []string
			seen := map[string]bool{}
			for _, id := range ids {
				l, ok := lineages[id]
				if !ok {
					continue
				}
				for _, folderID := range []string{l.ParentID, l.GrandparentID} {
					if folderID != "" && !seen[folderID] {
						seen[folderID] = true
						folderIDs = append(folderIDs, folderID)
					}
				}
			}
			folderRoles, err := reachRolesIn(ctx, q, p, folderIDs, within)
			if err != nil {
				return false, err
			}
			for _, id := range ids {
				l, ok := lineages[id]
				if !ok {
					continue
				}
				if folderRoles[l.ParentID] == "" {
					l.ParentID, l.ParentName, l.GrandparentID, l.GrandparentName = "", "", "", ""
				} else if folderRoles[l.GrandparentID] == "" {
					l.GrandparentID, l.GrandparentName = "", ""
				}
				// Parse only the reached names, nearest first, stopping at the first folder the caller does not reach.
				var parents []string
				if l.ParentID != "" && l.ParentName != "" {
					parents = append(parents, l.ParentName)
					if l.GrandparentID != "" && l.GrandparentName != "" {
						parents = append(parents, l.GrandparentName)
					}
				}
				if len(lib.scanned) >= limit {
					lib.truncated = true
					lib.shows, lib.movies = []videoShowGroup{}, []videoMovieGroup{}
					lib.episodes = nil
					return true, nil
				}
				lib.scanned = append(lib.scanned, videoEntry{nodeID: l.ID, name: l.Name, parsed: videoname.Parse(l.Name, parents...), lineage: l})
			}
			return false, nil
		},
		finish: func(ctx context.Context, q store.Querier) error {
			if lib.truncated {
				return nil
			}
			return s.buildVideoGroups(ctx, q, p, lib)
		},
	})
	if err != nil {
		return nil, err
	}
	return lib, err
}

func (s *Server) buildVideoGroups(ctx context.Context, q store.Querier, p *auth.Principal, lib *videoLibrary) error {
	entries := lib.scanned
	// A Title (Year) folder that holds two or more non-extra videos is a folder of parts: every movie in it counts, but
	// only the ones whose title and year come from the folder alone (FromFolder) are demoted to Other. A file named
	// Title (Year) itself stays a movie and groups with its copies (decision 286).
	movieFolders := map[string]bool{}
	for _, e := range entries {
		if _, _, ok := videoname.MovieFolder(e.lineage.ParentName); ok && e.lineage.ParentID != "" {
			movieFolders[e.lineage.ParentID] = true
		}
	}
	movieCount := map[string]int{}
	for _, e := range entries {
		if e.parsed.Kind == videoname.Movie && movieFolders[e.lineage.ParentID] {
			movieCount[e.lineage.ParentID]++
		}
	}
	for i := range entries {
		e := &entries[i]
		if e.parsed.Kind == videoname.Movie && e.parsed.FromFolder && movieCount[e.lineage.ParentID] >= 2 {
			e.parsed.Kind = videoname.Other
		}
	}
	// Episodes: one row per show, season and episode; duplicates become copies.
	episodeGroups := map[episodeKey][]videoEntry{}
	showEntries := map[string][]videoEntry{}
	for _, e := range entries {
		if e.parsed.Kind != videoname.Episode {
			continue
		}
		key := covers.NormalisePart(e.parsed.Show)
		if key == "" {
			continue
		}
		showEntries[key] = append(showEntries[key], e)
		k := episodeKey{show: key, season: e.parsed.Season, episode: e.parsed.Episode}
		episodeGroups[k] = append(episodeGroups[k], e)
	}
	for k, list := range episodeGroups {
		sortVideoEntries(list)
		lib.episodes[k.show] = append(lib.episodes[k.show], episodeRow{entries: list})
	}
	// Movies: one card per title and year.
	movieGroups := map[string][]videoEntry{}
	for _, e := range entries {
		if e.parsed.Kind != videoname.Movie || e.parsed.Title == "" {
			continue
		}
		key := covers.NormalisePart(e.parsed.Title) + "\x1f" + strconv.Itoa(e.parsed.Year)
		movieGroups[key] = append(movieGroups[key], e)
	}
	for key, list := range showEntries {
		sortVideoEntries(list)
		seasons := map[int]bool{}
		for _, e := range list {
			seasons[e.parsed.Season] = true
		}
		lib.shows = append(lib.shows, videoShowGroup{Name: list[0].parsed.Show, SeasonCount: len(seasons),
			EpisodeCount: len(lib.episodes[key]), key: key, first: list[0]})
	}
	for _, list := range movieGroups {
		sortVideoEntries(list)
		copies := make([]string, 0, len(list)-1)
		for _, e := range list[1:] {
			copies = append(copies, e.nodeID)
		}
		lib.movies = append(lib.movies, videoMovieGroup{Name: list[0].parsed.Title, Year: list[0].parsed.Year,
			NodeID: list[0].nodeID, CopyIDs: copies, first: list[0]})
	}
	slices.SortFunc(lib.shows, func(a, b videoShowGroup) int {
		return cmp.Or(names.Compare(a.Name, b.Name), cmp.Compare(a.first.nodeID, b.first.nodeID))
	})
	slices.SortFunc(lib.movies, func(a, b videoMovieGroup) int {
		return cmp.Or(names.Compare(a.Name, b.Name), cmp.Compare(a.NodeID, b.NodeID))
	})
	return s.videoPosters(ctx, q, p, lib)
}

type episodeKey struct {
	show            string
	season, episode int
}

// videoPosters reads the candidate poster folders in the scan's snapshot, keeps only images the caller reaches, and
// falls back to the group's first reachable video node.
func (s *Server) videoPosters(ctx context.Context, q store.Querier, p *auth.Principal, lib *videoLibrary) error {
	folderSet := map[string]bool{}
	showFolders := make([][]string, len(lib.shows))
	for i, g := range lib.shows {
		showFolders[i] = showPosterFolders(g.first, g.key)
		for _, id := range showFolders[i] {
			folderSet[id] = true
		}
	}
	movieFolders := make([][]string, len(lib.movies))
	for i, g := range lib.movies {
		movieFolders[i] = moviePosterFolders(g.first)
		for _, id := range movieFolders[i] {
			folderSet[id] = true
		}
	}
	folderIDs := make([]string, 0, len(folderSet))
	for id := range folderSet {
		folderIDs = append(folderIDs, id)
	}
	images := map[string][]store.PosterImage{}
	for start := 0; start < len(folderIDs); start += libraryBatch {
		end := min(start+libraryBatch, len(folderIDs))
		batch, err := store.PosterImagesIn(ctx, q, p.AccountID, folderIDs[start:end])
		if err != nil {
			return err
		}
		for folderID, list := range batch {
			images[folderID] = append(images[folderID], list...)
		}
	}
	var imageIDs []string
	for _, list := range images {
		for _, img := range list {
			imageIDs = append(imageIDs, img.ID)
		}
	}
	reachable := map[string]bool{}
	within := ""
	if p.Token != nil {
		within = p.Token.Node
	}
	for start := 0; start < len(imageIDs); start += libraryBatch {
		end := min(start+libraryBatch, len(imageIDs))
		roles, err := reachRolesIn(ctx, q, p, imageIDs[start:end], within)
		if err != nil {
			return err
		}
		for id := range roles {
			reachable[id] = true
		}
	}
	for i := range lib.shows {
		lib.shows[i].PosterNodeID = pickPoster(showFolders[i], images, reachable, lib.shows[i].first.nodeID)
	}
	for i := range lib.movies {
		lib.movies[i].PosterNodeID = pickPoster(movieFolders[i], images, reachable, lib.movies[i].first.nodeID)
	}
	return nil
}

func showPosterFolders(first videoEntry, showKey string) []string {
	var out []string
	add := func(id string) {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if _, ok := videoname.SeasonFolder(first.lineage.ParentName); ok {
		add(first.lineage.ParentID)
	}
	if covers.NormalisePart(first.lineage.ParentName) == showKey {
		add(first.lineage.ParentID)
	}
	if covers.NormalisePart(first.lineage.GrandparentName) == showKey {
		add(first.lineage.GrandparentID)
	}
	return out
}

func moviePosterFolders(first videoEntry) []string {
	title, year, ok := videoname.MovieFolder(first.lineage.ParentName)
	if !ok || first.lineage.ParentID == "" {
		return nil
	}
	if covers.NormalisePart(title) != covers.NormalisePart(first.parsed.Title) || year != first.parsed.Year {
		return nil
	}
	return []string{first.lineage.ParentID}
}

func pickPoster(folders []string, images map[string][]store.PosterImage, reachable map[string]bool, fallback string) string {
	for _, id := range folders {
		list := images[id]
		slices.SortStableFunc(list, func(a, b store.PosterImage) int {
			if c := cmp.Compare(posterRank(a.Name), posterRank(b.Name)); c != 0 {
				return c
			}
			return cmp.Or(names.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		for _, img := range list {
			if reachable[img.ID] {
				return img.ID
			}
		}
	}
	return fallback
}

func posterRank(name string) int {
	stem := strings.ToLower(name)
	if i := strings.LastIndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	switch stem {
	case "poster":
		return 0
	case "folder":
		return 1
	case "cover":
		return 2
	}
	return 3
}

func sortVideoEntries(list []videoEntry) {
	slices.SortFunc(list, func(a, b videoEntry) int {
		return cmp.Or(names.Compare(a.name, b.name), cmp.Compare(a.nodeID, b.nodeID))
	})
}

// videoSeasons reads the requested show in a second snapshot, rechecks reach, and leaves out an episode trashed or
// unshared since the scan. An unknown show has no seasons.
func (s *Server) videoSeasons(ctx context.Context, p *auth.Principal, lib *videoLibrary, showKey string) ([]videoSeason, error) {
	out := []videoSeason{}
	rows := lib.episodes[showKey]
	if lib.truncated || len(rows) == 0 {
		return out, nil
	}
	var ids []string
	for _, row := range rows {
		for _, e := range row.entries {
			ids = append(ids, e.nodeID)
		}
	}
	within := ""
	if p.Token != nil {
		within = p.Token.Node
	}
	bySeason := map[int][]videoEpisode{}
	err := s.store.Read(ctx, func(q store.Querier) error {
		roles := make(map[string]string, len(ids))
		for start := 0; start < len(ids); start += libraryBatch {
			end := min(start+libraryBatch, len(ids))
			facts, err := reachRowsIn(ctx, q, p, ids[start:end], within)
			if err != nil {
				return err
			}
			for _, row := range facts {
				if !row.Trashed {
					roles[row.NodeID] = reachRole(p, row)
				}
			}
		}
		nodes := make(map[string]*store.Node, len(ids))
		for start := 0; start < len(ids); start += libraryBatch {
			end := min(start+libraryBatch, len(ids))
			batch, err := store.NodesIn(ctx, q, p.AccountID, ids[start:end])
			if err != nil {
				return err
			}
			for nodeID, n := range batch {
				nodes[nodeID] = n
			}
		}
		for _, row := range rows {
			kept := make([]videoEntry, 0, len(row.entries))
			for _, e := range row.entries {
				n := nodes[e.nodeID]
				if n == nil || roles[e.nodeID] == "" || n.TypeGroup != "video" {
					continue
				}
				kept = append(kept, e)
			}
			if len(kept) == 0 {
				continue
			}
			first := kept[0]
			season := first.parsed.Season
			ep := videoEpisode{Season: season, Episode: first.parsed.Episode, LastEpisode: first.parsed.LastEpisode,
				Title: first.parsed.Title, Copies: []nodeJSON{}}
			n := nodes[first.nodeID]
			ep.Node = nodeJSONFor(p, n)
			ep.Node.Role = roles[first.nodeID]
			for _, e := range kept[1:] {
				cn := nodes[e.nodeID]
				copyNode := nodeJSONFor(p, cn)
				copyNode.Role = roles[e.nodeID]
				ep.Copies = append(ep.Copies, copyNode)
			}
			bySeason[season] = append(bySeason[season], ep)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	seasons := make([]int, 0, len(bySeason))
	for season := range bySeason {
		seasons = append(seasons, season)
	}
	slices.SortFunc(seasons, func(a, b int) int {
		switch {
		case a == 0 && b != 0:
			return 1
		case b == 0 && a != 0:
			return -1
		}
		return cmp.Compare(a, b)
	})
	for _, season := range seasons {
		eps := bySeason[season]
		slices.SortFunc(eps, func(a, b videoEpisode) int {
			return cmp.Or(cmp.Compare(a.Episode, b.Episode), names.Compare(a.Node.Name, b.Node.Name), cmp.Compare(a.Node.ID, b.Node.ID))
		})
		out = append(out, videoSeason{Season: season, Episodes: eps})
	}
	return out, nil
}
