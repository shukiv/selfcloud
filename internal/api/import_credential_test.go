// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/jobs"
	"github.com/shukiv/selfcloud/internal/store"
)

func TestImportPublishesAfterDelegatedTokenExpiresWhilePaused(t *testing.T) {
	fx := newImportFixture(t)
	tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.user.ID,
		"folders": []string{fx.folder}, "permissions": "write"})
	upl := fx.archive(t, "paused.zip", zipArchive(t, [][2]string{{"published.txt", "secret"}}))
	rec := call(t, fx.s, "POST", "/api/v1/imports", tok, map[string]any{
		"source": "archive", "upload": upl, "folder": fx.folder,
	})
	wantStatus(t, rec, http.StatusAccepted)
	imp := decode[importJSON](t, rec)
	fx.s.importFault = func(stage string) error {
		if stage == "stage" {
			return jobs.ErrYield
		}
		return nil
	}
	if err := fx.runJob(t); !errors.Is(err, jobs.ErrYield) {
		t.Fatalf("first run = %v, want a yield", err)
	}
	fx.s.importFault = nil
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("parked import: %v", err)
	}
	paused, err := fx.s.store.Import(context.Background(), imp.ID)
	if err != nil {
		t.Fatal(err)
	}
	var actor actorPayload
	if err := json.Unmarshal([]byte(paused.Actor), &actor); err != nil {
		t.Fatal(err)
	}
	if actor.Token == nil {
		t.Fatal("delegated token is missing from the import actor")
	}
	actor.Token.ExpiresAt = time.Now().Add(-time.Second)
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE import_jobs SET actor = ? WHERE id = ?`, string(actorJSON), imp.ID); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/resume", nil), http.StatusOK)
	if err := fx.runJob(t); err != nil {
		t.Fatalf("resumed import: %v", err)
	}
	if got := fx.get(t, imp.ID); got.State != store.ImportDone {
		t.Fatalf("import state = %s, want done", got.State)
	}
	if _, ok := fx.children(t)["published.txt"]; !ok {
		t.Fatal("published.txt is missing after the resumed import")
	}
}

func TestImportStopsWhenStartingCredentialIsRevoked(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*importFixture, string)
	}{
		{"delegated token revoked", func(fx *importFixture, _ string) {
			wantStatus(t, call(t, fx.s, "POST", userRevokePath(fx.acc.ID, fx.user.ID), fx.key, nil), http.StatusOK)
		}},
		{"user disabled", func(fx *importFixture, _ string) {
			wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.user.ID, fx.key,
				map[string]any{"status": "disabled"}), http.StatusOK)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newImportFixture(t)
			tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.user.ID,
				"folders": []string{fx.folder}, "permissions": "write"})
			upl := fx.archive(t, "credential.zip", zipArchive(t, [][2]string{{"published.txt", "secret"}}))
			rec := call(t, fx.s, "POST", "/api/v1/imports", tok, map[string]any{
				"source": "archive", "upload": upl, "folder": fx.folder,
			})
			wantStatus(t, rec, http.StatusAccepted)
			imp := decode[importJSON](t, rec)
			before, err := fx.s.store.Import(context.Background(), imp.ID)
			if err != nil {
				t.Fatal(err)
			}
			fx.s.importFault = func(stage string) error {
				if stage == "publish" {
					tc.mutate(fx, tok)
				}
				return nil
			}
			err = fx.runJob(t)
			if err == nil || err.Error() != importCredentialGone {
				t.Fatalf("job error = %v, want %q", err, importCredentialGone)
			}
			after, err := fx.s.store.Import(context.Background(), imp.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.State != store.ImportFailed || after.Failure != importCredentialGone {
				t.Errorf("import state/failure = %s/%q, want failed/%q", after.State, after.Failure, importCredentialGone)
			}
			if _, err := fx.s.store.Folder(context.Background(), fx.acc.ID, before.StagingFolderID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("staging folder lookup = %v, want removed", err)
			}
			published := decode[listResponse[nodeJSON]](t, call(t, fx.s, "GET", "/api/v1/folders/"+fx.folder+"/children", fx.key, nil))
			found := false
			for _, n := range published.Items {
				if n.Name == "published.txt" {
					found = true
				}
			}
			if found {
				t.Error("published.txt is visible after credential loss")
			}
		})
	}
}
