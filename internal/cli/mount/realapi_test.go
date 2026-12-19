// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

// realAPIOver makes the real API over a test server running h.
func realAPIOver(t *testing.T, h http.HandlerFunc) API {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := client.New(client.Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return NewAPI(c)
}

// writeList answers with one page of items and the cursor after it.
func writeList(w http.ResponseWriter, items any, next string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "next_cursor": next})
}

// TestFoldersPages: the real API follows the cursor until the listing ends.
func TestFoldersPages(t *testing.T) {
	var mu sync.Mutex
	var cursors []string
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/folders" {
			http.NotFound(w, r)
			return
		}
		cursor := r.URL.Query().Get("cursor")
		mu.Lock()
		cursors = append(cursors, cursor)
		mu.Unlock()
		if cursor == "" {
			writeList(w, []Folder{{ID: "fld_a", Name: "A", Kind: "team", RootNodeID: "nod_a"}}, "next")
			return
		}
		writeList(w, []Folder{{ID: "fld_b", Name: "B", Kind: "team", RootNodeID: "nod_b"}}, "")
	})
	folders, err := api.Folders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(folders) != 2 || folders[0].ID != "fld_a" || folders[1].ID != "fld_b" {
		t.Fatalf("folders = %+v", folders)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cursors) != 2 || cursors[0] != "" || cursors[1] != "next" {
		t.Fatalf("cursors = %q", cursors)
	}
}

