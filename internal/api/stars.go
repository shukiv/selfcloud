// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// maxStarsPerUser is how many stars one user may hold, listed or not.
const maxStarsPerUser = 5000

// userCaller refuses the callers that have no user of their own: no caller at all, an installation admin, and an
// account key. A signed-in user, and a delegated token that acts as its user, pass. Stars, starred, recent and
// shared-by-recency belong to a user, so the key and the admin get forbidden, as /shared does.
func userCaller(p *auth.Principal, what string) error {
	if err := callerCheck(p); err != nil {
		return err
	}
	if p.Kind != auth.KindUser {
		return apierr.New(apierr.Forbidden, "only a user has "+what+"; an account key has none")
	}
	return nil
}

// changeCaller is userCaller for the calls that change a user's stars. A delegated token may change them only with
// write: a read-only token acts for its user's reading, never for its stars.
func changeCaller(p *auth.Principal, what string) error {
	if err := userCaller(p, what); err != nil {
		return err
	}
	if p.Token != nil && !p.Token.Write {
		return apierr.New(apierr.Forbidden, "a read-only token cannot change "+what)
	}
	return nil
}

// ownListCaller is the caller of the calls that clear or remove entries of the recent list. A delegated token has no
// part in them, whatever its scope or permissions: the list is the user's own, and only the user, signed in, clears it.
func ownListCaller(p *auth.Principal) error {
	if err := userCaller(p, "a recent list"); err != nil {
		return err
	}
	if p.Token != nil {
		return apierr.New(apierr.Forbidden, "a delegated token cannot clear or remove recent items; only the signed-in user can")
	}
	return nil
}

// starredItem is a node in the starred list, with the time it was starred.
type starredItem struct {
	nodeJSON
	StarredAt time.Time `json:"starred_at"`
	// Place is the name of the item's parent, when the caller reaches the parent; "" (omitted) at the top of a folder or
	// when the parent is out of reach (placeNames).
	Place string `json:"place,omitempty"`
}

// withStarred sets the starred flag of each node JSON in items from one query: the caller's own stars among them.
func (s *Server) withStarred(r *http.Request, userID string, items []*nodeJSON) error {
	ids := make([]string, len(items))
	for i, j := range items {
		ids[i] = j.ID
	}
	set, err := s.store.StarredAmong(r.Context(), userID, ids)
	if err != nil {
		return err
	}
	for _, j := range items {
		starred := set[j.ID]
		j.Starred = &starred
	}
	return nil
}

