// SPDX-License-Identifier: AGPL-3.0-or-later

package api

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
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/audio"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/search"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

const (
	libraryBatch = 500
	// libraryLimit is the most visible songs one call groups (decision 284: 50,000 measured over two seconds).
	libraryLimit = 30000
	bulkLimit    = 500
	// libraryTimeout bounds a shared scan, which no single caller's leaving cancels.
	libraryTimeout = 20 * time.Second
	// libraryQueueTimeout bounds the background queueing of the reads one call finds; the request's end does not stop it.
	libraryQueueTimeout = 5 * time.Second
)

type musicLibrary struct {
	batches   [][]store.MusicRow
	pending   int
	truncated bool
	reads     []string
	byKind    map[string]func() []musicGroup
}

type musicGroup struct {
	Name        string `json:"name"`
	AlbumArtist string `json:"album_artist,omitempty"`
	Year        int    `json:"year,omitempty"`
	TrackCount  int    `json:"track_count"`
	AlbumCount  int    `json:"album_count"`
	CoverNodeID string `json:"cover_node_id,omitempty"`
}

// readLibrary shares the search candidates and the reach rules in one
// snapshot. The account can have more songs than this caller can see. Only
// visible rows enter the index, including its pending count and limit.
func (s *Server) readLibrary(ctx context.Context, p *auth.Principal, limit int) (*musicLibrary, error) {
	lib := &musicLibrary{}
	req := search.Request{AccountID: p.AccountID, Kind: store.KindFile, Group: "audio", ModifiedFrom: -1, ModifiedTo: -1, SizeMin: -1, SizeMax: -1}
	within := ""
	if p.Token != nil {
		within = p.Token.Node
	}
	scan := s.settings().Media.LibraryScan && thumb.Supported
	seen := map[string]bool{}
	err := s.store.Read(ctx, func(q store.Querier) error {
		var after search.Pos
		for {
			candidates, err := req.Candidates(ctx, q, after, libraryBatch)
			if err != nil {
				return err
			}
			if len(candidates) == 0 {
				return nil
			}
			ids := make([]string, len(candidates))
			for i, c := range candidates {
				ids[i] = c.NodeID
			}
			facts, err := reachRowsIn(ctx, q, p, ids, within)
			if err != nil {
				return err
			}
			// The bulk backlog belongs to the account. A hidden song may
			// need a read but a trashed one never does.
			visible := make(map[string]bool, len(facts))
			for _, row := range facts {
				if !row.Trashed {
					visible[row.NodeID] = reachRole(p, row) != ""
				}
			}
			collect := scan && len(lib.reads) < bulkLimit
			ids = slices.DeleteFunc(ids, func(id string) bool {
				allowed, live := visible[id]
				return !live || (!allowed && !collect)
			})
			batch, err := store.MusicRowsIn(ctx, q, p.AccountID, ids, s.derivedPool.TagsConverter(), derived.Kind(s.smallestThumb()), s.derivedPool.Converter())
			if err != nil {
				return err
			}
			if collect {
				for _, r := range batch {
					if r.ReadBlob != "" && !seen[r.ReadBlob] {
						lib.reads = append(lib.reads, r.ReadBlob)
						seen[r.ReadBlob] = true
						if len(lib.reads) == bulkLimit {
							break
						}
					}
				}
				// Avoid retaining a large backing array for a sparse grant.
				batch = slices.DeleteFunc(batch, func(r store.MusicRow) bool { return !visible[r.ID] })
				if len(batch) < cap(batch)/2 {
					batch = slices.Clone(batch)
				}
			}
			if len(batch) > limit {
				lib.truncated = true
				lib.batches = nil
				lib.pending = 0
				return nil
			}
			limit -= len(batch)
			for i := range batch {
				r := &batch[i]
				if strings.TrimSpace(r.Artist) == "" {
					r.Artist = "Unknown artist"
				}
				if r.Pending {
					lib.pending++
				}
			}
			if len(batch) > 0 {
				lib.batches = append(lib.batches, batch)
			}
			if len(candidates) < libraryBatch {
				return nil
			}
			after = candidates[len(candidates)-1].At
		}
	})
	lib.byKind = map[string]func() []musicGroup{}
	for _, kind := range []string{"albums", "artists", "genres"} {
		lib.byKind[kind] = sync.OnceValue(func() []musicGroup { return lib.groups(kind) })
	}
	return lib, err
}

