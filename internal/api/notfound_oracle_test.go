// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/id"
)

// A folder the caller reaches nothing in answers the same as a folder that does not exist: the same
// status, code and message. The write-anchor routes say "no such folder", and the move and copy
// destination says "no such parent" when the request names a parent or a path.

// sameOracleAnswer fails unless both recorders hold the same HTTP status, error code and message.
func sameOracleAnswer(t *testing.T, what string, existing, missing *httptest.ResponseRecorder) {
	t.Helper()
	if existing.Code != missing.Code {
		t.Errorf("%s: status %d for an existing folder, %d for a missing one", what, existing.Code, missing.Code)
		return
	}
	a, b := decodeError(t, existing), decodeError(t, missing)
	if a.Code != b.Code || a.Message != b.Message {
		t.Errorf("%s: existing folder answers %s %q, missing folder answers %s %q", what, a.Code, a.Message, b.Code, b.Message)
	}
}

func TestNotFoundOracleWriteAnchor(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	ghost := id.New("fld")
	for name, do := range map[string]func(fld string) *httptest.ResponseRecorder{
		"mkdir by path": func(fld string) *httptest.ResponseRecorder {
			return callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/folders/"+fld+"/directories", map[string]any{"path": "/x"})
		},
		"mkdir by path below a directory": func(fld string) *httptest.ResponseRecorder {
			return callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/folders/"+fld+"/directories", map[string]any{"path": "/a/x"})
		},
		"create file by path": func(fld string) *httptest.ResponseRecorder {
			return rawSession(t, fx.s, fx.bobSess, "POST", "/api/v1/folders/"+fld+"/files?path=/f.txt", "data", nil)
		},
		"create file below a file": func(fld string) *httptest.ResponseRecorder {
			return rawSession(t, fx.s, fx.bobSess, "POST", "/api/v1/folders/"+fld+"/files?path=/a/b/file.txt/f.txt", "data", nil)
		},
		"create upload": func(fld string) *httptest.ResponseRecorder {
			return upSession(t, fx.s, fx.bobSess, "POST", "/api/v1/uploads", map[string]string{
				"Upload-Length": "4", "Upload-Metadata": md("folder", fld, "name", "u.txt")}, nil, 0)
		},
		"create upload by path": func(fld string) *httptest.ResponseRecorder {
			return upSession(t, fx.s, fx.bobSess, "POST", "/api/v1/uploads", map[string]string{
				"Upload-Length": "4", "Upload-Metadata": md("folder", fld, "path", "/a", "name", "u.txt")}, nil, 0)
		},
	} {
		sameOracleAnswer(t, name, do(fx.fld.ID), do(ghost))
		if e := decodeError(t, do(fx.fld.ID)); e.Message != "no such folder" {
			t.Errorf("%s: message %q, want %q", name, e.Message, "no such folder")
		}
	}
}

func TestNotFoundOracleTransferDestination(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	own := fx.personalFolder(t, fx.bobSess)
	src := fx.sessionFile(t, fx.bobSess, own, "/mine.txt", "mine")
	ghost := id.New("fld")
	ghostNode := id.New("nod")
	for _, verb := range []string{"move", "copy"} {
		for name, body := range map[string]func(fld string) map[string]any{
			"parent": func(fld string) map[string]any { return map[string]any{"folder": fld, "parent": ghostNode} },
			"path":   func(fld string) map[string]any { return map[string]any{"folder": fld, "path": "/a"} },
		} {
			do := func(fld string) *httptest.ResponseRecorder {
				return callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/nodes/"+src.ID+"/"+verb, body(fld))
			}
			sameOracleAnswer(t, verb+" with "+name, do(fx.fld.ID), do(ghost))
			if e := decodeError(t, do(ghost)); e.Message != "no such parent" {
				t.Errorf("%s with %s: message %q, want %q", verb, name, e.Message, "no such parent")
			}
		}
		// With neither, the label stays "folder".
		do := func(fld string) *httptest.ResponseRecorder {
			return callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/nodes/"+src.ID+"/"+verb, map[string]any{"folder": fld})
		}
		sameOracleAnswer(t, verb+" with a folder only", do(fx.fld.ID), do(ghost))
		if e := decodeError(t, do(ghost)); e.Message != "no such folder" {
			t.Errorf("%s with a folder only: message %q, want %q", verb, e.Message, "no such folder")
		}
	}
}

// A grant on /a reaches the anchor /a, so a write there goes through; a write beside it stops at the
// folder's root, which the caller does not reach.
func TestNotFoundOracleReachedAnchor(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	dirs := "/api/v1/folders/" + fx.fld.ID + "/directories"
	ghostDirs := "/api/v1/folders/" + id.New("fld") + "/directories"

	fx.setPerm(t, fx.a.ID, fx.ann.ID, "contributor")
	sameOracleAnswer(t, "mkdir beside a granted directory",
		callSession(t, fx.s, fx.annSess, "POST", dirs, map[string]any{"path": "/b"}),
		callSession(t, fx.s, fx.annSess, "POST", ghostDirs, map[string]any{"path": "/b"}))
	e := wantError(t, callSession(t, fx.s, fx.annSess, "POST", dirs, map[string]any{"path": "/b"}), http.StatusNotFound, apierr.NotFound)
	if e.Message != "no such folder" {
		t.Errorf("message %q, want %q", e.Message, "no such folder")
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", dirs, map[string]any{"path": "/a/new"}), http.StatusCreated)

	// A viewer reaches the node, so the refusal is the role one.
	fx.setPerm(t, fx.a.ID, fx.bob.ID, "viewer")
	e = wantError(t, callSession(t, fx.s, fx.bobSess, "POST", dirs, map[string]any{"path": "/a/new"}), http.StatusForbidden, "forbidden")
	if strings.Contains(e.Message, "no such") {
		t.Errorf("a viewer's refusal says %q", e.Message)
	}
}
