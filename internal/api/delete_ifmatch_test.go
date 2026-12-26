// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// dlmReplace writes new contents over a file with If-Match and returns the node, now at a new ETag.
func dlmReplace(t *testing.T, fx *sharingFixture, n nodeJSON, body string) nodeJSON {
	t.Helper()
	rec := rawCall(t, fx.s, "PUT", "/api/v1/nodes/"+n.ID+"/content", fx.key, body, map[string]string{"If-Match": n.ETag})
	wantStatus(t, rec, 200)
	out := decode[nodeJSON](t, rec)
	if out.ETag == n.ETag {
		t.Fatalf("a content write kept the ETag %s", n.ETag)
	}
	return out
}

// deleteWith sends DELETE on a node with the given If-Match (none when empty) and optional query.
func deleteWith(t *testing.T, fx *sharingFixture, nodeID, query, ifMatch string) *httptest.ResponseRecorder {
	t.Helper()
	hdr := map[string]string{}
	if ifMatch != "" {
		hdr["If-Match"] = ifMatch
	}
	return rawCall(t, fx.s, "DELETE", "/api/v1/nodes/"+nodeID+query, fx.key, "", hdr)
}

// wantLive checks that a node still answers a stat and is not in the trash.
func wantLive(t *testing.T, fx *sharingFixture, nodeID string) nodeJSON {
	t.Helper()
	got := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+nodeID, fx.key, nil))
	if hasID(trashItems(t, fx, fx.key), nodeID) {
		t.Errorf("node %s is in the trash", nodeID)
	}
	return got
}

// TestDeleteStaleIfMatchLeavesNewerSave: a delete that names the ETag of a version already replaced is
// refused, so a mount that has not yet seen another user's save cannot trash it.
func TestDeleteStaleIfMatchLeavesNewerSave(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	f := putNode(t, fx.s, fx.key, fx.fld.ID, "/stale.txt", "one")
	newer := dlmReplace(t, fx, f, "two")

	wantError(t, deleteWith(t, fx, f.ID, "", f.ETag), 412, apierr.PreconditionFailed)
	got := wantLive(t, fx, f.ID)
	if got.ETag != newer.ETag {
		t.Errorf("etag after a refused delete = %s, want %s", got.ETag, newer.ETag)
	}
	if body := call(t, fx.s, "GET", "/api/v1/nodes/"+f.ID+"/content", fx.key, nil).Body.String(); body != "two" {
		t.Errorf("content after a refused delete = %q, want the newer save", body)
	}
}

func TestDeleteCurrentIfMatchTrashes(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	f := putNode(t, fx.s, fx.key, fx.fld.ID, "/cur.txt", "one")
	wantStatus(t, deleteWith(t, fx, f.ID, "", f.ETag), 204)
	if !hasID(trashItems(t, fx, fx.key), f.ID) {
		t.Error("the file is not in the trash")
	}
}

func TestDeleteWithoutIfMatchTrashes(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	f := putNode(t, fx.s, fx.key, fx.fld.ID, "/none.txt", "one")
	dlmReplace(t, fx, f, "two")
	wantStatus(t, deleteWith(t, fx, f.ID, "", ""), 204)
	if !hasID(trashItems(t, fx, fx.key), f.ID) {
		t.Error("the file is not in the trash")
	}
}

// TestDeleteFolderIfMatch: a folder's ETag moves with its own record, so a stale one is refused and the
// current one deletes.
func TestDeleteFolderIfMatch(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	d := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/olddir")
	// A folder's token comes from its modified time in milliseconds: wait so the rename is a new version.
	time.Sleep(2 * time.Millisecond)
	renamed := decode[nodeJSON](t, rawCall(t, fx.s, "PATCH", "/api/v1/nodes/"+d.ID, fx.key, `{"name":"newdir"}`,
		map[string]string{"Content-Type": "application/json"}))
	if renamed.ETag == d.ETag {
		t.Fatal("a rename did not move the folder's ETag")
	}

	wantError(t, deleteWith(t, fx, d.ID, "", d.ETag), 412, apierr.PreconditionFailed)
	wantLive(t, fx, d.ID)

	wantStatus(t, deleteWith(t, fx, d.ID, "", renamed.ETag), 204)
	if !hasID(trashItems(t, fx, fx.key), d.ID) {
		t.Error("the folder is not in the trash")
	}
}

// TestDeletePermanentStaleIfMatch: a permanent delete by a manager is refused on a stale ETag, and the
// node is neither purged nor trashed.
func TestDeletePermanentStaleIfMatch(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	f := putNode(t, fx.s, fx.key, fx.fld.ID, "/perm.txt", "one")
	dlmReplace(t, fx, f, "two")

	wantError(t, deleteWith(t, fx, f.ID, "?permanent=true", f.ETag), 412, apierr.PreconditionFailed)
	wantLive(t, fx, f.ID)
}

// TestDeleteIfMatchHeaderForms: delete reads If-Match exactly as rename does, so each form gets the same
// answer from both.
func TestDeleteIfMatchHeaderForms(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	jsonHdr := func(im string) map[string]string {
		return map[string]string{"If-Match": im, "Content-Type": "application/json"}
	}
	for _, c := range []struct {
		name string
		form func(etag string) string
	}{
		{"quoted", func(e string) string { return e }},
		{"bare", func(e string) string { return strings.Trim(e, `"`) }},
		{"star", func(string) string { return "*" }},
		{"list", func(e string) string { return e + ", " + e }},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Two files in the same state: one to rename, one to delete.
			ren := putNode(t, fx.s, fx.key, fx.fld.ID, "/form-"+c.name+"-r.txt", "x")
			del := putNode(t, fx.s, fx.key, fx.fld.ID, "/form-"+c.name+"-d.txt", "x")
			renRec := rawCall(t, fx.s, "PATCH", "/api/v1/nodes/"+ren.ID, fx.key, `{"description":"d"}`, jsonHdr(c.form(ren.ETag)))
			delRec := deleteWith(t, fx, del.ID, "", c.form(del.ETag))
			wantRename := renRec.Code == 200
			if wantRename != (delRec.Code == 204) {
				t.Fatalf("rename answered %d, delete answered %d", renRec.Code, delRec.Code)
			}
			if !wantRename {
				wantError(t, delRec, 412, apierr.PreconditionFailed)
				wantLive(t, fx, del.ID)
			}
		})
	}
}

// TestDeleteBelowEditorIgnoresIfMatch: a viewer gets the same refusal whatever If-Match it sends, and
// nothing changes.
func TestDeleteBelowEditorIgnoresIfMatch(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.deep.ID, fx.ann.ID, store.RoleViewer)
	cur := fx.deep.ETag
	var status int
	var code string
	for i, im := range []string{"", cur, `"stale"`} {
		hdr := map[string]string{}
		if im != "" {
			hdr["If-Match"] = im
		}
		rec := rawSession(t, fx.s, fx.annSess, "DELETE", "/api/v1/nodes/"+fx.deep.ID, "", hdr)
		d := decodeError(t, rec)
		if i == 0 {
			status, code = rec.Code, string(d.Code)
			if status < 400 {
				t.Fatalf("a viewer's delete answered %d", status)
			}
			continue
		}
		if rec.Code != status || string(d.Code) != code {
			t.Errorf("If-Match %q: %d %s, want %d %s", im, rec.Code, d.Code, status, code)
		}
	}
	wantLive(t, fx, fx.deep.ID)
}
