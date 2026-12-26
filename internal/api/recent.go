// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// recentItem is a node in the recent list, with the caller's last view and edit of it.
type recentItem struct {
	nodeJSON
	ViewedAt *time.Time `json:"viewed_at"`
	EditedAt *time.Time `json:"edited_at"`
	LastAt   time.Time  `json:"last_at"`
	// Place is the name of the item's parent, when the caller reaches the parent (placeNames).
	Place string `json:"place,omitempty"`
}

// handleListRecent lists the caller's recent items, the latest first. As for stars, an item the caller no longer
// reaches or that is in the trash is kept in the database and not listed, and the filters run after the reach check
// (reachScan), so a page can come back shorter or empty and still carry a next_cursor.
func (s *Server) handleListRecent(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := userCaller(p, "a recent list"); err != nil {
		return err
	}
	page, err := pageParams(r)
	if err != nil {
		return err
	}
	if page.Cursor != "" {
		page.Cursor, err = s.openListCursor("recent", p.UserID, page.Cursor)
		if err != nil {
			return listCursorBad
		}
	}
	filter, err := listFilterParams(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	hits, next, err := reachScan(ctx, s, p, page, filter,
		func(c string, n int) ([]store.RecentRow, error) {
			return s.store.RecentPage(ctx, p.UserID, filter, store.Page{Limit: n, Cursor: c})
		},
		func(rw store.RecentRow) string { return rw.NodeID },
		func(rw store.RecentRow) string { return store.RecentCursorOf(rw, filter) })
	if err != nil {
		return err
	}
	var items []recentItem
	for _, h := range hits {
		j := toNodeJSON(h.node)
		j.Role = h.role
		items = append(items, recentItem{nodeJSON: j, ViewedAt: h.row.ViewedAt, EditedAt: h.row.EditedAt, LastAt: h.row.LastAt})
	}
	kept := make([]*nodeJSON, len(items))
	for i := range items {
		kept[i] = &items[i].nodeJSON
	}
	places, err := s.placesOfItems(ctx, p, kept)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Place = places[i]
	}
	if err := s.withTargets(r.Context(), p, kept...); err != nil {
		return err
	}
	if err := s.withStarred(r, p.UserID, kept); err != nil {
		return err
	}
	out := listResponse[recentItem]{Items: []recentItem{}}
	out.Items = append(out.Items, items...)
	if next != "" {
		out.NextCursor, err = s.sealListCursor("recent", p.UserID, next)
		if err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// handleClearRecent empties the caller's recent list.
func (s *Server) handleClearRecent(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := ownListCaller(p); err != nil {
		return err
	}
	s.atWrite()
	err := s.store.Write(r.Context(), func(tx *store.Tx) error {
		return tx.DeleteAllRecent(r.Context(), p.UserID)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleRemoveRecent removes one entry from the caller's recent list. It answers 204 whether or not the entry was
// there, and it does not check reach: the entry is the caller's own, and removing it reveals nothing. Only the
// signed-in user may do it; a token may not.
func (s *Server) handleRemoveRecent(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := ownListCaller(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	s.atWrite()
	err := s.store.Write(r.Context(), func(tx *store.Tx) error {
		return tx.DeleteRecent(r.Context(), p.UserID, nodeID)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
