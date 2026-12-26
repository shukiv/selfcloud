// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// scopeFixture is three folders (two team spaces and a third standing for the personal one), each with one
// trashed file, all managed by the account key.
type scopeFixture struct {
	*sharingFixture
	a, b, p    string // folder ids
	ia, ib, ip string // the trashed file in each
}

func newScopeFixture(t *testing.T) *scopeFixture {
	t.Helper()
	fx := newSharingFixture(t)
	sf := &scopeFixture{sharingFixture: fx, a: fx.fld.ID}
	sf.b = newFolder(t, fx.s, fx.key, fx.acc.ID, "SpaceB").ID
	sf.p = newFolder(t, fx.s, fx.key, fx.acc.ID, "Mine").ID
	trash := func(fld, name string) string {
		n := putNode(t, fx.s, fx.key, fld, name, "x")
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID, fx.key, nil), 204)
		return n.ID
	}
	sf.ia, sf.ib, sf.ip = trash(sf.a, "/ta.txt"), trash(sf.b, "/tb.txt"), trash(sf.p, "/tp.txt")
	return sf
}

// left is the set of ids the account key still sees in the trash.
func (sf *scopeFixture) left(t *testing.T) map[string]bool {
	t.Helper()
	m := map[string]bool{}
	for _, id := range trashItems(t, sf.sharingFixture, sf.key) {
		m[id] = true
	}
	return m
}

// rawPost posts a raw body, or none at all when hasBody is false.
func rawPost(t *testing.T, s *Server, path, cred, body string, hasBody bool) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if hasBody {
		req = httptest.NewRequest("POST", path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req = httptest.NewRequest("POST", path, nil)
	}
	req.Header.Set("Authorization", "Bearer "+cred)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func wantLeft(t *testing.T, got map[string]bool, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for _, id := range want {
		ok = ok && got[id]
	}
	if !ok {
		t.Errorf("trash holds %v, want %v", got, want)
	}
}

// TestEmptyTrashBodyFolderScopesTheEmpty: an older web bundle sends {"folder"} as a JSON body; with no query
// folder it empties only that space.
func TestEmptyTrashBodyFolderScopesTheEmpty(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	wantStatus(t, call(t, sf.s, "POST", "/api/v1/trash/empty", sf.key, map[string]any{"folder": sf.a}), 200)
	wantLeft(t, sf.left(t), sf.ib, sf.ip)
}

// TestEmptyTrashQueryFolderWinsOverBody: the query folder is used and the body is ignored.
func TestEmptyTrashQueryFolderWinsOverBody(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	wantStatus(t, call(t, sf.s, "POST", "/api/v1/trash/empty?folder="+sf.a, sf.key, map[string]any{"folder": sf.b}), 200)
	wantLeft(t, sf.left(t), sf.ib, sf.ip)
}

// TestEmptyTrashWithoutAFolderEmptiesAll: no body, an empty body, {} and {"folder":""} keep today's behaviour.
func TestEmptyTrashWithoutAFolderEmptiesAll(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body    string
		hasBody bool
	}{
		"no body":      {"", false},
		"empty body":   {"", true},
		"empty object": {"{}", true},
		"empty folder": {`{"folder":""}`, true},
		"null folder":  {`{"folder":null}`, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sf := newScopeFixture(t)
			wantStatus(t, rawPost(t, sf.s, "/api/v1/trash/empty", sf.key, c.body, c.hasBody), 200)
			wantLeft(t, sf.left(t))
		})
	}
}

// TestEmptyTrashRefusesABadBody: a body that is not JSON or names no valid folder is a 400, never a silent "all".
func TestEmptyTrashRefusesABadBody(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	for _, body := range []string{`{"folder":"nope"}`, "not json", `{"folder":5}`} {
		wantStatus(t, rawPost(t, sf.s, "/api/v1/trash/empty", sf.key, body, true), 400)
	}
	wantLeft(t, sf.left(t), sf.ia, sf.ib, sf.ip)
}

// TestEmptyTrashBodyFolderOutOfTokenScope: a token that does not reach the body's folder gets the answer the
// query gives, and nothing is purged.
func TestEmptyTrashBodyFolderOutOfTokenScope(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	tok := mintFor(t, sf.s, sf.key, sf.acc.ID, map[string]any{"folders": []string{sf.a}, "permissions": "write"})
	viaQuery := call(t, sf.s, "POST", "/api/v1/trash/empty?folder="+sf.b, tok, nil)
	viaBody := call(t, sf.s, "POST", "/api/v1/trash/empty", tok, map[string]any{"folder": sf.b})
	wantStatus(t, viaQuery, 404)
	wantStatus(t, viaBody, viaQuery.Code)
	if !strings.Contains(viaBody.Body.String(), `"not_found"`) {
		t.Errorf("body answer %q is not not_found", viaBody.Body.String())
	}
	wantLeft(t, sf.left(t), sf.ia, sf.ib, sf.ip)
}

// TestEmptyTrashBodyWithoutCutoffEmptiesTheFolderFully: an old client sends no trashed_before; that means no
// cutoff, so the named space is emptied completely.
func TestEmptyTrashBodyWithoutCutoffEmptiesTheFolderFully(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	wantStatus(t, rawPost(t, sf.s, "/api/v1/trash/empty", sf.key, `{"folder":"`+sf.a+`"}`, true), 200)
	wantLeft(t, sf.left(t), sf.ib, sf.ip)
}

// TestEmptyTrashRefusesAnOversizedBody: the fallback reads at most 4 KiB; a larger body is refused and nothing is purged.
func TestEmptyTrashRefusesAnOversizedBody(t *testing.T) {
	t.Parallel()
	sf := newScopeFixture(t)
	big := `{"folder":"` + sf.a + `","pad":"` + strings.Repeat("x", 5000) + `"}`
	wantStatus(t, rawPost(t, sf.s, "/api/v1/trash/empty", sf.key, big, true), 400)
	wantLeft(t, sf.left(t), sf.ia, sf.ib, sf.ip)
}
