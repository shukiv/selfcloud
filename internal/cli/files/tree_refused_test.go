// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestGetTreeReportsNamesItCannotWrite(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonOutput), func(t *testing.T) {
			isolate(t, testAccountKey)
			rootID := id.Derive("nod", "refused-root")
			cfgID := id.Derive("nod", "refused-cfg")
			okID := id.Derive("nod", "refused-ok")
			hiddenID := id.Derive("nod", "refused-hidden")
			deviceID := id.Derive("nod", "refused-device")
			shortcutID := id.Derive("nod", "refused-shortcut")
			content := []byte("ok\n")
			sum := sha256.Sum256(content)
			digest := hex.EncodeToString(sum[:])
			makeNode := func(nodeID, name, kind string) map[string]any {
				v := node(nodeID, name, kind)
				if nodeID == okID {
					v["size"], v["sha256"], v["etag"] = len(content), digest, `"v1"`
				}
				return v
			}
			rootDoc := makeNode(rootID, "tree", "dir")
			rootChildren := map[string]any{"items": []any{
				makeNode(hiddenID, ".hidden", "file"),
				makeNode(cfgID, ".cfg", "dir"),
				makeNode(deviceID, "CON", "file"),
				makeNode(okID, "ok.txt", "file"),
				makeNode(shortcutID, "shortcut", "shortcut"),
			}}
			cfgChildren := map[string]any{"items": []any{makeNode(id.Derive("nod", "cfg-a"), "a.txt", "file"),
				makeNode(id.Derive("nod", "cfg-b"), "b.txt", "file")}}
			var requests []string
			var requestsMu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestsMu.Lock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				requestsMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/nodes/" + rootID:
					_ = json.NewEncoder(w).Encode(rootDoc)
				case "/api/v1/nodes/" + rootID + "/children":
					_ = json.NewEncoder(w).Encode(rootChildren)
				case "/api/v1/nodes/" + okID:
					_ = json.NewEncoder(w).Encode(makeNode(okID, "ok.txt", "file"))
				case "/api/v1/nodes/" + cfgID + "/children":
					_ = json.NewEncoder(w).Encode(cfgChildren)
				case "/api/v1/nodes/" + okID + "/content":
					w.Header().Set("ETag", `"v1"`)
					if r.Header.Get("Range") != "" {
						w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(content)-1, len(content)))
						w.WriteHeader(http.StatusPartialContent)
					}
					_, _ = w.Write(content)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"missing"}}`)
				}
			}))
			defer srv.Close()
			dest := t.TempDir()
			args := []string{"-r", rootID, dest, "--url", srv.URL}
			if jsonOutput {
				args = append(args, "--json")
			}
			var stdout, stderr strings.Builder
			code := Get(args, &stdout, &stderr)
			requestsMu.Lock()
			seen := append([]string(nil), requests...)
			requestsMu.Unlock()
			if code != 7 {
				t.Fatalf("get exit %d, want partial (7); requests %v; stdout %q; stderr %q", code, seen, stdout.String(), stderr.String())
			}
			got, err := os.ReadFile(filepath.Join(dest, "tree", "ok.txt"))
			if err != nil || string(got) != string(content) {
				t.Fatalf("ok.txt = %q, error %v", got, err)
			}
			for _, request := range seen {
				if request == "GET /api/v1/nodes/"+cfgID+"/children" {
					t.Fatalf("refused folder's children were requested: %v", seen)
				}
			}
			if jsonOutput {
				var report getTreeReport
				if err := json.Unmarshal([]byte(stdout.String()), &report); err != nil {
					t.Fatalf("JSON report: %v; output %q", err, stdout.String())
				}
				failed := map[string]bool{}
				folderMessage := ""
				for _, item := range report.Failed {
					failed[item.Rel] = true
					if item.Rel == "tree/.cfg" {
						folderMessage = item.Message
					}
				}
				for _, rel := range []string{"tree/.hidden", "tree/.cfg", "tree/CON"} {
					if !failed[rel] {
						t.Errorf("failed JSON lacks %s: %#v", rel, report.Failed)
					}
				}
				if !strings.Contains(strings.ToLower(folderMessage), "a folder, not fetched with what it holds") {
					t.Errorf("folder error: %#v", report.Failed)
				}
				if len(report.Skipped) != 1 || report.Skipped[0].Rel != "tree/shortcut" {
					t.Errorf("skipped JSON = %#v", report.Skipped)
				}
			} else {
				for _, rel := range []string{"tree/.hidden", "tree/.cfg", "tree/CON"} {
					if !strings.Contains(stderr.String(), "failed: "+rel+":") {
						t.Errorf("stderr lacks failed %s: %q", rel, stderr.String())
					}
				}
				if !strings.Contains(stderr.String(), "a folder, not fetched with what it holds") {
					t.Errorf("stderr lacks folder hint: %q", stderr.String())
				}
			}
		})
	}
}

func TestGetTreeAllRefusedNamesIsNotPartial(t *testing.T) {
	isolate(t, testAccountKey)
	rootID := id.Derive("nod", "all-refused-root")
	files := []map[string]any{node(id.Derive("nod", "all-refused-a"), ".hidden", "file"),
		node(id.Derive("nod", "all-refused-b"), "CON", "file")}
	rootDoc := node(rootID, "tree", "dir")
	children := map[string]any{"items": files}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes/" + rootID:
			_ = json.NewEncoder(w).Encode(rootDoc)
		case "/api/v1/nodes/" + rootID + "/children":
			_ = json.NewEncoder(w).Encode(children)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	var stdout, stderr strings.Builder
	code := Get([]string{"-r", rootID, t.TempDir(), "--url", srv.URL}, &stdout, &stderr)
	if code == 0 || code == 7 {
		t.Fatalf("get exit %d, want a non-partial failure; stdout %q; stderr %q", code, stdout.String(), stderr.String())
	}
}
