// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// subtitleFormats are the subtitle files a video may have beside it, in the order they are offered.
var subtitleFormats = []string{"vtt", "srt"}

// subtitleJSON is one subtitle file that sits beside a file: the same name without the extension, and .vtt or .srt.
type subtitleJSON struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
}

// subtitleStem is the name of a file without its last extension. A name with no dot is its own stem.
func subtitleStem(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[:i]
	}
	return name
}

// handleListSubtitles lists the subtitle files beside a file the caller reaches. A subtitle the caller cannot reach is not
// listed; a subtitle the server will not serve (a file that may not be downloaded) is listed here and refused by its own
// content route, so the client shows no track for it.
func (s *Server) handleListSubtitles(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := callerCheck(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	ctx := r.Context()
	n, role, err := nodeAccessWith(ctx, s.store, p, nodeID)
	if err != nil {
		return err
	}
	out := []subtitleJSON{}
	if n.Kind != store.KindFile || n.ParentID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"items": out, "embedded": embeddedTracksJSON{State: "off", Tracks: []thumb.EmbeddedTrack{}}})
		return nil
	}
	stem := subtitleStem(n.Name)
	for _, ext := range subtitleFormats {
		_, key, err := names.Clean(stem + "." + ext)
		if err != nil {
			continue
		}
		sib, err := s.store.Child(ctx, n.AccountID, n.ParentID, key)
		if err != nil || sib.Kind != store.KindFile || sib.TrashedAt != nil {
			continue
		}
		if _, _, err := nodeAccessWith(ctx, s.store, p, sib.ID); err != nil {
			continue
		}
		out = append(out, subtitleJSON{ID: sib.ID, Name: sib.Name, Format: ext})
	}
	state, tracks, err := s.embeddedTracks(r, n, role, true)
	if err != nil {
		return err
	}
	if state == "pending" {
		w.Header().Set("Retry-After", "2")
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "embedded": embeddedTracksJSON{State: state, Tracks: tracks}})
	return nil
}

type embeddedTracksJSON struct {
	State  string                `json:"state"`
	Tracks []thumb.EmbeddedTrack `json:"tracks"`
}

func (s *Server) embeddedTracks(r *http.Request, n *store.Node, role string, start bool) (string, []thumb.EmbeddedTrack, error) {
	empty := []thumb.EmbeddedTrack{}
	if !s.settings().Media.EmbeddedTracks || !s.derivedPool.VideoAvailable() || !strings.HasPrefix(n.MimeType, "video/") {
		return "off", empty, nil
	}
	restricted, err := s.downloadRestricted(r.Context(), n, role)
	if err != nil {
		return "", nil, err
	}
	if restricted {
		return "off", empty, nil
	}
	ans, err := s.derivedPool.PeekMediaProbe(r.Context(), n.AccountID, n.BlobID)
	if err != nil {
		return "", nil, err
	}
	if ans.State == "" && start {
		p := principalOf(r)
		key := string(p.Kind) + ":" + p.ID
		ans, err = s.derivedPool.RequestMediaProbe(r.Context(), n.AccountID, n.BlobID,
			func() error { return s.rateLimit("media.tracks", key) })
		if err != nil && err != derived.ErrBusy {
			return "", nil, err
		}
	}
	switch ans.State {
	case "":
		return "pending", empty, nil
	case store.DerivedPending:
		return "pending", empty, nil
	case store.DerivedFailed:
		return "failed", empty, nil
	case store.DerivedReady:
		data, err := s.readDerived(n.AccountID, ans.Row)
		if err != nil {
			return "failed", empty, nil
		}
		probe, err := thumb.ParseMediaProbe(data)
		if err != nil {
			return "failed", empty, nil
		}
		if !probe.HasVideo {
			return "off", empty, nil
		}
		return "ready", probe.Tracks, nil
	default:
		return "failed", empty, nil
	}
}

func (s *Server) readDerived(accountID string, row *store.Derived) ([]byte, error) {
	f, err := s.derivedPool.Open(accountID, row.ID)
	if err != nil {
		return nil, fmt.Errorf("api: open embedded media result: %w", err)
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, (4<<20)+1))
}