// TestChildrenPath: a folder id and a node id name different routes.
func TestChildrenPath(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		writeList(w, []Node{}, "")
	})
	ctx := context.Background()
	if _, err := api.Children(ctx, "fld_x"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Children(ctx, "nod_y"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/api/v1/folders/fld_x/children", "/api/v1/nodes/nod_y/children"}
	if fmt.Sprint(paths) != fmt.Sprint(want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}

func TestNamespaceRoutesAndPreconditions(t *testing.T) {
	folder, parent, node := id.New("fld"), id.New("nod"), id.New("nod")
	var seen int
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		seen++
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/folders/" + folder + "/directories":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["parent"] != parent || body["name"] != "docs" {
				t.Errorf("directory body = %#v, %v", body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+node+`","parent_id":"`+parent+`","name":"docs","kind":"dir","etag":"\"d1\""}`)
		case "POST /api/v1/nodes/" + node + "/move":
			if r.Header.Get("If-Match") != `"v1"` {
				t.Errorf("move If-Match = %q", r.Header.Get("If-Match"))
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["folder"] != folder || body["parent"] != parent || body["name"] != "renamed" || body["on_conflict"] != "replace" {
				t.Errorf("move body = %#v, %v", body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+node+`","parent_id":"`+parent+`","name":"renamed","kind":"file","etag":"\"v2\""}`)
		case "DELETE /api/v1/nodes/" + node:
			if r.Header.Get("If-Match") != `"v2"` {
				t.Errorf("delete If-Match = %q", r.Header.Get("If-Match"))
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	created, err := api.CreateDirectory(ctx, folder, parent, "docs")
	if err != nil || created.ID != node {
		t.Fatalf("CreateDirectory = %+v, %v", created, err)
	}
	moved, err := api.MoveNode(ctx, node, `"v1"`, MoveTarget{Folder: folder, Parent: parent, Name: "renamed", OnConflict: "replace"})
	if err != nil || moved.ETag != `"v2"` {
		t.Fatalf("MoveNode = %+v, %v", moved, err)
	}
	if err := api.DeleteNode(ctx, node, `"v2"`); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	if seen != 3 {
		t.Fatalf("requests = %d", seen)
	}
}

// TestReadRangeReal: the version and the range the server answers decide the result.
func TestReadRangeReal(t *testing.T) {
	const etag = `"v1"`
	cases := []struct {
		name     string
		status   int
		header   map[string]string
		body     string
		changed  bool
		wantData string
	}{
		{"partial", http.StatusPartialContent, map[string]string{
			"ETag": etag, "Content-Range": "bytes 2-3/4"}, "cd", false, "cd"},
		{"whole", http.StatusOK, map[string]string{"ETag": etag}, "abcd", false, ""},
		{"wholechanged", http.StatusOK, map[string]string{"ETag": `"v2"`}, "abcd", true, ""},
		{"precondition", http.StatusPreconditionFailed, map[string]string{"ETag": `"v2"`},
			`{"error":{"code":"precondition_failed","message":"the file changed"}}`, true, ""},
		{"changed", http.StatusPartialContent, map[string]string{
			"ETag": `"v2"`, "Content-Range": "bytes 2-3/4"}, "cd", true, ""},
		{"badrange", http.StatusPartialContent, map[string]string{
			"ETag": etag, "Content-Range": "bytes 1-2/4"}, "cd", false, ""},
		{"wrongtotal", http.StatusPartialContent, map[string]string{
			"ETag": etag, "Content-Range": "bytes 2-3/5"}, "cd", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Range"); got != "bytes=2-3" {
					t.Errorf("Range = %q", got)
				}
				if got := r.Header.Get("If-Match"); got != etag {
					t.Errorf("If-Match = %q", got)
				}
				if got := r.Header.Get("If-Range"); got != "" {
					t.Errorf("If-Range = %q, want it left out", got)
				}
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			data, err := api.ReadRange(context.Background(), "nod_file", etag, 2, 2, 4)
			switch {
			case tc.changed:
				if !errors.Is(err, ErrChanged) {
					t.Fatalf("err = %v, want ErrChanged", err)
				}
			case tc.wantData == "":
				if err == nil {
					t.Fatalf("err = nil, data = %q", data)
				}
			default:
				if err != nil || string(data) != tc.wantData {
					t.Fatalf("data = %q, err = %v", data, err)
				}
			}
		})
	}
}

// TestReadRangeWholeFileIsNotRead: a 200 answer to a range is refused, and its whole body is never read.
func TestReadRangeWholeFileIsNotRead(t *testing.T) {
	const etag = `"v1"`
	body := &countedBody{reader: bytes.NewReader(make([]byte, 1<<20))}
	api := &realAPI{stream: func(context.Context, client.Request, time.Duration) (*client.StreamResponse, error) {
		return &client.StreamResponse{Status: http.StatusOK, Header: http.Header{"Etag": {`"v2"`}}, Body: body}, nil
	}}
	_, err := api.ReadRange(context.Background(), "nod_file", etag, 0, 4, 1<<30)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if body.read > 64<<10 {
		t.Fatalf("200 guard read %d bytes, want at most 64 KiB", body.read)
	}
}

type countedBody struct {
	reader *bytes.Reader
	read   int
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += n
	return n, err
}

func (*countedBody) Close() error { return nil }

// TestChangesReal: the start cursor, one page and its Retry-After are read as the API sends them.
func TestChangesReal(t *testing.T) {
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/changes/start":
			if got := r.URL.Query().Get("space"); got != "fld_s" {
				t.Errorf("space = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"cursor":"c0"}`)
		case "/api/v1/changes":
			q := r.URL.Query()
			if q.Get("space") != "fld_s" || q.Get("cursor") != "c0" || q.Get("wait") != "25" {
				t.Errorf("query = %v", q)
			}
			w.Header().Set("Retry-After", "7")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"changes":[{"node_id":"nod_x","relist":true}],"cursor":"c1"}`)
		default:
			http.NotFound(w, r)
		}
	})
	cursor, err := api.ChangesStart(context.Background(), "fld_s")
	if err != nil || cursor != "c0" {
		t.Fatalf("ChangesStart = %q, %v", cursor, err)
	}
	feed, err := api.Changes(context.Background(), "fld_s", cursor, 25)
	if err != nil {
		t.Fatal(err)
	}
	if feed.Cursor != "c1" || feed.RetryAfter != 7*time.Second || len(feed.Changes) != 1 || !feed.Changes[0].Relist {
		t.Fatalf("feed = %+v", feed)
	}
}

// TestRetryAfterHeader: an HTTP date, a value over the cap, and a value that cannot be read are handled.
func TestRetryAfterHeader(t *testing.T) {
	cases := []struct {
		header string
		check  func(time.Duration) bool
	}{
		{time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat), func(d time.Duration) bool {
			return d > 0 && d <= 30*time.Second
		}},
		{"120", func(d time.Duration) bool { return d == 30*time.Second }},
		{"999999999999", func(d time.Duration) bool { return d == 30*time.Second }},
		{"not a delay", func(d time.Duration) bool { return d == 0 }},
	}
	for _, tc := range cases {
		api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", tc.header)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"changes":[],"cursor":"c1"}`)
		})
		feed, err := api.Changes(context.Background(), "fld_s", "c0", 0)
		if err != nil {
			t.Fatal(err)
		}
		if !tc.check(feed.RetryAfter) {
			t.Fatalf("Retry-After %q became %v", tc.header, feed.RetryAfter)
		}
	}
}