func (lib *musicLibrary) groups(kind string) []musicGroup {
	byKey := map[string]*musicGroup{}
	type pair struct {
		group *musicGroup
		album string
	}
	counted := map[pair]bool{}
	for _, batch := range lib.batches {
		for i := range batch {
			r := &batch[i]
			album := covers.Key(r.Artist, r.Album)
			add := func(key, name string) {
				if key == "" {
					return
				}
				g := byKey[key]
				if g == nil {
					g = &musicGroup{Name: name}
					byKey[key] = g
				}
				g.TrackCount++
				if kind == "albums" {
					if g.AlbumArtist == "" {
						g.AlbumArtist = r.Artist
					}
					if g.Year == 0 {
						g.Year = r.Year
					}
					g.AlbumCount = 1
				} else if album != "" && !counted[pair{g, album}] {
					counted[pair{g, album}] = true
					g.AlbumCount++
				}
				if r.Picture && g.CoverNodeID == "" {
					g.CoverNodeID = r.ID
				}
			}
			switch kind {
			case "albums":
				add(album, r.Album)
			case "artists":
				add(covers.NormalisePart(r.Artist), r.Artist)
			case "genres":
				var keys []string
				for genre := range strings.SplitSeq(r.Genres, "\x1f") {
					key := covers.NormalisePart(genre)
					if !slices.Contains(keys, key) {
						keys = append(keys, key)
						add(key, genre)
					}
				}
			}
		}
	}
	out := make([]musicGroup, 0, len(byKey))
	for _, g := range byKey {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b musicGroup) int {
		if a.AlbumArtist != b.AlbumArtist {
			if c := names.Compare(a.AlbumArtist, b.AlbumArtist); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(a.Year, b.Year); c != 0 {
			return c
		}
		return cmp.Or(names.Compare(a.Name, b.Name), cmp.Compare(a.AlbumArtist, b.AlbumArtist), cmp.Compare(a.Name, b.Name))
	})
	return out
}

type libraryQuery struct {
	kind, key string
}

func parseLibraryQuery(v url.Values) (libraryQuery, error) {
	invalid := apierr.New(apierr.InvalidRequest, "choose a group, an artist, an album with its album_artist, or a genre")
	for field, values := range v {
		if len(values) != 1 {
			return libraryQuery{}, invalid
		}
		value := values[0]
		limit := audio.MaxText
		if field == "genre" {
			limit = audio.MaxGenreRunes
		}
		if !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit || strings.TrimSpace(value) == "" || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return libraryQuery{}, invalid
		}
	}
	var q libraryQuery
	count := 1
	switch {
	case v.Has("artist"):
		q = libraryQuery{"artists", covers.NormalisePart(v.Get("artist"))}
	case v.Has("album") && v.Has("album_artist"):
		q = libraryQuery{"albums", covers.Key(v.Get("album_artist"), v.Get("album"))}
		count = 2
	case v.Has("genre"):
		q = libraryQuery{"genres", covers.NormalisePart(v.Get("genre"))}
	default:
		q.kind = v.Get("group")
		switch q.kind {
		case "artists", "albums", "genres":
		default:
			return q, invalid
		}
	}
	if v.Has("group") && q.key != "" && v.Get("group") == q.kind {
		count++
	}
	if len(v) != count {
		return q, invalid
	}
	return q, nil
}

// Tokens can narrow the same user's reach to different folders, subtrees or roles.
// Never share one scope's result with another. Unscoped account keys all have
// the same reach, and share one flight.
func libraryFlightKey(p *auth.Principal) string {
	key := string(p.Kind) + ":" + p.AccountID + ":" + p.UserID
	if t := p.Token; t != nil {
		key += fmt.Sprintf(":%t:%t:%s:%s", t.All, t.Write, t.Node, strings.Join(t.Folders, ","))
	}
	return key
}

type libraryTrack struct {
	Node nodeJSON   `json:"node"`
	Tags tagsAnswer `json:"tags"`
}

func (s *Server) handleMusicLibrary(w http.ResponseWriter, r *http.Request) error {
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
		return apierr.New(apierr.InvalidRequest, "invalid library query")
	}
	query, err := parseLibraryQuery(v)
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
	result, err, _ := s.libraryFlights.Do(libraryFlightKey(p), func() (any, error) {
		// The scan is shared: one caller leaving must not fail the others. The cap and the deadline bound its work.
		scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), libraryTimeout)
		defer cancel()
		return s.readLibrary(scanCtx, p, s.libraryLimit)
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return apierr.New(apierr.Unavailable, "the music library took too long to read; try again later")
	}
	if err != nil {
		return fmt.Errorf("read music library: %w", err)
	}
	lib := result.(*musicLibrary)
	out := map[string]any{"pending": lib.pending, "truncated": lib.truncated}
	if query.key == "" {
		out["groups"] = lib.byKind[query.kind]()
	} else {
		tracks, err := s.libraryTracks(ctx, p, lib, query)
		if err != nil {
			return fmt.Errorf("read library tracks: %w", err)
		}
		out["tracks"] = tracks
	}
	// The whole answer, with its length, goes out first. The reads (up to the account's 100 bulk places, one
	// transaction each) are then queued in the background, so neither the client nor the next request on a kept-alive
	// connection waits for them. The request's context ends with the handler, so the queueing has its own short
	// deadline; shutdown waits for it, and the next visit queues what is left.
	body, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("encode music library: %w", err)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)+1)) // writeJSON ends the body with a newline
	writeJSON(w, http.StatusOK, json.RawMessage(body))
	_ = http.NewResponseController(w).Flush()
	if r.Method == http.MethodGet && thumb.Supported && s.settings().Media.LibraryScan && len(lib.reads) > 0 {
		account, reads := p.AccountID, lib.reads
		qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), libraryQueueTimeout)
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			defer cancel()
			for _, blob := range reads {
				if !s.queueLibraryRead(qctx, account, blob) {
					break
				}
			}
		}()
	}
	return nil
}

