// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
)

// The tests of this file stay serial.

// checkPath is the check route for the given node IDs.
func checkPath(ids ...string) string { return "/api/v1/nodes/check?ids=" + strings.Join(ids, ",") }

// checkedItems decodes an answer of the check route.
func checkedItems(t *testing.T, rec *httptest.ResponseRecorder) map[string]checkedFile {
	t.Helper()
	wantStatus(t, rec, http.StatusOK)
	return decode[struct {
		Items map[string]checkedFile `json:"items"`
	}](t, rec).Items
}

// TestNodesCheckAnswersAFileAsItsStatDoes: a readable file is answered with the etag, size and media type of its stat,
// and a write changes the etag. The route answers while offline.enabled is off, its default.
func TestNodesCheckAnswersAFileAsItsStatDoes(t *testing.T) {
	fx := newSharingFixture(t)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.mp3", "audio/mpeg", []byte("not really audio"))

	rec := call(t, fx.s, "GET", checkPath(song.ID), fx.key, nil)
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control %q, want private, no-store", got)
	}
	stat := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID, fx.key, nil))
	want := checkedFile{ETag: stat.ETag, Size: stat.Size, MimeType: stat.MimeType}
	if got := checkedItems(t, rec); len(got) != 1 || got[song.ID] != want || want.ETag == "" || want.MimeType != "audio/mpeg" {
		t.Fatalf("check = %+v, want %+v from the stat", got, want)
	}

	wantStatus(t, rawCall(t, fx.s, "PUT", "/api/v1/nodes/"+song.ID+"/content", fx.key, "a longer body than before",
		map[string]string{"If-Match": stat.ETag}), http.StatusOK)
	after := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID, fx.key, nil))
	got := checkedItems(t, call(t, fx.s, "GET", checkPath(song.ID), fx.key, nil))[song.ID]
	if got.ETag == stat.ETag || got.ETag != after.ETag || got.Size != after.Size || got.MimeType != after.MimeType {
		t.Fatalf("after a write: check %+v, stat etag %q size %d, old etag %q", got, after.ETag, after.Size, stat.ETag)
	}
}

// TestNodesCheckLeavesOutWhatTheCallerCannotRead: a folder, a shortcut, a trashed file, a missing ID, another account's
// file and a file only another user reads are all left out, and each one asked alone gets exactly the answer of an
// empty items map. A file the caller reads is answered beside them.
func TestNodesCheckLeavesOutWhatTheCallerCannotRead(t *testing.T) {
	fx := newSharingFixture(t)
	shortcut, _ := makeShortcut(t, fx, fx.a.ID, fx.deep.ID)["id"].(string)
	trashed := putNode(t, fx.s, fx.key, fx.fld.ID, "/trashed.txt", "gone")
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+trashed.ID, fx.key, nil), http.StatusNoContent)
	otherAcc, otherKey := newAccount(t, fx.s, fx.admin, "Other")
	theirs := putNode(t, fx.s, otherKey, newFolder(t, fx.s, otherKey, otherAcc.ID, "Theirs").ID, "/theirs.txt", "theirs")
	// bob reads the deep file; ann has no role anywhere in the folder.
	fx.setPerm(t, fx.deep.ID, fx.bob.ID, "viewer")

	empty := rawCall(t, fx.s, "GET", checkPath(id.New("nod")), fx.key, "", nil)
	if got := checkedItems(t, empty); len(got) != 0 {
		t.Fatalf("a missing ID: %v", got)
	}
	if body := strings.TrimSpace(empty.Body.String()); body != `{"items":{}}` {
		t.Fatalf("the empty answer is %s", body)
	}
	for _, c := range []struct {
		what, id string
		as       func(path string) *httptest.ResponseRecorder
	}{
		{"a folder", fx.a.ID, nil},
		{"a shortcut", shortcut, nil},
		{"a trashed file", trashed.ID, nil},
		{"another account's file", theirs.ID, nil},
		{"a file only another user reads", fx.deep.ID, func(path string) *httptest.ResponseRecorder {
			return callSession(t, fx.s, fx.annSess, "GET", path, nil)
		}},
	} {
		ask := func(path string) *httptest.ResponseRecorder { return call(t, fx.s, "GET", path, fx.key, nil) }
		if c.as != nil {
			ask = c.as
		}
		rec := ask(checkPath(c.id))
		wantStatus(t, rec, http.StatusOK)
		if !bytes.Equal(rec.Body.Bytes(), empty.Body.Bytes()) {
			t.Errorf("%s asked alone: %s, want %s", c.what, rec.Body, empty.Body)
		}
	}

	// Together with a file the caller reads, only that file is answered.
	got := checkedItems(t, call(t, fx.s, "GET", checkPath(fx.a.ID, shortcut, trashed.ID, theirs.ID, fx.sib.ID), fx.key, nil))
	if _, ok := got[fx.sib.ID]; len(got) != 1 || !ok {
		t.Errorf("a mixed request: %v, want the readable file alone", got)
	}
	if got := checkedItems(t, callSession(t, fx.s, fx.bobSess, "GET", checkPath(fx.deep.ID), nil)); len(got) != 1 {
		t.Errorf("bob, who reads the file: %v", got)
	}
}

