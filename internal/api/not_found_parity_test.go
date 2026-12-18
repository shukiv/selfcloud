// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/id"
)

func sameNotFound(t *testing.T, a, b errorDetail) {
	t.Helper()
	if a.Code != b.Code || a.Message != b.Message {
		t.Errorf("missing answer = (%s, %q), unreachable answer = (%s, %q)", a.Code, a.Message, b.Code, b.Message)
	}
}

func TestImportParentInAnotherFolderAnswersLikeMissing(t *testing.T) {
	t.Parallel()
	fx := newImportFixture(t)
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	otherRoot, err := fx.s.store.RootNode(t.Context(), fx.acc.ID, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	create := func(parent string) *httptest.ResponseRecorder {
		upl := fx.archive(t, "parent.zip", zipArchive(t, [][2]string{{"one.txt", "one"}}))
		body := map[string]any{"source": "archive", "upload": upl, "folder": fx.folder}
		if parent != "" {
			body["parent"] = parent
		}
		return callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", body)
	}
	missing := wantError(t, create(id.New("nod")), http.StatusNotFound, apierr.NotFound)
	elsewhere := wantError(t, create(otherRoot.ID), http.StatusNotFound, apierr.NotFound)
	sameNotFound(t, missing, elsewhere)
}

func TestCommentOnUnreachableNodeAnswersLikeMissingComment(t *testing.T) {
	t.Parallel()
	fx := newCommentFixture(t)
	c := fx.say(t, fx.annSess, fx.file, "before revoke")
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.root+"/permissions/"+fx.ann.ID, fx.key, nil), http.StatusNoContent)
	remove := func(id string) *httptest.ResponseRecorder {
		return callSession(t, fx.s, fx.annSess, "DELETE", "/api/v1/comments/"+id, nil)
	}
	unreachable := wantError(t, remove(c.ID), http.StatusNotFound, apierr.NotFound)
	missing := wantError(t, remove(id.New("cmt")), http.StatusNotFound, apierr.NotFound)
	sameNotFound(t, missing, unreachable)
}

func TestMoveParentInAnotherFolderAnswersLikeMissingParent(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	otherRoot, err := fx.s.store.RootNode(t.Context(), fx.acc.ID, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	move := func(parent string) *httptest.ResponseRecorder {
		return call(t, fx.s, "POST", "/api/v1/nodes/"+fx.deep.ID+"/move", fx.key,
			map[string]any{"folder": fx.fld.ID, "parent": parent})
	}
	missing := wantError(t, move(id.New("nod")), http.StatusNotFound, apierr.NotFound)
	elsewhere := wantError(t, move(otherRoot.ID), http.StatusNotFound, apierr.NotFound)
	sameNotFound(t, missing, elsewhere)
}
