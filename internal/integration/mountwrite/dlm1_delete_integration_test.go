// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/mount"
)

type deleteNodeInfo struct {
	ID   string `json:"id"`
	ETag string `json:"etag"`
}

// serverRaw sends a plain-text body with extra headers, as another client of the same server would.
func serverRaw(t *testing.T, s *integrationServer, method, path, key, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeNode(t *testing.T, rec *httptest.ResponseRecorder) deleteNodeInfo {
	t.Helper()
	var n deleteNodeInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &n); err != nil {
		t.Fatalf("node %q: %v", rec.Body.String(), err)
	}
	return n
}

// trashHolds reports whether the server's trash lists the node.
func trashHolds(t *testing.T, s *integrationServer, key, nodeID string) bool {
	t.Helper()
	rec := call(t, s.server, "GET", "/api/v1/trash", key, nil)
	wantStatus(t, rec, 200)
	var list struct {
		Items []deleteNodeInfo `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		if it.ID == nodeID {
			return true
		}
	}
	return false
}

// TestMountDeleteRefusedWhenServerChanged: the mount deletes with the ETag it knows. When another write
// changed the node on the server first, the server answers 412, the mount returns EIO, and the node is
// still live (not in the trash) with its newer state.
func TestMountDeleteRefusedWhenServerChanged(t *testing.T) {
	s, key, _, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	f, err := mount.New(api, mount.Options{Folder: folder.ID, CacheDir: filepath.Join(t.TempDir(), "cache"), Identity: "dlm1-test", SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	root := f.Root().Ino
	ctx := context.Background()

	create := serverRaw(t, s, "POST", "/api/v1/folders/"+folder.ID+"/files?"+url.Values{"path": {"/doc.txt"}}.Encode(), key, "one", nil)
	wantStatus(t, create, 201)
	file := decodeNode(t, create)
	dirRec := call(t, s.server, "POST", "/api/v1/folders/"+folder.ID+"/directories", key, map[string]any{"path": "/emptydir"})
	wantStatus(t, dirRec, 201)
	dir := decodeNode(t, dirRec)

	// The mount looks both up, so it knows their ETags.
	if _, e := f.Lookup(ctx, root, "doc.txt"); e != 0 {
		t.Fatalf("lookup doc.txt: %v", e)
	}
	if _, e := f.Lookup(ctx, root, "emptydir"); e != 0 {
		t.Fatalf("lookup emptydir: %v", e)
	}

	// Another client saves new content, and renames the directory, before the mount learns of it.
	newer := serverRaw(t, s, "PUT", "/api/v1/nodes/"+file.ID+"/content", key, "two", map[string]string{"If-Match": file.ETag})
	wantStatus(t, newer, 200)
	time.Sleep(2 * time.Millisecond) // a folder's ETag comes from its modified time in milliseconds
	rename := serverRaw(t, s, "PATCH", "/api/v1/nodes/"+dir.ID, key, `{"name":"renamed"}`, map[string]string{"Content-Type": "application/json"})
	wantStatus(t, rename, 200)

	if e := f.Unlink(ctx, root, "doc.txt"); e != syscall.EIO {
		t.Fatalf("unlink of a file changed on the server = %v, want EIO", e)
	}
	wantStatus(t, call(t, s.server, "GET", "/api/v1/nodes/"+file.ID, key, nil), 200)
	if trashHolds(t, s, key, file.ID) {
		t.Error("the file is in the trash")
	}
	if got := fileBody(t, s, key, file.ID); got != "two" {
		t.Errorf("file content = %q, want the newer save", got)
	}

	if e := f.Rmdir(ctx, root, "emptydir"); e != syscall.EIO {
		t.Fatalf("directory removal of a directory changed on the server = %v, want EIO", e)
	}
	wantStatus(t, call(t, s.server, "GET", "/api/v1/nodes/"+dir.ID, key, nil), 200)
	if trashHolds(t, s, key, dir.ID) {
		t.Error("the directory is in the trash")
	}
}

// deleteRig is a mount over a real server, for the cases where the mount's own changes must leave its
// cached ETags current, so an ordinary delete is not refused.
type deleteRig struct {
	s      *integrationServer
	key    string
	folder string
	f      *mount.FS
	root   uint64
	api    mount.API
}

func newDeleteRig(t *testing.T, quiet time.Duration) *deleteRig {
	t.Helper()
	s, key, _, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	f, err := mount.New(api, mount.Options{Folder: folder.ID, CacheDir: filepath.Join(t.TempDir(), "cache"), Identity: "dlm1-pos", SpoolQuiet: quiet, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return &deleteRig{s: s, key: key, folder: folder.ID, f: f, root: f.Root().Ino, api: api}
}

// save creates (or, with replace, reopens and truncates) a file, writes data and closes it.
func (r *deleteRig) save(t *testing.T, name, data string, replace bool) {
	t.Helper()
	ctx := context.Background()
	var h uint64
	var e syscall.Errno
	if replace {
		a, le := r.f.Lookup(ctx, r.root, name)
		if le != 0 {
			t.Fatalf("lookup %s: %v", name, le)
		}
		h, e = r.f.OpenWrite(ctx, a.Ino, true)
	} else {
		_, h, e = r.f.Create(ctx, r.root, name)
	}
	if e != 0 {
		t.Fatalf("open %s: %v", name, e)
	}
	if _, e = r.f.Write(h, 0, []byte(data)); e != 0 {
		t.Fatalf("write %s: %v", name, e)
	}
	if e = r.f.Release(h); e != 0 {
		t.Fatalf("release %s: %v", name, e)
	}
}

// serverID returns the ID the server holds for a live name in the folder, or "" when there is none.
func (r *deleteRig) serverID(t *testing.T, name string) string {
	t.Helper()
	nodes, err := r.api.Children(context.Background(), r.folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == name {
			return n.ID
		}
	}
	return ""
}

// removed checks a delete: errno 0, the name gone from the folder, and the node in the trash.
func (r *deleteRig) removed(t *testing.T, id string, e syscall.Errno) {
	t.Helper()
	if e != 0 {
		t.Fatalf("delete = %v, want success", e)
	}
	if !trashHolds(t, r.s, r.key, id) {
		t.Errorf("node %s is not in the trash", id)
	}
}

func TestMountDeleteAfterOwnChanges(t *testing.T) {
	ctx := context.Background()

	t.Run("create write close then unlink", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		r.save(t, "a.txt", "one", false)
		awaitMountWrites(t, r.f)
		id := r.serverID(t, "a.txt")
		if id == "" {
			t.Fatal("the file was not uploaded")
		}
		r.removed(t, id, r.f.Unlink(ctx, r.root, "a.txt"))
	})

	t.Run("second version then unlink", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		r.save(t, "a.txt", "one", false)
		awaitMountWrites(t, r.f)
		r.save(t, "a.txt", "two", true)
		awaitMountWrites(t, r.f)
		id := r.serverID(t, "a.txt")
		r.removed(t, id, r.f.Unlink(ctx, r.root, "a.txt"))
	})

	t.Run("atomic save over an existing file then unlink", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		r.save(t, "doc.txt", "old", false)
		awaitMountWrites(t, r.f)
		r.save(t, "tmp.txt", "new", false)
		awaitMountWrites(t, r.f)
		if e := r.f.Rename(ctx, r.root, "tmp.txt", r.root, "doc.txt", 0); e != 0 {
			t.Fatalf("rename over doc.txt: %v", e)
		}
		awaitMountWrites(t, r.f)
		id := r.serverID(t, "doc.txt")
		r.removed(t, id, r.f.Unlink(ctx, r.root, "doc.txt"))
	})

	t.Run("plain rename then unlink", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		r.save(t, "a.txt", "one", false)
		awaitMountWrites(t, r.f)
		if e := r.f.Rename(ctx, r.root, "a.txt", r.root, "b.txt", 0); e != 0 {
			t.Fatalf("rename: %v", e)
		}
		awaitMountWrites(t, r.f)
		id := r.serverID(t, "b.txt")
		r.removed(t, id, r.f.Unlink(ctx, r.root, "b.txt"))
	})

	t.Run("mkdir then remove", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		a, e := r.f.Mkdir(ctx, r.root, "d")
		if e != 0 {
			t.Fatalf("mkdir: %v", e)
		}
		_ = a
		id := r.serverID(t, "d")
		r.removed(t, id, r.f.Rmdir(ctx, r.root, "d"))
	})

	t.Run("mkdir, rename, then remove", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		if _, e := r.f.Mkdir(ctx, r.root, "d"); e != 0 {
			t.Fatalf("mkdir: %v", e)
		}
		time.Sleep(2 * time.Millisecond) // a folder's ETag comes from its modified time in milliseconds
		if e := r.f.Rename(ctx, r.root, "d", r.root, "d2", 0); e != 0 {
			t.Fatalf("rename: %v", e)
		}
		id := r.serverID(t, "d2")
		r.removed(t, id, r.f.Rmdir(ctx, r.root, "d2"))
	})

	t.Run("listed file unchanged then unlink", func(t *testing.T) {
		r := newDeleteRig(t, -1)
		c := serverRaw(t, r.s, "POST", "/api/v1/folders/"+r.folder+"/files?"+url.Values{"path": {"/seen.txt"}}.Encode(), r.key, "x", nil)
		wantStatus(t, c, 201)
		id := decodeNode(t, c).ID
		if _, e := r.f.Lookup(ctx, r.root, "seen.txt"); e != 0 {
			t.Fatalf("lookup: %v", e)
		}
		r.removed(t, id, r.f.Unlink(ctx, r.root, "seen.txt"))
	})

	t.Run("unlink before the upload has run", func(t *testing.T) {
		r := newDeleteRig(t, time.Hour)
		r.save(t, "never.txt", "x", false)
		if e := r.f.Unlink(ctx, r.root, "never.txt"); e != 0 {
			t.Fatalf("unlink before upload = %v, want success", e)
		}
		if id := r.serverID(t, "never.txt"); id != "" {
			t.Errorf("the server holds %s", id)
		}
		rec := call(t, r.s.server, "GET", "/api/v1/trash", r.key, nil)
		wantStatus(t, rec, 200)
		var list struct {
			Items []deleteNodeInfo `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 0 {
			t.Errorf("trash holds %d items, want none", len(list.Items))
		}
	})
}
