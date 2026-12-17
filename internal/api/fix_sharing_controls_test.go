// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

func TestImpersonatedSharingFlagsRefused(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, true)
	me := decode[meResponse](t, callSession(t, fx.s, fx.memSess, "GET", "/api/v1/me", nil))
	rec := callSession(t, fx.s, fx.memSess, "POST", "/api/v1/folders/"+*me.PersonalFolderID+"/directories", map[string]any{"path": "/Docs", "parents": true})
	wantStatus(t, rec, 201)
	dir := decode[nodeJSON](t, rec)
	imp, _ := fx.signedInAsMember(t)

	before, err := fx.s.store.Node(context.Background(), fx.acc.ID, dir.ID)
	if err != nil {
		t.Fatal(err)
	}
	refused := wantError(t, callSession(t, fx.s, imp, "PATCH", "/api/v1/nodes/"+dir.ID, map[string]any{"no_download": true}), 403, apierr.Forbidden)
	if refused.Details["reason"] != reasonImpersonation {
		t.Errorf("reason = %v, want %s", refused.Details["reason"], reasonImpersonation)
	}
	after, err := fx.s.store.Node(context.Background(), fx.acc.ID, dir.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != before.Name || after.NoDownload != before.NoDownload || after.EditorsCanShare != before.EditorsCanShare ||
		after.ModifiedAt != before.ModifiedAt || after.ModifiedBy != before.ModifiedBy || after.ETag != before.ETag {
		t.Errorf("refused request changed node: before=%+v after=%+v", before, after)
	}

	wantStatus(t, callSession(t, fx.s, imp, "PATCH", "/api/v1/nodes/"+dir.ID, map[string]any{"name": "Documents"}), 200)
	after, err = fx.s.store.Node(context.Background(), fx.acc.ID, dir.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != "Documents" {
		t.Errorf("name = %q, want Documents", after.Name)
	}
}

func TestReadOnlyTokenCannotHideTeamSpace(t *testing.T) {
	t.Parallel()
	fx := newAllReachable(t)
	read := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"all": true, "user": fx.ann.ID})
	path := "/api/v1/folders/" + fx.f.ID + "/hidden"
	for _, method := range []string{"PUT", "DELETE"} {
		wantError(t, call(t, fx.s, method, path, read, nil), 403, apierr.Forbidden)
	}
	listed := decode[listResponse[folderAccessJSON]](t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/folders", nil)).Items
	found := false
	for _, folder := range listed {
		if folder.ID == fx.f.ID {
			found = true
			if folder.Hidden {
				t.Error("read-only token hid the team space")
			}
		}
	}
	if !found {
		t.Fatal("the team space is not listed after read-only requests")
	}

	write := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"all": true, "user": fx.ann.ID, "permissions": "write"})
	wantStatus(t, call(t, fx.s, "PUT", path, write, nil), 204)
	wantStatus(t, call(t, fx.s, "DELETE", path, write, nil), 204)
	wantStatus(t, callSession(t, fx.s, fx.sess, "PUT", path, nil), 204)
	wantStatus(t, callSession(t, fx.s, fx.sess, "DELETE", path, nil), 204)
}
