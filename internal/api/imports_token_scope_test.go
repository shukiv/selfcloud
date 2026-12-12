// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"testing"

	"github.com/shukiv/selfcloud/internal/store"
)

func startImportInFolder(t *testing.T, fx *importFixture, folderID, name string) importJSON {
	t.Helper()
	upload := fx.archive(t, name, zipArchive(t, [][2]string{{"file.txt", name}}))
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", map[string]any{
		"source": "archive", "upload": upload, "folder": folderID,
	})
	wantStatus(t, rec, http.StatusAccepted)
	return decode[importJSON](t, rec)
}

func TestDelegatedTokenImportRoutesStayWithinScope(t *testing.T) {
	t.Parallel()
	fx := newImportFixture(t)
	f2 := newFolder(t, fx.s, fx.key, fx.acc.ID, "Second")
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+f2.ID+"/grants/"+fx.user.ID,
		fx.key, map[string]any{"level": "write"}), 200)
	outside := startImportInFolder(t, fx, f2.ID, "f2.zip")
	readToken := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{
		"user": fx.user.ID, "folders": []string{fx.folder},
	})
	for _, action := range []string{"pause", "cancel"} {
		wantStatus(t, call(t, fx.s, "POST", "/api/v1/imports/"+outside.ID+"/"+action, readToken, nil), 404)
		got := fx.get(t, outside.ID)
		if got.State != store.ImportQueued {
			t.Fatalf("out-of-scope %s changed state to %s", action, got.State)
		}
	}
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+outside.ID+"/pause", nil), 200)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("paused import job: %v", err)
	}
	inScope := startImportInFolder(t, fx, fx.folder, "f1.zip")

	list := decode[importList](t, call(t, fx.s, "GET", "/api/v1/imports", readToken, nil))
	if len(list.Imports) != 1 || list.Imports[0].ID != inScope.ID {
		t.Fatalf("read token imports = %+v, want only %s", list.Imports, inScope.ID)
	}
	for _, path := range []string{
		"/api/v1/imports/" + outside.ID,
		"/api/v1/imports/" + outside.ID + "/items",
	} {
		wantStatus(t, call(t, fx.s, "GET", path, readToken, nil), 404)
	}
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/imports/"+outside.ID+"/resume", readToken, nil), 404)
	if got := fx.get(t, outside.ID); got.State != store.ImportPaused {
		t.Fatalf("out-of-scope resume changed state to %s, want paused", got.State)
	}
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/imports/"+inScope.ID+"/pause", readToken, nil), 404)
	if got := fx.get(t, inScope.ID); got.State != store.ImportQueued {
		t.Fatalf("read-only pause changed state to %s", got.State)
	}

	writeToken := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{
		"user": fx.user.ID, "folders": []string{fx.folder}, "permissions": "write",
	})
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/imports/"+inScope.ID+"/pause", writeToken, nil), 200)
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/imports/"+inScope.ID+"/resume", writeToken, nil), 200)

	for _, imp := range []importJSON{inScope, outside} {
		wantStatus(t, callSession(t, fx.s, fx.sess, "GET", "/api/v1/imports/"+imp.ID, nil), 200)
	}
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+outside.ID+"/cancel", nil), 200)
}