// noDownload sets the no_download flag of a node, as the account key.
func (fx *sharingFixture) noDownload(t *testing.T, nodeID string, on bool) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+nodeID, fx.key, map[string]any{"no_download": on}), http.StatusOK)
}

// TestNodesCheckLeavesOutAFileWhoseNoDownloadRuleBindsTheCaller: a viewer or a commenter, who may not download a file
// under no_download, gets the answer of an empty items map for it, so the app deletes its offline copy; the answer
// returns when the flag is cleared. A contributor, an editor and the account key are answered under the same flag.
func TestNodesCheckLeavesOutAFileWhoseNoDownloadRuleBindsTheCaller(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.deep.ID, fx.bob.ID, "viewer")
	empty := rawCall(t, fx.s, "GET", checkPath(id.New("nod")), fx.key, "", nil)
	asBob := func() *httptest.ResponseRecorder {
		return callSession(t, fx.s, fx.bobSess, "GET", checkPath(fx.deep.ID), nil)
	}

	if got := checkedItems(t, asBob()); len(got) != 1 {
		t.Fatalf("before the flag: %v", got)
	}
	fx.noDownload(t, fx.deep.ID, true)
	rec := asBob()
	wantStatus(t, rec, http.StatusOK)
	if !bytes.Equal(rec.Body.Bytes(), empty.Body.Bytes()) {
		t.Fatalf("a viewer under no_download: %s, want %s", rec.Body, empty.Body)
	}
	fx.noDownload(t, fx.deep.ID, false)
	if got := checkedItems(t, asBob()); len(got) != 1 {
		t.Fatalf("after the flag is cleared: %v", got)
	}

	fx.noDownload(t, fx.deep.ID, true)
	for _, c := range []struct {
		role string
		left bool
	}{{"commenter", true}, {"viewer", true}, {"contributor", false}, {"editor", false}} {
		fx.setPerm(t, fx.deep.ID, fx.ann.ID, c.role)
		rec := callSession(t, fx.s, fx.annSess, "GET", checkPath(fx.deep.ID), nil)
		if c.left {
			wantStatus(t, rec, http.StatusOK)
			if !bytes.Equal(rec.Body.Bytes(), empty.Body.Bytes()) {
				t.Errorf("a %s under no_download: %s, want %s", c.role, rec.Body, empty.Body)
			}
		} else if got := checkedItems(t, rec); len(got) != 1 {
			t.Errorf("a %s under no_download: %v, want the file", c.role, got)
		}
	}
	if got := checkedItems(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), fx.key, nil)); len(got) != 1 {
		t.Errorf("the account key under no_download: %v", got)
	}
}

