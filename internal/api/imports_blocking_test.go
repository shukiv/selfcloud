// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/shukiv/selfcloud/internal/store"
)

// blockingDetails reads the details of an error body, where the refusal names the import that holds the source's slot (decision 92).
func blockingDetails(t *testing.T, body string) map[string]any {
	t.Helper()
	var out struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("body %s is not JSON: %v", body, err)
	}
	return out.Error.Details
}

// A second import from the same source is refused, and the refusal names the queued import that holds the slot, with its state.
func TestTooManyImportsNamesTheBlockingImport(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	first := fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"one.txt", "1"}})), "")
	rec := fx.start(t, fx.archive(t, "two.zip", zipArchive(t, [][2]string{{"two.txt", "1"}})), "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("second import from the same source = %d %s, want 409", rec.Code, rec.Body.String())
	}
	d := blockingDetails(t, rec.Body.String())
	if d["reason"] != "too_many_imports" {
		t.Fatalf("reason = %v, want too_many_imports (body %s)", d["reason"], rec.Body.String())
	}
	if d["import"] != first.ID {
		t.Fatalf("import = %v, want the blocking import %s (body %s)", d["import"], first.ID, rec.Body.String())
	}
	if d["state"] != store.ImportQueued {
		t.Fatalf("state = %v, want %s", d["state"], store.ImportQueued)
	}
}

// Resuming a paused import is refused while another import of the source is queued, and that refusal names the blocking import too.
func TestTooManyImportsOnResumeNamesTheBlockingImport(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	paused := fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"one.txt", "1"}})), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+paused.ID+"/pause", nil), http.StatusOK)
	blocking := fx.startOK(t, fx.archive(t, "two.zip", zipArchive(t, [][2]string{{"two.txt", "1"}})), "")
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+paused.ID+"/resume", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("resume while another import is queued = %d %s, want 409", rec.Code, rec.Body.String())
	}
	d := blockingDetails(t, rec.Body.String())
	if d["reason"] != "too_many_imports" || d["import"] != blocking.ID {
		t.Fatalf("details = %v, want too_many_imports naming %s (body %s)", d, blocking.ID, rec.Body.String())
	}
	if d["state"] != store.ImportQueued {
		t.Fatalf("state = %v, want %s", d["state"], store.ImportQueued)
	}
}
