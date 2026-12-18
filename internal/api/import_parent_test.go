// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

func TestImportParentFileRefusalKeepsFolderParity(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	_ = importInto(t, fx, "", zipArchive(t, [][2]string{{"inside.txt", "one"}}))
	inside := fx.children(t)["inside.txt"]
	if inside.ID == "" {
		t.Fatal("the fixture import did not create inside.txt")
	}

	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team")
	root, err := fx.s.store.RootNode(context.Background(), fx.acc.ID, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+root.ID+"/permissions/"+fx.user.ID, fx.key,
		map[string]any{"role": store.RoleEditor}), http.StatusOK)
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", map[string]any{"source": "archive", "folder": team.ID,
		"upload": fx.archive(t, "team.zip", zipArchive(t, [][2]string{{"outside.txt", "two"}}))})
	wantStatus(t, rec, http.StatusAccepted)
	decode[importJSON](t, rec)
	if err := fx.runJob(t); err != nil {
		t.Fatal(err)
	}
	teamChildren, _, err := fx.s.store.Children(context.Background(), fx.acc.ID, root.ID, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(teamChildren) == 0 {
		t.Fatal("the fixture import did not create a file in the other folder")
	}
	outside := teamChildren[0]
	archive := fx.archive(t, "target.zip", zipArchive(t, [][2]string{{"target.txt", "three"}}))
	create := func(parent string) *httptest.ResponseRecorder {
		return callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", map[string]any{
			"source": "archive", "folder": fx.folder, "parent": parent, "upload": archive,
		})
	}
	wantError(t, create(inside.ID), http.StatusBadRequest, apierr.InvalidRequest)
	wantError(t, create(outside.ID), http.StatusNotFound, apierr.NotFound)
}