// TestNodesCheckLeavesOutAFileUnderANoDownloadFolder: no_download on an ancestor folder of the file, not on the file, binds
// the viewer too.
func TestNodesCheckLeavesOutAFileUnderANoDownloadFolder(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.deep.ID, fx.bob.ID, "viewer")
	fx.noDownload(t, fx.a.ID, true)
	if got := checkedItems(t, callSession(t, fx.s, fx.bobSess, "GET", checkPath(fx.deep.ID), nil)); len(got) != 0 {
		t.Fatalf("a viewer, no_download on an ancestor: %v", got)
	}
	if got := checkedItems(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), fx.key, nil)); len(got) != 1 {
		t.Fatalf("the account key, no_download on an ancestor: %v", got)
	}
}

// TestNodesCheckLeavesOutAFileInASpaceThatTurnsDownloadsOffForViewers: the team space setting no_download_for_viewers
// binds a viewer, not an editor.
func TestNodesCheckLeavesOutAFileInASpaceThatTurnsDownloadsOffForViewers(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.deep.ID, fx.bob.ID, "viewer")
	fx.setPerm(t, fx.deep.ID, fx.ann.ID, "editor")
	fx.settings(t, fx.fld.ID, map[string]any{"no_download_for_viewers": true})
	if got := checkedItems(t, callSession(t, fx.s, fx.bobSess, "GET", checkPath(fx.deep.ID), nil)); len(got) != 0 {
		t.Errorf("a viewer, downloads off for viewers: %v", got)
	}
	if got := checkedItems(t, callSession(t, fx.s, fx.annSess, "GET", checkPath(fx.deep.ID), nil)); len(got) != 1 {
		t.Errorf("an editor, downloads off for viewers: %v", got)
	}
}

// TestNodesCheckAnswersOnlyTheFilesTheViewerMayStillDownload: in a mixed request, the restricted file is left out and
// the other is answered.
func TestNodesCheckAnswersOnlyTheFilesTheViewerMayStillDownload(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.deep.ID, fx.bob.ID, "viewer")
	fx.setPerm(t, fx.sib.ID, fx.bob.ID, "viewer")
	fx.noDownload(t, fx.deep.ID, true)
	got := checkedItems(t, callSession(t, fx.s, fx.bobSess, "GET", checkPath(fx.deep.ID, fx.sib.ID), nil))
	if _, ok := got[fx.sib.ID]; len(got) != 1 || !ok {
		t.Fatalf("a mixed request: %v, want the unrestricted file alone", got)
	}
}

// TestNodesCheckRefusesBadIDs: no IDs, more than 100, a duplicate and an ID that is not a node's are each 400.
func TestNodesCheckRefusesBadIDs(t *testing.T) {
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	_, key := newAccount(t, s, admin, "Acme")
	var many []string
	for range tagsBatch + 1 {
		many = append(many, id.New("nod"))
	}
	one := id.New("nod")
	for _, q := range []string{"", strings.Join(many, ","), one + "," + one, "nod_x", "fld_" + strings.TrimPrefix(one, "nod_")} {
		wantError(t, rawCall(t, s, "GET", "/api/v1/nodes/check?ids="+q, key, "", nil), http.StatusBadRequest, apierr.InvalidRequest)
	}
	// One hundred distinct IDs are within the limit.
	wantStatus(t, rawCall(t, s, "GET", checkPath(many[:tagsBatch]...), key, "", nil), http.StatusOK)
}

// TestNodesCheckRequestsAreLimitedPerCaller: the route has its own budget per caller, nodes.check; a caller over it gets
// 429 for the whole request, and another caller is answered as before.
func TestNodesCheckRequestsAreLimitedPerCaller(t *testing.T) {
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	_, key := newAccount(t, s, admin, "Acme")
	_, other := newAccount(t, s, admin, "Other")
	s.limits["nodes.check"] = newLimiter(2)
	path := checkPath(id.New("nod"))
	for range 2 {
		wantStatus(t, rawCall(t, s, "GET", path, key, "", nil), http.StatusOK)
	}
	rec := rawCall(t, s, "GET", path, key, "", nil)
	wantStatus(t, rec, http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("a refused check carries no Retry-After")
	}
	wantStatus(t, rawCall(t, s, "GET", path, other, "", nil), http.StatusOK)
}