func (s *Server) queueUploadedAudio(ctx context.Context, n *store.Node) {
	if n.TypeGroup == "audio" && thumb.Supported && s.settings().Media.LibraryScan {
		s.queueLibraryRead(ctx, n.AccountID, n.BlobID)
	}
}

// After a commit, failure to schedule an optional read cannot fail the upload.
// The next library request picks up any reads that did not fit.
func (s *Server) queueLibraryRead(ctx context.Context, account, blob string) bool {
	if s.libraryReadHook != nil {
		s.libraryReadHook()
	}
	err := s.derivedPool.RequestBulkTags(ctx, account, blob)
	if err == nil || errors.Is(err, derived.ErrNoBlob) {
		return true
	}
	if !errors.Is(err, derived.ErrBusy) && ctx.Err() == nil {
		s.log.Warn("cannot queue audio tags", "error", err)
	}
	return false
}

func (q libraryQuery) matches(r store.MusicRow) bool {
	switch q.kind {
	case "artists":
		return covers.NormalisePart(r.Artist) == q.key
	case "albums":
		return covers.Key(r.Artist, r.Album) == q.key
	case "genres":
		for name := range strings.SplitSeq(r.Genres, "\x1f") {
			if covers.NormalisePart(name) == q.key {
				return true
			}
		}
	}
	return false
}

// Read full nodes and tag values only for the requested group. This is a
// second snapshot, so recheck reach before returning any of those values:
// a song trashed or unshared since the scan is left out.
// shortcut: unpaged up to libraryLimit; page it when a group can exceed a few thousand.
func (s *Server) libraryTracks(ctx context.Context, p *auth.Principal, lib *musicLibrary, query libraryQuery) ([]libraryTrack, error) {
	out := []libraryTrack{}
	within := ""
	if p.Token != nil {
		within = p.Token.Node
	}
	err := s.store.Read(ctx, func(q store.Querier) error {
		for _, batch := range lib.batches {
			var ids []string
			for _, r := range batch {
				if query.matches(r) {
					ids = append(ids, r.ID)
				}
			}
			if len(ids) == 0 {
				continue
			}
			facts, err := reachRowsIn(ctx, q, p, ids, within)
			if err != nil {
				return err
			}
			roles := make(map[string]string, len(facts))
			for _, row := range facts {
				if !row.Trashed {
					roles[row.NodeID] = reachRole(p, row)
				}
			}
			nodes, err := store.NodesIn(ctx, q, p.AccountID, ids)
			if err != nil {
				return err
			}
			tags, err := store.AudioTagsForIn(ctx, q, p.AccountID, ids, s.derivedPool.TagsConverter())
			if err != nil {
				return err
			}
			for _, r := range batch {
				n := nodes[r.ID]
				if n == nil || roles[r.ID] == "" || n.TypeGroup != "audio" {
					continue
				}
				node := nodeJSONFor(p, n)
				node.Role = roles[r.ID]
				answer := tagsAnswer{State: "none"}
				if t, ok := tags[r.ID]; ok {
					answer = tagsAnswer{State: "ready", tagsJSON: toTagsJSON(t)}
				} else if r.Pending {
					answer.State = "pending"
				}
				out = append(out, libraryTrack{Node: node, Tags: answer})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b libraryTrack) int {
		if c := cmp.Compare(a.Tags.Disc, b.Tags.Disc); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Tags.Track, b.Tags.Track); c != 0 {
			return c
		}
		return cmp.Or(names.Compare(cmp.Or(a.Tags.Title, a.Node.Name), cmp.Or(b.Tags.Title, b.Node.Name)), cmp.Compare(a.Node.ID, b.Node.ID))
	})
	return out, nil
}
