// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/id"
)

const (
	testAccountKey = "sc_acct_TESTKEY_0123456789abcdefghijklmnopqrstuvwxyz"
	testDeviceTok  = "scd_TESTDEVICE_0123456789abcdefghijklmnopqrstuvwxyz"
)

var (
	testFolder = id.Derive("fld", "shell-folder")
	testNodeA  = id.Derive("nod", "shell-a")
	testNodeB  = id.Derive("nod", "shell-b")
	testNodeC  = id.Derive("nod", "shell-c")
)

// fakeDrive serves the folder list and the children of a few paths.
type fakeDrive struct {
	t       *testing.T
	srv     *httptest.Server
	folders []map[string]any
	nodes   map[string][]map[string]any
	whoami  map[string]any
	calls   []string
}

func newFakeDrive(t *testing.T) *fakeDrive {
	t.Helper()
	f := &fakeDrive{t: t, nodes: map[string][]map[string]any{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDrive) on(dir string, items ...map[string]any) { f.nodes[dir] = items }

func (f *fakeDrive) handle(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.URL.RequestURI())
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/api/v1/folders":
		f.write(w, f.folders)
	case r.URL.Path == "/api/v1/whoami":
		if f.whoami == nil {
			f.notFound(w)
			return
		}
		_ = json.NewEncoder(w).Encode(f.whoami)
	case strings.HasPrefix(r.URL.Path, "/api/v1/folders/"+testFolder+"/children"):
		f.write(w, f.nodes[r.URL.Query().Get("path")])
	case strings.HasPrefix(r.URL.Path, "/api/v1/nodes/"):
		f.serveNode(w, r, strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"))
	default:
		f.notFound(w)
	}
}

// serveNode answers a node's document, and its content with ranges, for the download tests.
func (f *fakeDrive) serveNode(w http.ResponseWriter, r *http.Request, rest string) {
	nodeID, suffix, _ := strings.Cut(rest, "/")
	doc, ok := f.findNode(nodeID)
	if !ok || (suffix != "" && suffix != "content") {
		f.notFound(w)
		return
	}
	content := []byte("content of " + doc["name"].(string))
	sum := sha256.Sum256(content)
	etag := `"v1-` + nodeID + `"`
	if suffix == "" {
		out := map[string]any{}
		for k, v := range doc {
			out[k] = v
		}
		out["size"] = len(content)
		out["etag"] = etag
		out["sha256"] = hex.EncodeToString(sum[:])
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("ETag", etag)
	start, end := 0, len(content)-1
	if h := r.Header.Get("Range"); h != "" && r.Header.Get("If-Range") == etag {
		if _, err := fmt.Sscanf(h, "bytes=%d-%d", &start, &end); err != nil || start < 0 || end < start ||
			end >= len(content) {
			f.notFound(w)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(content)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(content[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	_, _ = w.Write(content)
}

// findNode finds a node by its id in the served directories.
func (f *fakeDrive) findNode(nodeID string) (map[string]any, bool) {
	for _, items := range f.nodes {
		for _, doc := range items {
			if doc["id"] == nodeID {
				return doc, true
			}
		}
	}
	return nil, false
}

func (f *fakeDrive) notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"not here"}}`)
}

func (f *fakeDrive) write(w http.ResponseWriter, items []map[string]any) {
	if items == nil {
		items = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

// node is a node document as the API writes it.
func node(nodeID, name, kind string) map[string]any {
	return map[string]any{
		"id": nodeID, "folder_id": testFolder, "name": name, "kind": kind, "size": 12,
		"modified_at": "2026-12-01T10:00:00Z", "role": "manager",
	}
}

// folder is a folder document.
func folder(fid, name, kind, role string) map[string]any {
	return map[string]any{"id": fid, "name": name, "kind": kind, "role": role}
}

// testSession returns a session already in testFolder, with no interaction.
func testSession(t *testing.T, f *fakeDrive) (*session, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	t.Setenv("SELFCLOUD_TOKEN", testAccountKey)
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	old := stdin
	stdin = strings.NewReader("")
	t.Cleanup(func() { stdin = old })

	g := conn.Global{URL: f.srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second, HeaderTimeout: time.Second}
	c, err := files.Dial(g, io.Discard)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	var out, errOut bytes.Buffer
	s := &session{
		g: g, gflags: []string{"--url", f.srv.URL},
		c: c, folderID: testFolder, folderName: "My files", path: "/",
		stdout: &out, stderr: &errOut,
	}
	return s, &out, &errOut
}

// record replaces one entry of run and returns the words it was called with.
func record(t *testing.T, command string, code int) *[][]string {
	t.Helper()
	old, ok := run[command]
	if !ok {
		t.Fatalf("%s is not in run", command)
	}
	var calls [][]string
	run[command] = func(args []string, stdout, stderr io.Writer) int {
		calls = append(calls, append([]string(nil), args...))
		return code
	}
	t.Cleanup(func() { run[command] = old })
	return &calls
}

// typeInput makes the interactive terminal read text.
func typeInput(s *session, text string) {
	s.initTerminal(&ctrlCReader{r: strings.NewReader(text)}, "")
}

// withTerminals makes every file descriptor look like a terminal and feeds the prompt text.
func withTerminals(t *testing.T, input string) {
	t.Helper()
	oldTTY, oldIn := isTerminal, stdin
	isTerminal = func(int) bool { return true }
	stdin = strings.NewReader(input)
	t.Cleanup(func() { isTerminal, stdin = oldTTY, oldIn })
}