// TestAPIErrorSentinels: the status the server sends picks the sentinel a caller tests.
func TestAPIErrorSentinels(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{http.StatusForbidden, ErrForbidden},
		{http.StatusNotFound, ErrNotFound},
		{http.StatusGone, ErrGone},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"error":{"code":"x","message":"no"}}`)
			})
			if _, err := api.Shared(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// changesHandler is a test server's changes routes: a start cursor, then a held request.
func changesHandler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/changes/start":
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"cursor":"c0"}`)
	case "/api/v1/changes":
		<-r.Context().Done()
	default:
		http.NotFound(w, r)
	}
}

// TestRealRoot: folders, the hidden one left out and the virtual shared space make up the root, and the personal space
// is read through its folder route.
func TestRealRoot(t *testing.T) {
	personal := Folder{ID: id.New("fld"), Name: "Mine", Kind: "personal", RootNodeID: id.New("nod")}
	teamA := Folder{ID: id.New("fld"), Name: "Team A", Kind: "team", RootNodeID: id.New("nod")}
	hidden := Folder{ID: id.New("fld"), Name: "Team Hidden", Kind: "team", RootNodeID: id.New("nod"), Hidden: true}
	teamB := Folder{ID: id.New("fld"), Name: "Team B", Kind: "team", RootNodeID: id.New("nod")}
	shared := Node{ID: id.New("nod"), Name: "a document.txt", Kind: "file", Size: 3, ETag: `"v1"`}

	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/folders":
			writeList(w, []Folder{personal, teamA, hidden, teamB}, "")
		case "/api/v1/shared":
			writeList(w, []Node{shared}, "")
		case "/api/v1/folders/" + personal.ID + "/children":
			writeList(w, []Node{}, "")
		default:
			changesHandler(w, r)
		}
	})
	dir := t.TempDir()
	f, err := New(api, Options{CacheDir: dir, Identity: "real-root-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	want := []string{"My files", "Team A", "Team B", "Shared with me"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("root names = %q, want %q", names, want)
	}
}

// TestRealAPIDeadlines: every call returns within the caller's deadline, even when the server never answers.
func TestRealAPIDeadlines(t *testing.T) {
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	calls := []struct {
		name string
		call func(ctx context.Context) error
	}{
		{"Folders", func(ctx context.Context) error { _, err := api.Folders(ctx); return err }},
		{"Shared", func(ctx context.Context) error { _, err := api.Shared(ctx); return err }},
		{"Children", func(ctx context.Context) error { _, err := api.Children(ctx, "fld_x"); return err }},
		{"ChangesStart", func(ctx context.Context) error { _, err := api.ChangesStart(ctx, "fld_x"); return err }},
		{"Changes", func(ctx context.Context) error { _, err := api.Changes(ctx, "fld_x", "c0", 0); return err }},
		{"ReadRange", func(ctx context.Context) error {
			_, err := api.ReadRange(ctx, "nod_x", `"v1"`, 0, 4, 10)
			return err
		}},
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			start := time.Now()
			if err := c.call(ctx); err == nil {
				t.Fatal("the call did not report the deadline")
			}
			if d := time.Since(start); d > time.Second {
				t.Fatalf("%s took %v past the 200ms deadline", c.name, d)
			}
		})
	}
}

// TestRealAPI429WaitsNoLongerThanTheDeadline: a refused request with a long Retry-After still ends at the deadline.
func TestRealAPI429WaitsNoLongerThanTheDeadline(t *testing.T) {
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "20")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"code":"busy","message":"busy"}}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := api.Children(ctx, "fld_x"); err == nil {
		t.Fatal("the call did not report the deadline")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Children took %v past the 200ms deadline", d)
	}
}

// TestChangesGoneReal: a 410 on the changes route is ErrGone.
func TestChangesGoneReal(t *testing.T) {
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	})
	if _, err := api.Changes(context.Background(), "fld_s", "c0", 0); !errors.Is(err, ErrGone) {
		t.Fatalf("err = %v, want ErrGone", err)
	}
}

// TestSharedForbiddenLeavesTheSpaceOut: a refused shared listing means a root without the virtual space.
func TestSharedForbiddenLeavesTheSpaceOut(t *testing.T) {
	personal := Folder{ID: id.New("fld"), Name: "Mine", Kind: "personal", RootNodeID: id.New("nod")}
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/folders":
			writeList(w, []Folder{personal}, "")
		case "/api/v1/shared":
			w.WriteHeader(http.StatusForbidden)
		default:
			changesHandler(w, r)
		}
	})
	f, err := New(api, Options{CacheDir: t.TempDir(), Identity: "shared-forbidden-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	if len(entries) != 1 || entries[0].Name != "My files" {
		t.Fatalf("root = %+v", entries)
	}
}
