// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

// completedServer is a server whose last PATCH completes the upload but loses its answer, and whose HEAD then
// answers as a server that remembers a finished upload does: 200 completed when asked with the opt-in header, naming
// nodeID (left out when nodeID is ""). It counts the PATCHes and HEADs, and keeps the headers of the HEAD.
type completedServer struct {
	srv         *httptest.Server
	patches     atomic.Int32
	heads       atomic.Int32
	headOptedIn atomic.Bool
}

func newCompletedServer(t *testing.T, upl, nodeID string, data []byte) *completedServer {
	t.Helper()
	cs := &completedServer{}
	fixture := map[string]any{
		"id": nodeID, "folder_id": testFolder, "name": "hello (1).txt", "kind": "file",
		"size": len(data), "sha256": sha(data), "created_at": "2026-11-01T10:00:00Z",
		"modified_at": "2026-11-02T10:00:00Z", "role": "manager",
	}
	cs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, `{"limits":{"max_file_size":1073741824,"max_chunk_size":67108864}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads":
			w.Header().Set("Location", "/api/v1/uploads/"+upl)
			w.Header().Set("Upload-Offset", "0")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch:
			_, _ = io.Copy(io.Discard, r.Body)
			cs.patches.Add(1)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+upl:
			cs.heads.Add(1)
			if r.Header.Get("Selfcloud-Upload-Completed") != "1" {
				http.NotFound(w, r)
				return
			}
			cs.headOptedIn.Store(true)
			h := w.Header()
			h.Set("Upload-Offset", "5")
			h.Set("Upload-Length", "5")
			h.Set("Selfcloud-Upload-State", "completed")
			if nodeID != "" {
				h.Set("Selfcloud-Node-ID", nodeID)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+nodeID:
			_, _ = io.WriteString(w, jsonOf(fixture))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(cs.srv.Close)
	return cs
}

// TestPutRenameLearnsTheCompletedUpload: a rename-mode put whose last piece's answer is lost used to say the upload
// "is no longer on the server", since the server may have picked another name. The server now says the upload
// completed and which file it made, so the put ends with that file and sends no second piece.
func TestPutRenameLearnsTheCompletedUpload(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "completed-rename")
	nodeID := id.Derive("nod", "completed-rename")
	data := []byte("hello")
	cs := newCompletedServer(t, upl, nodeID, data)

	local := writeLocal(t, "hello.txt", data)
	var out, errOut strings.Builder
	if code := Put([]string{local, "--folder", testFolder, "--rename", "--url", cs.srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "is no longer on the server") {
		t.Errorf("stderr %q still says the upload is lost", errOut.String())
	}
	if !strings.Contains(out.String(), nodeID) {
		t.Errorf("output %q does not name the made file %s", out.String(), nodeID)
	}
	if n := cs.patches.Load(); n != 1 {
		t.Errorf("%d pieces were sent, want 1: nothing is sent after a completed answer", n)
	}
	if !cs.headOptedIn.Load() {
		t.Error("the HEAD did not carry Selfcloud-Upload-Completed: 1")
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left after the put: %v", r)
	}
}

// TestPutCompletedWithoutANodeEndsDone: a completed answer that names no file (the person may not read it) still ends
// the put as done, with no file named, and says so.
func TestPutCompletedWithoutANodeEndsDone(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "completed-nonode")
	data := []byte("hello")
	cs := newCompletedServer(t, upl, "", data)

	local := writeLocal(t, "hello.txt", data)
	var out, errOut strings.Builder
	if code := Put([]string{local, "--folder", testFolder, "--rename", "--url", cs.srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "the file was made, but it could not be read back") {
		t.Errorf("stderr %q does not say the file was made", errOut.String())
	}
	if n := cs.patches.Load(); n != 1 {
		t.Errorf("%d pieces were sent, want 1", n)
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left after the put: %v", r)
	}
}

// TestPutResumeLearnsTheCompletedUpload: a resume whose HEAD says the upload completed ends with the file and sends
// nothing, for a rename upload too.
func TestPutResumeLearnsTheCompletedUpload(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "completed-resume")
	nodeID := id.Derive("nod", "completed-resume")
	data := []byte("hello")
	cs := newCompletedServer(t, upl, nodeID, data)
	local := writeLocal(t, "hello.txt", data)
	resumeMadeRecord(t, upl, cs.srv.URL, local, "hello.txt", "rename")

	var out, errOut strings.Builder
	if code := Put([]string{"--resume", upl, "--url", cs.srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), nodeID) {
		t.Errorf("output %q does not name the made file %s", out.String(), nodeID)
	}
	if n := cs.patches.Load(); n != 0 {
		t.Errorf("%d pieces were sent after a completed answer", n)
	}
}
