// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// TestVersionLabelIsClearedByAnEmptyStringNotByNull documents what the server does with a label: JSON null is
// "not given" (400, the label is kept), and "" clears it. A client that wants to remove a label sends "".
func TestVersionLabelIsClearedByAnEmptyStringNotByNull(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	f := putNode(t, fx.s, fx.key, fx.fld.ID, "/one.txt", "one")
	replaceContent(t, fx, f.ID, f.ETag, "two")
	ver := versionsOf(t, fx, f.ID)[1].ID
	path := "/api/v1/nodes/" + f.ID + "/versions/" + ver
	wantStatus(t, call(t, fx.s, "PATCH", path, fx.key, map[string]any{"label": "keep me"}), 200)

	wantError(t, call(t, fx.s, "PATCH", path, fx.key, map[string]any{"label": nil}), 400, apierr.InvalidRequest)
	if got := versionsOf(t, fx, f.ID)[1].Label; got == nil || *got != "keep me" {
		t.Fatalf("label after null = %v, want it kept", got)
	}

	rec := call(t, fx.s, "PATCH", path, fx.key, map[string]any{"label": ""})
	wantStatus(t, rec, 200)
	if got := decode[versionJSON](t, rec).Label; got != nil {
		t.Errorf("label in the reply = %q, want none", *got)
	}
	if got := versionsOf(t, fx, f.ID)[1].Label; got != nil {
		t.Errorf("label after \"\" = %q, want it cleared", *got)
	}
}