// TestNodesCheckIsNotTheStatRoute: GET /api/v1/nodes/check reaches the check route (its 400 for missing IDs, not the
// stat route's not_found for a bad node ID), and the stat of a real node still works beside it.
func TestNodesCheckIsNotTheStatRoute(t *testing.T) {
	fx := newSharingFixture(t)
	wantError(t, call(t, fx.s, "GET", "/api/v1/nodes/check", fx.key, nil), http.StatusBadRequest, apierr.InvalidRequest)
	stat := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+fx.deep.ID, fx.key, nil))
	if stat.ID != fx.deep.ID || stat.Kind != "file" {
		t.Fatalf("the stat beside the check route: %+v", stat)
	}
	// The stat route's own answer for the word, had it been taken as a node ID, is not_found.
	wantError(t, call(t, fx.s, "GET", "/api/v1/nodes/check/ancestors", fx.key, nil), http.StatusNotFound, apierr.NotFound)
}

// TestNodesCheckGivesOutsidersOnlyWhatTheirReachAllows: the route has no link flag, so an anyone link's visitor is refused
// with forbidden before any node is read, as by the tags batch; a token scoped to another folder reaches none of this
// folder's files, so they are left out; an installation admin, who may not read a tenant's files, is refused with
// forbidden.
func TestNodesCheckGivesOutsidersOnlyWhatTheirReachAllows(t *testing.T) {
	fx := newAnyoneFixture(t)
	_, secret := fx.makeAnyone(t, fx.deep.ID, nil)
	vis := fx.visitAnyone(t, secret, "")
	wantError(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), vis, nil), http.StatusForbidden, apierr.Forbidden)

	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	tok := mintToken(t, fx.s, fx.key, fx.acc.ID, other.ID, "")
	if got := checkedItems(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), tok, nil)); len(got) != 0 {
		t.Errorf("a token of another folder: %v", got)
	}
	own := mintToken(t, fx.s, fx.key, fx.acc.ID, fx.fld.ID, "")
	if got := checkedItems(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), own, nil)); len(got) != 1 {
		t.Errorf("a token of the file's folder: %v", got)
	}

	wantError(t, call(t, fx.s, "GET", checkPath(fx.deep.ID), fx.admin, nil), http.StatusForbidden, apierr.Forbidden)
}

// TestInfoListsOfflineWhileOn: /api/v1/info names "offline" and carries offline_max_days only while offline.enabled is
// on, and reads the switch on each request, so a change needs no restart.
func TestInfoListsOfflineWhileOn(t *testing.T) {
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	info := func() map[string]any {
		t.Helper()
		rec := call(t, s, "GET", "/api/v1/info", "", nil)
		wantStatus(t, rec, http.StatusOK)
		return decode[map[string]any](t, rec)
	}
	offline := func(got map[string]any) (listed bool, days any, carried bool) {
		features, _ := got["features"].([]any)
		days, carried = got["offline_max_days"]
		return slices.Contains(features, any(featureOffline)), days, carried
	}

	if listed, days, carried := offline(info()); listed || carried {
		t.Fatalf("by default: listed %v, offline_max_days %v", listed, days)
	}
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"offline.enabled": true, "offline.max_days": 7}), http.StatusOK)
	if listed, days, _ := offline(info()); !listed || days != float64(7) {
		t.Fatalf("turned on with 7 days: listed %v, offline_max_days %v", listed, days)
	}
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"offline.enabled": false}), http.StatusOK)
	if listed, days, carried := offline(info()); listed || carried {
		t.Fatalf("turned off again: listed %v, offline_max_days %v", listed, days)
	}
}
