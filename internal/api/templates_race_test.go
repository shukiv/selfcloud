// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"testing"
)

// raceTemplateFixture makes an account template file and a work folder.
func raceTemplateFixture(t *testing.T) (fx *officeFixture, tmpl nodeJSON, work nodeJSON) {
	t.Helper()
	fx = newOfficeFixture(t)
	dir := newDirectoryAt(t, fx, "/Templates")
	work = newDirectoryAt(t, fx, "/Work")
	tmpl = nodeOf(t, newDocumentCall(t, fx.s, fx.key, dir.ID, map[string]any{"type": "docx", "name": "Proposal"}))
	return fx, tmpl, work
}

// A template replaced between the handler's first read and the write transaction: the new file takes the template's
// content as the transaction sees it, with that content's size, etag and quota charge.
func TestCreateFromTemplateReplacedMidRequestUsesTheNewContent(t *testing.T) {
	t.Parallel()
	fx, tmpl, work := raceTemplateFixture(t)
	const fresh = "replacement bytes, longer than the blank document's header only by a little"
	var mid int64 // used bytes once the template is replaced, before the copy is charged
	fx.s.beforeWrite = func() {
		fx.s.beforeWrite = nil
		wantStatus(t, rawCall(t, fx.s, "PUT", "/api/v1/nodes/"+tmpl.ID+"/content", fx.key, fresh,
			map[string]string{"If-Match": tmpl.ETag}), 200)
		mid = usageOf(t, fx.s, fx.key, fx.acc.ID).UsedBytes
	}
	t.Cleanup(func() { fx.s.beforeWrite = nil })
	n := nodeOf(t, newDocumentCall(t, fx.s, fx.key, work.ID, map[string]any{"template": tmpl.ID}))
	// Usage as the replacement left it, before the copy's own charge is counted.
	replaced := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+tmpl.ID, fx.key, nil))
	if got := call(t, fx.s, "GET", "/api/v1/nodes/"+n.ID+"/content", fx.key, nil).Body.String(); got != fresh {
		t.Errorf("the copy's content = %q, want the replacement %q", got, fresh)
	}
	got := decode[nodeJSON](t, call(t, fx.s, "GET", "/api/v1/nodes/"+n.ID, fx.key, nil))
	if got.Size != int64(len(fresh)) || got.Size != replaced.Size {
		t.Errorf("the copy's size = %d, want %d", got.Size, len(fresh))
	}
	if got.SHA256 != replaced.SHA256 {
		t.Errorf("the copy's sha256 = %s, want the replacement's %s", got.SHA256, replaced.SHA256)
	}
	after := usageOf(t, fx.s, fx.key, fx.acc.ID).UsedBytes
	if want := mid + int64(len(fresh)); after != want {
		t.Errorf("used bytes = %d, want %d (the copy is charged the new size %d)", after, want, len(fresh))
	}
}

// A template trashed in that window is refused as a trashed template always is, and nothing is made or charged.
func TestCreateFromTemplateTrashedMidRequestMakesNothing(t *testing.T) {
	t.Parallel()
	fx, tmpl, work := raceTemplateFixture(t)
	fx.s.beforeWrite = func() {
		fx.s.beforeWrite = nil
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+tmpl.ID, fx.key, nil), http.StatusNoContent)
	}
	t.Cleanup(func() { fx.s.beforeWrite = nil })
	before := usageOf(t, fx.s, fx.key, fx.acc.ID).UsedBytes
	wantStatus(t, newDocumentCall(t, fx.s, fx.key, work.ID, map[string]any{"template": tmpl.ID}), http.StatusNotFound)
	items := decode[listResponse[nodeJSON]](t, call(t, fx.s, "GET", "/api/v1/nodes/"+work.ID+"/children", fx.key, nil)).Items
	if len(items) != 0 {
		t.Errorf("the work folder lists %d items after a refused copy, want none", len(items))
	}
	if after := usageOf(t, fx.s, fx.key, fx.acc.ID).UsedBytes; after > before {
		t.Errorf("used bytes = %d, want no charge for the refused copy (before %d)", after, before)
	}
}
