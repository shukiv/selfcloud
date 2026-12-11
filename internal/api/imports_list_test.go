// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// importList is one page of the caller's imports, as GET /imports answers it.
type importList struct {
	Imports []importJSON `json:"imports"`
	Next    *string      `json:"next"`
}

// archiveAs uploads data as an import archive of the session's user, and returns the upload's ID.
func archiveAs(t *testing.T, s *Server, sess testSession, name string, data []byte) string {
	t.Helper()
	rec := upSession(t, s, sess, "POST", "/api/v1/uploads", map[string]string{
		"Upload-Length": strconv.Itoa(len(data)), "Upload-Metadata": md("kind", "import", "name", name)}, nil, 0)
	upl := uploadID(t, rec)
	rec = upSession(t, s, sess, "PATCH", "/api/v1/uploads/"+upl, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "0"}, bytes.NewReader(data), int64(len(data)))
	wantStatus(t, rec, http.StatusNoContent)
	return upl
}

// TestListImportsShowsOnlyTheCallersOwnNewestFirst: the list holds the caller's own imports, newest first, and never
// another user's, even one into the same installation.
func TestListImportsShowsOnlyTheCallersOwnNewestFirst(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	first := fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, photosZip)), "")
	// A paused import is not unfinished for the one-per-source rule, so a second import may start.
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+first.ID+"/pause", nil), http.StatusOK)
	// The list is newest first by created_at, which has a millisecond: the second import waits 2 ms, so the two cannot tie.
	time.Sleep(2 * time.Millisecond)
	second := fx.startOK(t, fx.archive(t, "two.zip", zipArchive(t, photosZip)), "")

	// Bob starts an import of his own, into his personal folder.
	bob, bobSess := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "bob@example.com")
	bobFolder, err := fx.s.store.PersonalFolder(context.Background(), fx.acc.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobArchive := archiveAs(t, fx.s, bobSess, "bob.zip", zipArchive(t, photosZip))
	bobImp := decode[importJSON](t, callSession(t, fx.s, bobSess, "POST", "/api/v1/imports",
		map[string]any{"source": "archive", "upload": bobArchive, "folder": bobFolder.ID}))

	list := decode[importList](t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports", nil))
	if len(list.Imports) != 2 {
		t.Fatalf("Ann sees %d imports, want her own 2: %+v", len(list.Imports), list.Imports)
	}
	if list.Imports[0].ID != second.ID || list.Imports[1].ID != first.ID {
		t.Fatalf("order = %s, %s; want newest first (%s, %s)", list.Imports[0].ID, list.Imports[1].ID, second.ID, first.ID)
	}
	for _, im := range list.Imports {
		if im.ID == bobImp.ID {
			t.Fatalf("Ann's list shows Bob's import %s", bobImp.ID)
		}
	}
	bobList := decode[importList](t, callSession(t, fx.s, bobSess, "GET", "/api/v1/imports", nil))
	if len(bobList.Imports) != 1 || bobList.Imports[0].ID != bobImp.ID {
		t.Fatalf("Bob's list = %+v, want only his own import", bobList.Imports)
	}
}

// TestListImportsPagesByKeyset: a page holds limit imports and a next token, the next page holds the rest, and the last
// page has no next. A malformed token is refused.
func TestListImportsPagesByKeyset(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	var ids []string
	for i := 0; i < 3; i++ {
		im := fx.startOK(t, fx.archive(t, "p.zip", zipArchive(t, photosZip)), "")
		ids = append(ids, im.ID)
		wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+im.ID+"/pause", nil), http.StatusOK)
	}
	page := decode[importList](t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports?limit=2", nil))
	if len(page.Imports) != 2 || page.Next == nil {
		t.Fatalf("first page = %d imports, next %v; want 2 and a next token", len(page.Imports), page.Next)
	}
	rest := decode[importList](t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports?limit=2&after="+*page.Next, nil))
	if len(rest.Imports) != 1 || rest.Next != nil {
		t.Fatalf("second page = %d imports, next %v; want 1 and no next", len(rest.Imports), rest.Next)
	}
	seen := map[string]bool{}
	for _, im := range append(page.Imports, rest.Imports...) {
		if seen[im.ID] {
			t.Fatalf("import %s is listed twice", im.ID)
		}
		seen[im.ID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("the pages hold %d distinct imports, want 3", len(seen))
	}
	wantStatus(t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports?after=not-a-token", nil), http.StatusBadRequest)
	wantStatus(t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports?limit=0", nil), http.StatusBadRequest)
}

// TestListImportsRefusesAnAdminAndAnAccountKey: the list is for a signed-in user, as the other import routes are.
func TestListImportsRefusesAnAdminAndAnAccountKey(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	wantStatus(t, call(t, fx.s, "GET", "/api/v1/imports", fx.key, nil), http.StatusForbidden)
	wantStatus(t, call(t, fx.s, "GET", "/api/v1/imports", fx.admin, nil), http.StatusForbidden)
}

// TestAccountShowsTheArchiveSwitch: the account's own read carries the switch, so Manage can show it, and the switch
// follows a change. The installation's own switch is shown too, since an account's switch does nothing while it is off.
func TestAccountShowsTheArchiveSwitch(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	acc := decode[map[string]any](t, call(t, fx.s, "GET", "/api/v1/accounts/"+fx.acc.ID, fx.key, nil))
	if acc["imports_archive"] != true || acc["imports_archive_available"] != true {
		t.Fatalf("account read = %v, want the archive switch on and available", acc)
	}
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/accounts/"+fx.acc.ID+"/imports/archive", fx.key,
		map[string]any{"enabled": false}), http.StatusOK)
	acc = decode[map[string]any](t, call(t, fx.s, "GET", "/api/v1/accounts/"+fx.acc.ID, fx.key, nil))
	if acc["imports_archive"] != false {
		t.Fatalf("after the switch is off, the read = %v", acc)
	}
}
