// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/shukiv/selfcloud/internal/store"
)

// checkedFile is the version of a kept file as the check route answers it: what the web app compares with its copy.
type checkedFile struct {
	ETag     string `json:"etag"`
	Size     int64  `json:"size"`
	MimeType string `json:"mime_type"`
}

// handleNodesCheck answers, for up to tagsBatch files the installed web app keeps offline, the version each has now:
// GET /api/v1/nodes/check?ids=nod_a,nod_b (decision 280). Reach is nodeAccessByID's, as in the tags batch: a node the
// caller cannot read, one in the trash, one that does not exist and one that is not a file are all left out, with the
// same answer for each, and the web app deletes its copy of every one left out. A file whose no-download rule binds
// the caller is left out too, so the app deletes its copy. Any other error fails the whole request,
// so a passing store fault never reads as "gone". The route works whether or not offline.enabled is on: it answers only
// what the caller can already read with a stat.
//
// Outsiders: the route admits no link visitor (no link flag), so a share link's visitor is refused with forbidden before
// this handler runs; it builds no external reader (no ext flag), so a signed-in reader reaches only their own account; a
// token reaches only its folders; and an installation admin's request is refused with the forbidden that nodeAccessByID
// gives it.
func (s *Server) handleNodesCheck(w http.ResponseWriter, r *http.Request) error {
	ids, err := parseNodeIDs(r.URL.Query().Get("ids"))
	if err != nil {
		return err
	}
	p := principalOf(r)
	// Each request walks up to tagsBatch nodes for access, so the requests themselves are counted; a refused one is 429
	// for the whole request.
	if err := s.rateLimit("nodes.check", string(p.Kind)+":"+p.ID); err != nil {
		return err
	}
	items := make(map[string]checkedFile, len(ids))
	for _, nid := range ids {
		n, role, err := nodeAccessByID(s, r, nid)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return err
		}
		if n.Kind != store.KindFile {
			continue
		}
		restricted, err := s.downloadRestricted(r.Context(), n, role)
		if err != nil {
			return err
		}
		if restricted {
			continue
		}
		items[nid] = checkedFile{ETag: nodeETag(n), Size: n.Size, MimeType: n.MimeType}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}
