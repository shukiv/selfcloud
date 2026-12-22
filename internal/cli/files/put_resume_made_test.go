// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// resumeMadeFixture is a file document of the bytes data, as the API answers it.
func resumeMadeFixture(nodeID, name string, data []byte) map[string]any {
	return map[string]any{
		"id": nodeID, "folder_id": testFolder, "name": name, "kind": "file", "size": len(data),
		"sha256": sha(data), "role": "manager",
	}
}

// resumeMadeRecord writes the record of an upload that began at local, as the client writes it.
func resumeMadeRecord(t *testing.T, upl, server, local, name, onConflict string) {
	t.Helper()
	fi, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveUploadRecord(uploadRecord{ID: upl, Server: server, Local: local, Folder: testFolder,
		Name: name, OnConflict: onConflict, Size: fi.Size(), LocalModified: fi.ModTime(),
		StartedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// fakeInfo is the server's limits answer.
var fakeInfo = reply{status: http.StatusOK,
	body: `{"limits":{"max_file_size":1073741824,"max_chunk_size":67108864}}`}

// TestPutResumeMadeFindsTheFileWhenTheAnswerWasLost: a resume whose HEAD finds no upload, while the file the
// upload made is at its name with the same size and SHA-256, counts the upload as sent: the record is forgotten,
// a note says so, and nothing is sent again.
func TestPutResumeMadeFindsTheFileWhenTheAnswerWasLost(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-ok")
	nodeID := id.Derive("nod", "resume-made-ok")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fixture := resumeMadeFixture(nodeID, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page("", fixture))
	f.on("GET", "/api/v1/nodes/"+nodeID, reply{status: http.StatusOK, body: jsonOf(fixture)})
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if res.code != 0 {
		t.Fatalf("exit %d: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "the server made made.bin, though its answer to the last piece was lost") {
		t.Errorf("stderr %q does not note the made file", res.stderr)
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left after the resume: %v", r)
	}
	for _, call := range f.requests() {
		if call == "POST /api/v1/uploads" || strings.HasPrefix(call, "PATCH ") {
			t.Errorf("the resume sent a piece or made an upload: %s", call)
		}
	}
}

// TestPutResumeMadeLeavesANamedResumeAlone: a resume that names the file goes on under the person's choice, so a
// gone upload is not looked up by the record's name, even when a matching file sits there.
func TestPutResumeMadeLeavesANamedResumeAlone(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-named")
	nodeID := id.Derive("nod", "resume-made-named")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fixture := resumeMadeFixture(nodeID, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page("", fixture))
	f.on("GET", "/api/v1/nodes/"+nodeID, reply{status: http.StatusOK, body: jsonOf(fixture)})
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl, "--name", "other.bin")
	if res.code != 4 {
		t.Fatalf("exit %d, want 4: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "is no longer on the server") {
		t.Errorf("stderr %q does not keep the not-found error", res.stderr)
	}
	for _, call := range f.requests() {
		if strings.Contains(call, "/children") {
			t.Errorf("a named resume looked the file up: %s", call)
		}
	}
}

// TestPutResumeMadeRefusesAFileWithOtherBytes: a file of the same name and size but other bytes is not this
// upload's, so the resume keeps today's not-found error.
func TestPutResumeMadeRefusesAFileWithOtherBytes(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-other")
	nodeID := id.Derive("nod", "resume-made-other")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fixture := resumeMadeFixture(nodeID, "made.bin", []byte("other bytes"))

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page("", fixture))
	f.on("GET", "/api/v1/nodes/"+nodeID, reply{status: http.StatusOK, body: jsonOf(fixture)})
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if res.code != 4 {
		t.Fatalf("exit %d, want 4: %s", res.code, res.stderr)
	}
	want := "selfcloud: not_found: the upload " + upl + " of " + local + " is no longer on the server; if its last " +
		"piece arrived, the file was made, so look for made.bin with selfcloud ls; otherwise send it again\n"
	if res.stderr != want {
		t.Fatalf("stderr:\n%q\nwant:\n%q", res.stderr, want)
	}
}

// TestPutResumeMadeRefusesANodeWithNoSHA256: without a digest the file cannot be proven to be this upload's.
func TestPutResumeMadeRefusesANodeWithNoSHA256(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-nosha")
	nodeID := id.Derive("nod", "resume-made-nosha")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fixture := resumeMadeFixture(nodeID, "made.bin", data)
	fixture["sha256"] = ""

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page("", fixture))
	f.on("GET", "/api/v1/nodes/"+nodeID, reply{status: http.StatusOK, body: jsonOf(fixture)})
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if res.code != 4 {
		t.Fatalf("exit %d, want 4: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "is no longer on the server") {
		t.Errorf("stderr %q does not keep the not-found error", res.stderr)
	}
}

// TestPutResumeMadeRefusesAFileThatIsNotThere: the lookup finding nothing keeps today's not-found error.
func TestPutResumeMadeRefusesAFileThatIsNotThere(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-absent")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page(""))
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if res.code != 4 {
		t.Fatalf("exit %d, want 4: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "is no longer on the server") {
		t.Errorf("stderr %q does not keep the not-found error", res.stderr)
	}
}

// TestPutResumeMadeLeavesARenameUploadAlone: the server may have taken another name for a rename upload, so the
// lookup is not made and today's not-found error stands.
func TestPutResumeMadeLeavesARenameUploadAlone(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-rename")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "rename")

	res := f.run(Put, "--resume", upl)
	if res.code != 4 {
		t.Fatalf("exit %d, want 4: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "is no longer on the server") {
		t.Errorf("stderr %q does not keep the not-found error", res.stderr)
	}
	for _, call := range f.requests() {
		if strings.Contains(call, "/children") {
			t.Errorf("a rename upload was looked up: %s", call)
		}
	}
}

// TestPutResumeMadeChangedLocalWins: the local file check before a resume still runs first and wins, before any
// request is made.
func TestPutResumeMadeChangedLocalWins(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "resume-made-changed")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)

	f := newFake(t)
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")
	if err := os.WriteFile(local, []byte("other bytes now"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(local, later, later); err != nil {
		t.Fatal(err)
	}

	res := f.run(Put, "--resume", upl)
	if res.code != 2 {
		t.Fatalf("exit %d, want 2: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "usage:") || !strings.Contains(res.stderr, "not the one the upload began with") {
		t.Errorf("stderr %q does not refuse the changed local file", res.stderr)
	}
	f.wantNoCalls()
}

// resumeTreeServer is the fake server of TestPutResumeMadeTree: its first children listing is empty, as the tree
// run's own check of what is already there, and the later one, made by the resume's lookup, holds the file.
type resumeTreeServer struct {
	mu       sync.Mutex
	children int
	uploads  int
	patches  int
}

func (s *resumeTreeServer) handler(lostID string, lostFixture map[string]any, newID string, newFixture map[string]any,
	lostUpl, newUpl string, newData []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, fakeInfo.body)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/folders/"+testFolder+"/directories":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == folderPath():
			s.children++
			items := []map[string]any{}
			if s.children > 1 {
				items = append(items, lostFixture)
			}
			_, _ = io.WriteString(w, jsonOf(map[string]any{"items": items, "next_cursor": ""}))
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+lostUpl:
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+lostID:
			_, _ = io.WriteString(w, jsonOf(lostFixture))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads":
			s.uploads++
			w.Header().Set("Location", "/api/v1/uploads/"+newUpl)
			w.Header().Set("Upload-Offset", "0")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/uploads/"+newUpl:
			s.patches++
			w.Header().Set("Upload-Offset", strconv.Itoa(len(newData)))
			w.Header().Set("Selfcloud-Node-ID", newID)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+newID:
			_, _ = io.WriteString(w, jsonOf(newFixture))
		default:
			http.NotFound(w, r)
		}
	}
}

// TestPutResumeMadeTree: put -r goes on with a recorded file whose last piece's answer was lost while another file
// in the same tree is sent new; the resumed file counts as sent with its node id, and no upload is made for it.
func TestPutResumeMadeTree(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	lostUpl := id.Derive("upl", "resume-made-tree-lost")
	lostID := id.Derive("nod", "resume-made-tree-lost")
	newUpl := id.Derive("upl", "resume-made-tree-new")
	newID := id.Derive("nod", "resume-made-tree-new")
	lostData := []byte("the file whose answer was lost")
	newData := []byte("the file sent new")
	lostFixture := resumeMadeFixture(lostID, "lost.bin", lostData)
	newFixture := resumeMadeFixture(newID, "new.bin", newData)

	local := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(local, 0o700); err != nil {
		t.Fatal(err)
	}
	lostLocal := filepath.Join(local, "lost.bin")
	if err := os.WriteFile(lostLocal, lostData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "new.bin"), newData, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &resumeTreeServer{}
	srv := httptest.NewServer(s.handler(lostID, lostFixture, newID, newFixture, lostUpl, newUpl, newData))
	defer srv.Close()

	// The record has the remote path the tree builds: the top directory's name in the folder's root.
	fi, err := os.Stat(lostLocal)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveUploadRecord(uploadRecord{ID: lostUpl, Server: srv.URL, Local: lostLocal, Folder: testFolder,
		Path: "/tree", Name: "lost.bin", OnConflict: "fail", Size: fi.Size(), LocalModified: fi.ModTime(),
		StartedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Put([]string{"-r", "-v", "-j", "1", local, "--folder", testFolder, "--url", srv.URL}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "sent\ttree/lost.bin\t"+lostID) {
		t.Errorf("stdout %q does not report tree/lost.bin sent as %s", out.String(), lostID)
	}
	if !strings.Contains(errOut.String(), "the server made lost.bin, though its answer to the last piece was lost") {
		t.Errorf("stderr %q does not note the made file", errOut.String())
	}
	s.mu.Lock()
	uploads, patches := s.uploads, s.patches
	s.mu.Unlock()
	if uploads != 1 {
		t.Errorf("%d uploads made, want only the new file's", uploads)
	}
	if patches != 1 {
		t.Errorf("%d pieces sent, want only the new file's", patches)
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left after the run: %v", r)
	}
}