// handleStarNode stars a node for the caller. The caller must reach the node at any role, and a star past
// maxStarsPerUser is refused with conflict and reason limit. Starring again changes nothing.
func (s *Server) handleStarNode(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := changeCaller(p, "stars"); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	ctx := r.Context()
	if _, _, err := nodeAccessWith(ctx, s.store, p, nodeID); err != nil {
		return err
	}
	s.atWrite()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		// The reach is checked again inside the write, so a grant revoked during the request stops the star.
		n, _, err := nodeAccessWith(ctx, tx, p, nodeID)
		if err != nil {
			return err
		}
		has, err := tx.HasStar(ctx, p.UserID, nodeID)
		if err != nil {
			return err
		}
		if has {
			return nil
		}
		count, err := tx.CountStars(ctx, p.UserID)
		if err != nil {
			return err
		}
		if count >= s.starLimit {
			return apierr.Newf(apierr.Conflict, "you may star at most %d items; remove some stars first",
				s.starLimit).With("reason", "limit").With("limit", s.starLimit)
		}
		return tx.InsertStar(ctx, n.AccountID, p.UserID, nodeID, store.Now())
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleUnstarNode removes the caller's own star on a node. A signed-in user needs no reach for it: a star on a node
// that is trashed or no longer shared must still come off, or it would keep counting toward the limit. Any well-formed
// node ID answers 204, so the answer reveals nothing about the node. A token acting for the user needs write and reach
// to change a star, as starring does.
func (s *Server) handleUnstarNode(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := changeCaller(p, "stars"); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	ctx := r.Context()
	if p.Token != nil {
		if _, _, err := nodeAccessWith(ctx, s.store, p, nodeID); err != nil {
			return err
		}
	}
	s.atWrite()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if p.Token != nil {
			if _, _, err := nodeAccessWith(ctx, tx, p, nodeID); err != nil {
				return err
			}
		}
		return tx.DeleteStar(ctx, p.UserID, nodeID)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// listScanCap is how many of the caller's own rows one page of Starred, Recent or Played reads while it looks for
// `limit` rows that the caller reaches and the filter keeps.
func listScanCap(limit int) int { return min(10*limit, 2000) }

// reachedRow is a raw row of a user's own list with the node it names, which the caller reaches at role and which
// passes the filter.
type reachedRow[R any] struct {
	row  R
	node *store.Node
	role string
}

// reachScan pages the caller's own raw rows (fetch reads rows after a store cursor, no filter in SQL), keeps those whose
// node the caller reaches and the filter f keeps, and stops at page.Limit of them or after listScanCap rows. Reach comes
// before the filter, so a row the caller cannot reach never decides what a page holds: the filter's answer, the page's
// length and its cursor depend on rows the caller can see, and on nothing else but the count of the caller's own rows.
// next is the store cursor of the LAST SCANNED row (not the last returned), "" when no more rows may follow; the page
// may be short or empty with a cursor when the scan cap was reached.
func reachScan[R any](ctx context.Context, s *Server, p *auth.Principal, page store.Page, f store.ListFilter,
	fetch func(cursor string, n int) ([]R, error), nodeID func(R) string, cursorOf func(R) string,
) (hits []reachedRow[R], next string, err error) {
	scanCap := listScanCap(page.Limit)
	cursor, scanned, more := page.Cursor, 0, false
	for scanned < scanCap && len(hits) < page.Limit {
		n := min(max(page.Limit, 50), scanCap-scanned)
		rows, err := fetch(cursor, n)
		if err != nil {
			return nil, "", storeErr(err)
		}
		if len(rows) == 0 {
			more = false
			break
		}
		ids := make([]string, len(rows))
		for i, rw := range rows {
			ids[i] = nodeID(rw)
		}
		reach, err := reachRoles(ctx, s.store, p, ids)
		if err != nil {
			return nil, "", err
		}
		nodes, err := s.store.NodesByID(ctx, p.AccountID, ids)
		if err != nil {
			return nil, "", err
		}
		used := len(rows)
		for i, rw := range rows {
			node, role := nodes[ids[i]], reach[ids[i]]
			if node == nil || role == "" || !f.Match(node) {
				continue
			}
			hits = append(hits, reachedRow[R]{row: rw, node: node, role: role})
			if len(hits) == page.Limit {
				used = i + 1
				break
			}
		}
		scanned += used
		cursor = cursorOf(rows[used-1])
		more = used < len(rows) || len(rows) == n
		if !more {
			break
		}
	}
	if more {
		next = cursor
	}
	return hits, next, nil
}

// handleListStarred lists the caller's starred items, newest star first. A star on a node the caller no longer
// reaches, or one in the trash, stays in the database and is not listed. The type and modified filters run after the
// reach check, so a page can come back shorter than its limit, or empty, and still carry a next_cursor (reachScan).
func (s *Server) handleListStarred(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := userCaller(p, "stars"); err != nil {
		return err
	}
	page, err := pageParams(r)
	if err != nil {
		return err
	}
	if page.Cursor != "" {
		page.Cursor, err = s.openListCursor("starred", p.UserID, page.Cursor)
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
		func(c string, n int) ([]store.Star, error) {
			return s.store.StarsPage(ctx, p.UserID, filter, store.Page{Limit: n, Cursor: c})
		},
		func(st store.Star) string { return st.NodeID },
		func(st store.Star) string { return store.StarCursorOf(st, filter) })
	if err != nil {
		return err
	}
	out := listResponse[starredItem]{Items: []starredItem{}}
	for _, h := range hits {
		j := toNodeJSON(h.node)
		j.Role = h.role
		starred := true
		j.Starred = &starred
		out.Items = append(out.Items, starredItem{nodeJSON: j, StarredAt: h.row.CreatedAt})
	}
	ptrs := make([]*nodeJSON, len(out.Items))
	for i := range out.Items {
		ptrs[i] = &out.Items[i].nodeJSON
	}
	places, err := s.placesOfItems(ctx, p, ptrs)
	if err != nil {
		return err
	}
	for i := range out.Items {
		out.Items[i].Place = places[i]
	}
	if err := s.withTargets(ctx, p, ptrs...); err != nil {
		return err
	}
	if next != "" {
		out.NextCursor, err = s.sealListCursor("starred", p.UserID, next)
		if err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
