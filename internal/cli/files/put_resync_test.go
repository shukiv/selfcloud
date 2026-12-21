// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/id"
)

// TestPutSendsAgainAPieceTheServerSawTheClientLeave: a piece the server answered 499 for is read
// again with HEAD and sent again from the server's offset, not given up.
func TestPutSendsAgainAPieceTheServerSawTheClientLeave(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resync-499")
	nodeID := id.Derive("nod", "resync-499")
	data := []byte("hello")
	var mu sync.Mutex
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, `{"limits":{"max_file_size":1073741824,"max_chunk_size":67108864}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads":
			w.Header().Set("Location", "/api/v1/uploads/"+upl)
			w.Header().Set("Upload-Offset", "0")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+upl:
			w.Header().Set("Upload-Offset", "0")
			w.Header().Set("Upload-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPatch:
			mu.Lock()
			offsets = append(offsets, r.Header.Get("Upload-Offset"))
			first := len(offsets) == 1
			mu.Unlock()
			if first {
				w.WriteHeader(499)
				return
			}
			w.Header().Set("Upload-Offset", strconv.Itoa(len(data)))
			w.Header().Set("Selfcloud-Node-ID", nodeID)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+nodeID:
			_, _ = io.WriteString(w, jsonOf(node(nodeID, "hello.txt", "file")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	local := writeLocal(t, "hello.txt", data)
	var out, errOut strings.Builder
	if code := Put([]string{local, "--folder", testFolder, "--url", srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(offsets, ",") != "0,0" {
		t.Errorf("pieces went at offsets %v, want 0,0: the first was refused and sent again", offsets)
	}
}

// TestPutCommitsAwaitingWithTheChoiceTheUploadBeganWith: a resync during a send that finds the
// upload waiting for a name commits it with the name and on_conflict its record began with, not with
// the defaults of this run.
func TestPutCommitsAwaitingWithTheChoiceTheUploadBeganWith(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resync-await")
	nodeID := id.Derive("nod", "resync-await")
	data := []byte("hello")
	local := writeLocal(t, "began.bin", data)
	fi, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	heads := 0
	var commitBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, `{"limits":{"max_file_size":1073741824,"max_chunk_size":67108864}}`)
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+upl:
			mu.Lock()
			heads++
			n := heads
			mu.Unlock()
			w.Header().Set("Upload-Length", strconv.Itoa(len(data)))
			if n == 1 {
				w.Header().Set("Upload-Offset", "0")
			} else {
				w.Header().Set("Upload-Offset", strconv.Itoa(len(data)))
				w.Header().Set("Selfcloud-Upload-State", awaitingCommit)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPatch:
			// A passing server error, so the send reads the offset again and finds the upload waiting.
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads/"+upl+"/commit":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			commitBody = string(b)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, jsonOf(node(nodeID, "began.bin", "file")))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+nodeID:
			_, _ = io.WriteString(w, jsonOf(node(nodeID, "began.bin", "file")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if err := saveUploadRecord(uploadRecord{ID: upl, Server: srv.URL, Local: local, Folder: testFolder,
		Name: "began.bin", OnConflict: "replace", Size: int64(len(data)), LocalModified: fi.ModTime()}); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	if code := Put([]string{"--resume", upl, "--url", srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	mu.Lock()
	body := commitBody
	mu.Unlock()
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("commit body %q is not JSON: %v", body, err)
	}
	if got["name"] != "began.bin" || got["on_conflict"] != "replace" {
		t.Errorf("commit body %v, want the record's name and replace, not this run's defaults", got)
	}
}

// TestPatchReturnsTheCancelledContextNotA499Answer: a piece whose call was cancelled returns the
// context's cancel, not the 499 the server answered as the client went away.
func TestPatchReturnsTheCancelledContextNotA499Answer(t *testing.T) {
	isolate(t, testAccountKey)
	data := []byte("hello")
	local := writeLocal(t, "cancel.bin", data)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			close(reached)
			cancel()
			w.WriteHeader(499)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c, err := Dial(conn.Global{URL: srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(local)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	u := &uploader{cl: c.Client, rec: uploadRecord{ID: id.Derive("upl", "resync-cancel"), Local: local,
		Size: int64(len(data)), Name: "cancel.bin", OnConflict: "fail"}, file: f, piece: int64(len(data)),
		stall: time.Minute, sink: progress.Off}
	if _, _, err := u.patch(ctx, 0, int64(len(data))); !errors.Is(err, context.Canceled) {
		t.Fatalf("patch returned %v, want the context's cancel", err)
	}
	<-reached
}

// TestPutFindsTheFileWhenTheLastPiecesAnswerIsLost: the server completes the upload and drops its
// row, but the client never gets the answer to the last piece, so its resync HEAD finds no upload.
// The file is found by its name and checked against the local size and SHA-256, so the upload is not
// reported as lost.
func TestPutFindsTheFileWhenTheLastPiecesAnswerIsLost(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resync-lost")
	nodeID := id.Derive("nod", "resync-lost")
	data := []byte("hello")
	var patched atomic.Bool
	fixture := map[string]any{
		"id": nodeID, "folder_id": testFolder, "name": "hello.txt", "kind": "file",
		"size": len(data), "sha256": sha(data), "created_at": "2026-11-01T10:00:00Z",
		"modified_at": "2026-11-02T10:00:00Z", "role": "manager",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, `{"limits":{"max_file_size":1073741824,"max_chunk_size":67108864}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads":
			w.Header().Set("Location", "/api/v1/uploads/"+upl)
			w.Header().Set("Upload-Offset", "0")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch:
			// The server takes the whole file and makes it, then the answer is lost: the connection is
			// closed without one.
			_, _ = io.Copy(io.Discard, r.Body)
			patched.Store(true)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+upl:
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/folders/"+testFolder+"/children":
			_, _ = io.WriteString(w, jsonOf(map[string]any{"items": []any{fixture}, "next_cursor": ""}))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+nodeID:
			_, _ = io.WriteString(w, jsonOf(fixture))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	local := writeLocal(t, "hello.txt", data)
	var out, errOut strings.Builder
	if code := Put([]string{local, "--folder", testFolder, "--url", srv.URL}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !patched.Load() {
		t.Fatal("no piece was sent")
	}
	if !strings.Contains(out.String(), nodeID) {
		t.Errorf("output %q does not name the made file %s", out.String(), nodeID)
	}
	if !strings.Contains(errOut.String(), "its answer to the last piece was lost") {
		t.Errorf("stderr %q does not note the lost answer", errOut.String())
	}
}