func (s *Server) handleGetEmbeddedSubtitle(w http.ResponseWriter, r *http.Request) error {
	if err := callerCheck(principalOf(r)); err != nil {
		return err
	}
	n, role, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if n.Kind != store.KindFile || !strings.HasPrefix(n.MimeType, "video/") {
		return notFound("subtitle")
	}
	index, err := strconv.Atoi(r.PathValue("i"))
	if err != nil || index < 0 || index >= 64 {
		return notFound("subtitle")
	}
	state, tracks, err := s.embeddedTracks(r, n, role, true)
	if err != nil {
		return err
	}
	if state == "pending" {
		return embeddedPending(w, 5)
	}
	if state == "failed" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "unavailable"})
		return nil
	}
	if state == "off" || index >= len(tracks) || !tracks[index].Supported {
		return notFound("subtitle")
	}
	indices, containerIndex := embeddedSubtitleMapping(tracks, index)
	container, err := s.derivedPool.PeekMediaContainer(r.Context(), n.AccountID, n.BlobID)
	if err != nil {
		return err
	}
	if container.State == "" {
		p := principalOf(r)
		key := string(p.Kind) + ":" + p.ID
		container, err = s.derivedPool.RequestMediaContainer(r.Context(), n.AccountID, n.BlobID, indices,
			func() error { return s.rateLimit("media.tracks", key) })
		if errors.Is(err, derived.ErrBusy) {
			return embeddedPending(w, 5)
		}
		if err != nil {
			return err
		}
	}
	if container.State == store.DerivedPending {
		return embeddedPending(w, 5)
	}
	if container.State == store.DerivedFailed {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "unavailable"})
		return nil
	}
	ans, err := s.derivedPool.PeekMediaSubtitle(r.Context(), n.AccountID, n.BlobID, index)
	if err != nil {
		return err
	}
	if ans.State == "" {
		p := principalOf(r)
		key := string(p.Kind) + ":" + p.ID
		ans, err = s.derivedPool.RequestMediaSubtitle(r.Context(), n.AccountID, n.BlobID, container.Row.ID, index, containerIndex,
			func() error { return s.rateLimit("media.tracks", key) })
		if errors.Is(err, derived.ErrBusy) {
			return embeddedPending(w, 5)
		}
		if err != nil {
			return err
		}
	}
	switch ans.State {
	case store.DerivedReady:
		data, err := s.readDerived(n.AccountID, ans.Row)
		if err != nil {
			return err
		}
		if len(data) > 4<<20 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "unavailable"})
			return nil
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "private")
		_, err = w.Write(data)
		return err
	case store.DerivedFailed:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"code": "unavailable"})
		return nil
	default:
		return embeddedPending(w, 5)
	}
}

func embeddedSubtitleMapping(tracks []thumb.EmbeddedTrack, index int) ([]int, int) {
	containerIndex := 0
	indices := make([]int, 0, len(tracks))
	for i, track := range tracks {
		if track.Supported {
			indices = append(indices, i)
			if i < index {
				containerIndex++
			}
		}
	}
	return indices, containerIndex
}

func embeddedPending(w http.ResponseWriter, retry int) error {
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "pending"})
	return nil
}

func (s *Server) handleGetChapters(w http.ResponseWriter, r *http.Request) error {
	if err := callerCheck(principalOf(r)); err != nil {
		return err
	}
	n, role, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if n.Kind != store.KindFile || !strings.HasPrefix(n.MimeType, "video/") {
		writeJSON(w, http.StatusOK, map[string]any{"state": "off", "chapters": []thumb.Chapter{}})
		return nil
	}
	state, _, err := s.embeddedTracks(r, n, role, true)
	if err != nil {
		return err
	}
	if state == "pending" {
		return embeddedPending(w, 2)
	}
	if state == "off" {
		writeJSON(w, http.StatusOK, map[string]any{"state": "off", "chapters": []thumb.Chapter{}})
		return nil
	}
	if state == "failed" {
		writeJSON(w, http.StatusOK, map[string]any{"state": "failed", "chapters": []thumb.Chapter{}})
		return nil
	}
	ans, err := s.derivedPool.PeekMediaProbe(r.Context(), n.AccountID, n.BlobID)
	if err != nil {
		return err
	}
	if ans.Row == nil {
		return embeddedPending(w, 2)
	}
	data, err := s.readDerived(n.AccountID, ans.Row)
	if err != nil {
		return err
	}
	probe, err := thumb.ParseMediaProbe(data)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"state": "failed", "chapters": []thumb.Chapter{}})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "ready", "chapters": probe.Chapters})
	return nil
}
