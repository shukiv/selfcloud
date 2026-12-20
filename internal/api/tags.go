// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Audio tags (design section 14, slice x3, decision 56): the title, artist, album and duration of an audio file, read on the
// server by the derived-files pipeline, the same workers and queue as the thumbnails. An audio file's cover is its thumbnail
// (thumbnails.go); this file serves the text.
//
// Access is the same as for a thumbnail: nodeAccess runs on every call, so a caller who cannot read the file gets the same
// answer as for a file that is not there. A tags read is viewing, not downloading, so the no-download rule does not refuse it.
// A link visitor is refused by the route (link_route), as for a thumbnail; the listing gives a link visitor no tag values (withThumbnails, decision 24).
//
// The answer's state is "ready" with the values, "pending" while the read is queued (202 on the single route), or "none" when
// the file has no readable tags, or the reader refused it. Values are text: the client shows them as text, never as markup.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// tagsBatch is how many node IDs one batch request may name.
const tagsBatch = 100

// tagsJSON is an audio file's tags as the API shows them. Empty values are left out.
type tagsJSON struct {
	Title       string   `json:"title,omitempty"`
	Artist      string   `json:"artist,omitempty"`
	Album       string   `json:"album,omitempty"`
	DurationMS  int64    `json:"duration_ms,omitempty"`
	AlbumArtist string   `json:"album_artist,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	Track       int      `json:"track,omitempty"`
	TrackTotal  int      `json:"track_total,omitempty"`
	Disc        int      `json:"disc,omitempty"`
	DiscTotal   int      `json:"disc_total,omitempty"`
	Year        int      `json:"year,omitempty"`
	HasLyrics   bool     `json:"has_lyrics,omitempty"`
}

// tagsAnswer is one answer: the state, and the values when the state is ready.
type tagsAnswer struct {
	State string `json:"state"`
	tagsJSON
}

// tagsEligible reports whether a node is an audio file whose tags are read. The check fails closed: a folder, a shortcut
// and a file of another type have no tags. Access is nodeAccess, which runs first.
func tagsEligible(kind, mimeType string) bool {
	return kind == store.KindFile && thumb.AudioType(mimeType)
}

// toTagsJSON copies the stored values into the API's shape.
func toTagsJSON(t store.AudioTags) tagsJSON {
	return tagsJSON{Title: t.Title, Artist: t.Artist, Album: t.Album, DurationMS: t.DurationMS, AlbumArtist: t.AlbumArtist,
		Genres: t.Genres, Track: t.Track, TrackTotal: t.TrackTotal, Disc: t.Disc, DiscTotal: t.DiscTotal, Year: t.Year,
		HasLyrics: t.HasLyrics}
}

// handleGetLyrics answers the lyrics of an audio file the caller may read: 200 with {"text"}, and 404 when the file has
// none, has no read under the current reader yet, or is not an audio file. It takes the tags route's checks exactly: the
// same route flags and nodeAccess. A share-link visitor (an anyone link's or a drop link's) is refused by the router on
// both routes, 403 forbidden with reason link_route; another account's external reader is not admitted on either and is
// answered as for a node not there. It queues no read: the tags route does, and says has_lyrics when there are some.
func (s *Server) handleGetLyrics(w http.ResponseWriter, r *http.Request) error {
	if !thumb.Supported {
		return apierr.New(apierr.Unavailable, "audio tags need the Linux server: the reader's limits are enforced there only")
	}
	n, _, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if !tagsEligible(n.Kind, n.MimeType) {
		return notFound("lyrics")
	}
	text, ok, err := s.store.AudioLyrics(r.Context(), n.AccountID, n.ID, s.derivedPool.TagsConverter())
	if err != nil {
		return err
	}
	if !ok {
		return notFound("lyrics")
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, struct {
		Text string `json:"text"`
	}{Text: text})
	return nil
}

// handleGetTags answers the tags of an audio file the caller may read: 200 with the state, 202 while the read is queued,
// 404 when the node is not an audio file, and 429 when the queue or the caller's budget is full. Stored values, the
// previous reader's included, are answered 200 instead of 202 or 429. HEAD answers what a GET would find and queues
// nothing.
func (s *Server) handleGetTags(w http.ResponseWriter, r *http.Request) error {
	if !thumb.Supported {
		return apierr.New(apierr.Unavailable, "audio tags need the Linux server: the reader's limits are enforced there only")
	}
	n, _, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if !tagsEligible(n.Kind, n.MimeType) {
		return notFound("tags")
	}
	if r.Method == http.MethodHead {
		ans, err := s.derivedPool.PeekTags(r.Context(), n.AccountID, n.BlobID)
		if err != nil {
			return err
		}
		return s.answerTags(w, r, n, ans)
	}
	p := principalOf(r)
	key := string(p.Kind) + ":" + p.ID
	limited := false
	ans, err := s.derivedPool.RequestTags(r.Context(), n.AccountID, n.BlobID, func() error {
		if err := s.rateLimit("tags.enqueue", key); err != nil {
			limited = true
			return err
		}
		return nil
	})
	switch {
	case errors.Is(err, derived.ErrBusy), err != nil && limited:
		// A full queue or a spent budget does not hide the values already stored: the previous reader's are served.
		if done, serr := s.writeStoredTags(w, r, n); done || serr != nil {
			return serr
		}
		if limited {
			return err
		}
		w.Header().Set("Retry-After", "5")
		return apierr.New(apierr.RateLimited, "the audio tags are busy; ask again shortly")
	case errors.Is(err, derived.ErrNoBlob):
		return notFound("tags")
	case err != nil:
		return err
	}
	return s.answerTags(w, r, n, ans)
}

// writeStoredTags answers 200 with the stored values of n when there are some: the current reader's or, while its read
// is queued or has failed, the previous reader's (AudioTagsFor). It reports whether it answered.
func (s *Server) writeStoredTags(w http.ResponseWriter, r *http.Request, n *store.Node) (bool, error) {
	vals, err := s.store.AudioTagsFor(r.Context(), n.AccountID, []string{n.ID}, s.derivedPool.TagsConverter())
	if err != nil {
		return false, err
	}
	t, ok := vals[n.ID]
	if !ok {
		return false, nil
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, tagsAnswer{State: "ready", tagsJSON: toTagsJSON(t)})
	return true, nil
}

// answerTags writes one answer of the single route. Stored values are served first (writeStoredTags). A HEAD finds no
// read when ans has no state, and answers 404 unless there are values.
func (s *Server) answerTags(w http.ResponseWriter, r *http.Request, n *store.Node, ans derived.Answer) error {
	if done, err := s.writeStoredTags(w, r, n); done || err != nil {
		return err
	}
	switch ans.State {
	case "":
		return notFound("tags")
	case store.DerivedReady, store.DerivedFailed:
		w.Header().Set("Cache-Control", "private, no-cache")
		writeJSON(w, http.StatusOK, tagsAnswer{State: "none"})
		return nil
	}
	w.Header().Set("Retry-After", "2")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, tagsAnswer{State: "pending"})
	return nil
}

// handleTagsBatch answers the tags of up to tagsBatch nodes in one request: GET /api/v1/media/tags?ids=nod_a,nod_b. A node the
// caller cannot read, one that is not an audio file, and one that does not exist are all left out of the answer, which is the
// same for each. A read not yet made is queued, so the answer is "pending" for it; the client asks again for those.
func (s *Server) handleTagsBatch(w http.ResponseWriter, r *http.Request) error {
	if !thumb.Supported {
		return apierr.New(apierr.Unavailable, "audio tags need the Linux server: the reader's limits are enforced there only")
	}
	ids, err := parseNodeIDs(r.URL.Query().Get("ids"))
	if err != nil {
		return err
	}
	ctx := r.Context()
	p := principalOf(r)
	key := string(p.Kind) + ":" + p.ID
	// Each request walks up to tagsBatch nodes for access, which the read budget does not count. This limit counts the requests
	// themselves; a refused request is 429 for the whole request, and the web client backs off (decision 56).
	if err := s.rateLimit("tags.batch", key); err != nil {
		return err
	}
	// limited is set when the caller's budget of new reads runs out. The items it leaves are answered "pending" each, so a
	// long list is answered in part and the rest are asked for again; the batch itself is not refused (decision 56).
	limited := false
	admit := func() error {
		if err := s.rateLimit("tags.enqueue", key); err != nil {
			limited = true
			return err
		}
		return nil
	}
	items := map[string]tagsAnswer{}
	// The stored values are looked up per account, so a listing of one account's files costs one query. Each node's
	// answer below is replaced by its values when there are some, as on the single route: the previous reader's values
	// are served while the current read is queued or has failed.
	byAccount := map[string][]string{}
	for _, nid := range ids {
		n, _, err := nodeAccessByID(s, r, nid)
		if err != nil || !tagsEligible(n.Kind, n.MimeType) {
			continue
		}
		ans, err := s.derivedPool.RequestTags(ctx, n.AccountID, n.BlobID, admit)
		switch {
		case err != nil && limited, errors.Is(err, derived.ErrBusy):
			items[nid] = tagsAnswer{State: "pending"}
		case errors.Is(err, derived.ErrNoBlob):
			continue
		case err != nil:
			return err
		case ans.State == store.DerivedReady, ans.State == store.DerivedFailed:
			items[nid] = tagsAnswer{State: "none"}
		default:
			items[nid] = tagsAnswer{State: "pending"}
		}
		byAccount[n.AccountID] = append(byAccount[n.AccountID], nid)
	}
	for acc, nids := range byAccount {
		vals, err := s.store.AudioTagsFor(ctx, acc, nids, s.derivedPool.TagsConverter())
		if err != nil {
			return err
		}
		for nid, t := range vals {
			items[nid] = tagsAnswer{State: "ready", tagsJSON: toTagsJSON(t)}
		}
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

// nodeAccessByID is Server.nodeAccess for a node named by ID rather than by path, as the batch route needs.
func nodeAccessByID(s *Server, r *http.Request, nodeID string) (*store.Node, string, error) {
	if !id.Valid("nod", nodeID) {
		return nil, "", nodeNotFound()
	}
	return nodeAccessWith(r.Context(), s.store, principalOf(r), nodeID)
}

// parseNodeIDs reads the ids of a batch: one to tagsBatch node IDs, separated by commas, each valid and each named once.
// The tags batch and the check of kept files (nodes_check.go) both read their ids with it.
func parseNodeIDs(raw string) ([]string, error) {
	if raw == "" {
		return nil, apierr.New(apierr.InvalidRequest, "ids must name one to 100 nodes")
	}
	parts := strings.Split(raw, ",")
	if len(parts) > tagsBatch {
		return nil, apierr.New(apierr.InvalidRequest, "ids must name one to 100 nodes")
	}
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		if !id.Valid("nod", p) || seen[p] {
			return nil, apierr.New(apierr.InvalidRequest, "ids must be distinct node IDs")
		}
		seen[p] = true
	}
	return parts, nil
}

// requeueStaleTags queues the current reader's read of a blob whose values are a previous reader's. A full queue, or a
// blob removed since the values were read, skips the read: the caller still serves the values.
func (s *Server) requeueStaleTags(ctx context.Context, accountID, blobID string) error {
	var err error
	if s.staleTagsHook != nil {
		err = s.staleTagsHook(blobID)
	}
	if err == nil {
		_, err = s.derivedPool.RequestTags(ctx, accountID, blobID, nil)
	}
	if errors.Is(err, derived.ErrBusy) || errors.Is(err, derived.ErrNoBlob) {
		return nil
	}
	return err
}

// withTags sets the tags of the audio files among items that have been read. It is one query for each batch of nodes, as
// withThumbnails is. An outsider gets none (decision 24 for a link's visitor, decision 188 for an external reader).
func (s *Server) withTags(ctx context.Context, p *auth.Principal, accountID string, items ...*nodeJSON) error {
	if p == nil || p.Outsider() {
		return nil
	}
	var ids []string
	byID := map[string]*nodeJSON{}
	for _, it := range items {
		if tagsEligible(it.Kind, it.MimeType) {
			ids = append(ids, it.ID)
			byID[it.ID] = it
		}
	}
	for start := 0; start < len(ids); start += thumbBatch {
		end := min(start+thumbBatch, len(ids))
		vals, err := s.store.AudioTagsFor(ctx, accountID, ids[start:end], s.derivedPool.TagsConverter())
		if err != nil {
			return err
		}
		for nid, t := range vals {
			if t.Stale {
				if err := s.requeueStaleTags(ctx, accountID, t.BlobID); err != nil {
					return err
				}
			}
			tj := toTagsJSON(t)
			byID[nid].Tags = &tj
		}
	}
	return nil
}
