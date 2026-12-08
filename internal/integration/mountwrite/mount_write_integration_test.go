// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"bytes"
	"context"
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
	"syscall"
	"testing"
	"time"

	serverapi "github.com/shukiv/selfcloud/internal/api"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// These tests exercise mount's plain Go filesystem against the real API handler; none needs /dev/fuse.

type integrationServer struct {
	server    *serverapi.Server
	store     *store.Store
	admin     string
	accountID string
}

func (s *integrationServer) Handler() http.Handler { return s.server.Handler() }

func uploadSetup(t *testing.T, mutate ...func(*config.Config)) (*integrationServer, string, string, struct {
	ID string `json:"id"`
}) {
	t.Helper()
	data := t.TempDir()
	cfg := config.Defaults()
	cfg.DataDir, cfg.Store.Path, cfg.Storage.MinFree = data, filepath.Join(data, "selfcloud.db"), 0
	for _, change := range mutate {
		change(cfg)
	}
	st, err := store.Open(context.Background(), store.Options{Path: cfg.Store.Path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv, err := serverapi.New(serverapi.Options{Config: cfg, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	admin, prefix, hash := auth.NewKey(auth.AdminKeyPrefix)
	if err := st.Write(context.Background(), func(tx *store.Tx) error {
		return tx.InsertAPIKey(context.Background(), &store.APIKey{ID: id.New("key"), Name: "integration", Prefix: prefix, Hash: hash, CreatedAt: store.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	accRec := call(t, srv, "POST", "/api/v1/accounts", admin, map[string]any{"name": "Mount test"})
	wantStatus(t, accRec, 201)
	var acc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(accRec.Body.Bytes(), &acc); err != nil {
		t.Fatal(err)
	}
	keyRec := call(t, srv, "POST", "/api/v1/accounts/"+acc.ID+"/keys", admin, map[string]any{"name": "mount"})
	wantStatus(t, keyRec, 201)
	var credential struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &credential); err != nil {
		t.Fatal(err)
	}
	folderRec := call(t, srv, "POST", "/api/v1/accounts/"+acc.ID+"/folders", credential.Key, map[string]any{"name": "Docs"})
	wantStatus(t, folderRec, 201)
	var folder struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(folderRec.Body.Bytes(), &folder); err != nil {
		t.Fatal(err)
	}
	return &integrationServer{server: srv, store: st, admin: admin, accountID: acc.ID}, credential.Key, acc.ID, folder
}

func call(t *testing.T, s *serverapi.Server, method, path, credential string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status %d want %d: %s", rec.Code, want, rec.Body.String())
	}
}
func adminKey(_ *testing.T, s *integrationServer) string { return s.admin }
func fileBody(t *testing.T, s *integrationServer, key, nodeID string) string {
	t.Helper()
	rec := call(t, s.server, "GET", "/api/v1/nodes/"+nodeID+"/content", key, nil)
	wantStatus(t, rec, 200)
	return rec.Body.String()
}

type commitBarrierAPI struct {
	mount.API
	entered chan struct{}
	once    sync.Once
}

type loseFirstPieceReplyAPI struct {
	mount.API
	once sync.Once
}

type loseFinalReplyAPI struct {
	mount.API
	once sync.Once
}

func (a *loseFinalReplyAPI) UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (int64, string, string, error) {
	next, node, etag, err := a.API.UploadPiece(ctx, uploadID, off, piece)
	if err == nil && node != "" {
		lost := false
		a.once.Do(func() { lost = true })
		if lost {
			return off, "", "", mount.ErrTransient
		}
	}
	return next, node, etag, err
}

func (a *loseFirstPieceReplyAPI) UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (int64, string, string, error) {
	next, node, etag, err := a.API.UploadPiece(ctx, uploadID, off, piece)
	if err == nil && off == 0 {
		lost := false
		a.once.Do(func() { lost = true })
		if lost {
			return off, "", "", mount.ErrTransient
		}
	}
	return next, node, etag, err
}

func (a *commitBarrierAPI) UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (int64, string, string, error) {
	next, node, etag, err := a.API.UploadPiece(ctx, uploadID, off, piece)
	if err == nil && node != "" {
		a.once.Do(func() { close(a.entered) })
		<-ctx.Done()
	}
	return next, node, etag, err
}

func mountHTTP(t *testing.T, ts *httptest.Server, key, folder, cache, identity string, api mount.API) *mount.FS {
	t.Helper()
	c, err := client.New(client.Options{BaseURL: ts.URL, Credential: key})
	if err != nil {
		t.Fatal(err)
	}
	if api == nil {
		api = mount.NewAPI(c)
	}
	f, err := mount.New(api, mount.Options{Folder: folder, CacheDir: cache, Identity: identity, SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func awaitMountWrites(t *testing.T, f *mount.FS) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.WaitPending(ctx)
	if p := f.Pending(); len(p) != 0 {
		t.Fatalf("pending mount writes: %#v", p)
	}
}

// TestMountWritesAgainstServerHandler exercises the mount FS through the real API handler and store.
func TestMountWritesAgainstServerHandler(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c, err := client.New(client.Options{BaseURL: ts.URL, Credential: key})
	if err != nil {
		t.Fatal(err)
	}
	api := mount.NewAPI(c)
	f, err := mount.New(api, mount.Options{Folder: folder.ID, CacheDir: filepath.Join(t.TempDir(), "cache"), Identity: "mount-test-account", SpoolQuiet: -1, SpoolReserve: 0, Now: func() time.Time { return time.Date(2026, 12, 8, 9, 5, 0, 0, time.Local) }, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	root := f.Root().Ino
	write := func(name, data string, replace bool) {
		t.Helper()
		var attr mount.Attr
		var h uint64
		var e syscall.Errno
		if replace {
			attr, e = f.Lookup(context.Background(), root, name)
			if e != 0 {
				t.Fatalf("lookup %s: %v", name, e)
			}
			h, e = f.OpenWrite(context.Background(), attr.Ino, true)
		} else {
			attr, h, e = f.Create(context.Background(), root, name)
		}
		if e != 0 {
			t.Fatalf("open %s: %v", name, e)
		}
		if _, e = f.Write(h, 0, []byte(data)); e != 0 {
			t.Fatalf("write %s: %v", name, e)
		}
		if e = f.Release(h); e != 0 {
			t.Fatalf("release %s: %v", name, e)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		f.WaitPending(ctx)
		if pending := f.Pending(); len(pending) != 0 {
			t.Fatalf("pending after %s: %#v", name, pending)
		}
	}
	write("through-fs.txt", "first", false)
	write("through-fs.txt", "second", true)
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var original mount.Node
	for _, node := range nodes {
		if node.Name == "through-fs.txt" {
			original = node
		}
	}
	if original.ID == "" {
		t.Fatal("committed target missing before guarded replace")
	}
	attr, errno := f.Lookup(context.Background(), root, "through-fs.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.OpenWrite(context.Background(), attr.Ino, true)
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("stale")); errno != 0 {
		t.Fatal(errno)
	}
	// Reserve the first conflict-copy name, then change the server version before this handle closes.
	conflictName := "through-fs (conflict 2026-12-08 0905).txt"
	createDirect := func(name, data, onConflict, ifMatch string) string {
		t.Helper()
		upload, _, _, e := api.CreateUpload(context.Background(), mount.UploadTarget{Folder: folder.ID, Name: name, OnConflict: onConflict, IfMatch: ifMatch}, int64(len(data)))
		if e != nil {
			t.Fatalf("create server upload %s: %v", name, e)
		}
		_, nodeID, _, e := api.UploadPiece(context.Background(), upload, 0, []byte(data))
		if e != nil {
			t.Fatalf("complete server upload %s: %v", name, e)
		}
		return nodeID
	}
	createDirect(conflictName, "reserved", "fail", "")
	createDirect("through-fs.txt", "server-change", "replace", original.ETag)
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	f.WaitPending(ctx)
	cancel()
	if pending := f.Pending(); len(pending) != 0 {
		t.Fatalf("conflict upload pending: %#v", pending)
	}
	entries, errno := f.Readdir(context.Background(), root)
	if errno != 0 {
		t.Fatal(errno)
	}
	listed := false
	for _, entry := range entries {
		if entry.Name == "through-fs.txt" {
			listed = true
		}
	}
	if !listed {
		t.Fatal("mount listing omitted the committed file")
	}
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var nodeID string
	count := 0
	for _, node := range nodes {
		if node.Name == "through-fs.txt" {
			count++
			nodeID = node.ID
		}
	}
	if count != 1 || nodeID == "" {
		t.Fatalf("server listing has %d target entries, node %q", count, nodeID)
	}
	versions, err := s.store.Versions(context.Background(), accountID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("replace and guarded server change produced %d historical versions, want 2", len(versions))
	}
	copyFound := false
	for _, node := range nodes {
		if node.Name == "through-fs (conflict 2026-12-08 0905) 2.txt" {
			copyFound = true
		}
	}
	if !copyFound {
		t.Fatalf("guarded write did not leave a conflict copy: %#v", nodes)
	}
	for _, node := range nodes {
		switch node.Name {
		case "through-fs.txt":
			if got := fileBody(t, s, key, node.ID); got != "server-change" {
				t.Fatalf("main file = %q", got)
			}
		case "through-fs (conflict 2026-12-08 0905) 2.txt":
			if got := fileBody(t, s, key, node.ID); got != "stale" {
				t.Fatalf("conflict copy = %q", got)
			}
		}
	}
	_, localHandle, errno := f.Create(context.Background(), root, "create-race.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(localHandle, 0, []byte("local")); errno != 0 {
		t.Fatal(errno)
	}
	createDirect("create-race.txt", "server", "fail", "")
	if errno = f.Release(localHandle); errno != 0 {
		t.Fatal(errno)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	f.WaitPending(ctx)
	cancel()
	if pending := f.Pending(); len(pending) != 0 {
		t.Fatalf("create-conflict upload pending: %#v", pending)
	}
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	createCopy := false
	for _, node := range nodes {
		if strings.HasPrefix(node.Name, "create-race (conflict ") {
			createCopy = true
		}
	}
	if !createCopy {
		t.Fatalf("create conflict was not saved as a copy: %#v", nodes)
	}
	var uploads int
	if err := s.store.Read(context.Background(), func(q store.Querier) error {
		return q.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM uploads WHERE account_id = ?", accountID).Scan(&uploads)
	}); err != nil {
		t.Fatal(err)
	}
	if uploads != 0 {
		t.Fatalf("server retained %d unfinished uploads", uploads)
	}
}

func TestRepeatedMountWritesKeepCompletionETag(t *testing.T) {
	s, key, _, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := mustTestClient(t, ts.URL, key)
	api := mount.NewAPI(c)
	f, err := mount.New(api, mount.Options{Folder: folder.ID, CacheDir: filepath.Join(t.TempDir(), "cache"), Identity: "repeat-write-test", SpoolQuiet: -1, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)

	root := f.Root().Ino
	attr, h, errno := f.Create(context.Background(), root, "repeat.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	for i, want := range []string{"first save", "", "third save"} {
		if i > 0 {
			h, errno = f.OpenWrite(context.Background(), attr.Ino, true)
			if errno != 0 {
				t.Fatalf("open save %d: %v", i+1, errno)
			}
		}
		if len(want) > 0 {
			if _, errno = f.Write(h, 0, []byte(want)); errno != 0 {
				t.Fatalf("write save %d: %v", i+1, errno)
			}
		}
		if errno = f.Release(h); errno != 0 {
			t.Fatalf("release save %d: %v", i+1, errno)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		f.WaitPending(ctx)
		cancel()
		if pending := f.Pending(); len(pending) != 0 {
			t.Fatalf("pending after save %d: %#v", i+1, pending)
		}

		nodes, err := api.Children(context.Background(), folder.ID)
		if err != nil {
			t.Fatal(err)
		}
		var node mount.Node
		for _, candidate := range nodes {
			if candidate.Name == "repeat.txt" {
				node = candidate
			}
			if strings.Contains(candidate.Name, "(conflict ") {
				t.Fatalf("save %d created conflict copy: %#v", i+1, candidate)
			}
		}
		if node.ID == "" {
			t.Fatalf("save %d target missing: %#v", i+1, nodes)
		}
		var detail struct {
			ETag string `json:"etag"`
		}
		rec := call(t, s.server, "GET", "/api/v1/nodes/"+node.ID, key, nil)
		wantStatus(t, rec, http.StatusOK)
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		gotETag, err := callHTTPReadCheck(t, f, attr.Ino, want)
		if err != nil {
			t.Fatalf("save %d: %v", i+1, err)
		}
		if gotETag == "" || gotETag != detail.ETag {
			t.Fatalf("save %d mount ETag %q, GET node etag %q", i+1, gotETag, detail.ETag)
		}
	}
}

func callHTTPReadCheck(t *testing.T, f *mount.FS, ino uint64, want string) (string, error) {
	t.Helper()
	h, errno := f.Open(context.Background(), ino)
	if errno != 0 {
		return "", fmt.Errorf("open saved file: %w", errno)
	}
	got, errno := f.Read(context.Background(), ino, h, 0, len(want)+1)
	if errno != 0 {
		return "", fmt.Errorf("read saved file with handle %+v: %w", h, errno)
	}
	if string(got) != want {
		return "", fmt.Errorf("read content %q, want %q", got, want)
	}
	return h.ETag, nil
}

// TestZeroByteReplaceConflictAgainstServer needs no /dev/fuse: it drives the mount tree and the real HTTP handler directly.
func TestZeroByteReplaceConflictAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	f := mountHTTP(t, ts, key, folder.ID, filepath.Join(t.TempDir(), "cache"), "zero-byte", api)
	defer f.Close()
	root := f.Root().Ino
	_, h, errno := f.Create(context.Background(), root, "empty.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	awaitMountWrites(t, f)
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var original mount.Node
	for _, n := range nodes {
		if n.Name == "empty.txt" {
			original = n
		}
	}
	if original.ID == "" {
		t.Fatal("empty file missing")
	}
	_, h, errno = f.CreateFlags(context.Background(), root, "empty.txt", uint32(syscall.O_TRUNC))
	if errno != 0 {
		t.Fatal(errno)
	}
	// O_TRUNC is the zero-byte replace trigger. Change the server's version before close.
	if errno = f.TruncateHandle(h, 0); errno != 0 {
		t.Fatal(errno)
	}
	up, _, _, err := api.CreateUpload(context.Background(), mount.UploadTarget{Folder: folder.ID, Name: "empty.txt", OnConflict: "replace", IfMatch: original.ETag}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = api.UploadPiece(context.Background(), up, 0, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	awaitMountWrites(t, f)
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mainCount, copyCount int
	for _, n := range nodes {
		if n.Name == "empty.txt" {
			mainCount++
			if got := fileBody(t, s, key, n.ID); got != "x" {
				t.Fatalf("main content %q", got)
			}
		}
		if strings.HasPrefix(n.Name, "empty (conflict ") {
			copyCount++
			if got := fileBody(t, s, key, n.ID); got != "" {
				t.Fatalf("conflict content %q", got)
			}
		}
	}
	if mainCount != 1 || copyCount != 1 {
		t.Fatalf("main/copy counts %d/%d: %#v", mainCount, copyCount, nodes)
	}
	assertNoMountUploads(t, s, accountID)
}

func TestMountRecoversSpoolAfterRestartAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	cache := filepath.Join(t.TempDir(), "cache")
	first := mountHTTP(t, ts, key, folder.ID, cache, "restart-account", nil)
	_, h, errno := first.Create(context.Background(), first.Root().Ino, "restart.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = first.Write(h, 0, []byte("durable")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = first.Fsync(h); errno != 0 {
		t.Fatal(errno)
	}
	first.Close()
	second := mountHTTP(t, ts, key, folder.ID, cache, "restart-account", nil)
	defer second.Close()
	awaitMountWrites(t, second)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, node := range nodes {
		if strings.HasPrefix(node.Name, "restart (conflict ") {
			found = true
			if got := fileBody(t, s, key, node.ID); got != "durable" {
				t.Fatalf("recovered conflict content %q, want durable", got)
			}
		}
	}
	if !found {
		t.Fatalf("recovered open spool was not saved as a conflict copy: %#v", nodes)
	}
	assertNoMountUploads(t, s, accountID)
}

// TestMountResumesPartialUploadAfterRestartAgainstServer needs no /dev/fuse.
func TestMountResumesPartialUploadAfterRestartAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t, func(c *config.Config) { c.Upload.MaxChunkSize = 1 << 20 })
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	cache := filepath.Join(t.TempDir(), "cache")
	wrapped := &loseFirstPieceReplyAPI{API: mount.NewAPI(mustTestClient(t, ts.URL, key))}
	f := mountHTTP(t, ts, key, folder.ID, cache, "partial-restart", wrapped)
	_, h, errno := f.Create(context.Background(), f.Root().Ino, "partial.bin")
	if errno != 0 {
		t.Fatal(errno)
	}
	data := strings.Repeat("p", (1<<20)+17)
	if _, errno = f.Write(h, 0, []byte(data)); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		p := f.Pending()
		if len(p) == 1 && p[0].State == "transient" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p := f.Pending(); len(p) != 1 || p[0].State != "transient" {
		t.Fatalf("partial upload state: %#v", p)
	}
	assertUploadsBoundedBySpoolRecords(t, s, accountID, cache, "partial-restart")
	f.Close()
	second := mountHTTP(t, ts, key, folder.ID, cache, "partial-restart", nil)
	defer second.Close()
	awaitMountWrites(t, second)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == "partial.bin" {
			if got := fileBody(t, s, key, n.ID); got != data {
				t.Fatalf("resumed bytes length=%d, want %d", len(got), len(data))
			}
			assertNoMountUploads(t, s, accountID)
			return
		}
	}
	t.Fatalf("resumed file missing: %#v", nodes)
}

func TestMountLostFinalPatchReplyRecoversWithoutConflictCopy(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "replace"}[replace], func(t *testing.T) {
			s, key, accountID, folder := uploadSetup(t)
			ts := httptest.NewServer(s.Handler())
			t.Cleanup(ts.Close)
			api := mount.NewAPI(mustTestClient(t, ts.URL, key))
			cache := filepath.Join(t.TempDir(), "cache")
			if replace {
				seed := mountHTTP(t, ts, key, folder.ID, filepath.Join(t.TempDir(), "seed"), "lost-seed", nil)
				_, h, errno := seed.Create(context.Background(), seed.Root().Ino, "lost.txt")
				if errno != 0 {
					t.Fatal(errno)
				}
				if _, errno = seed.Write(h, 0, []byte("before")); errno != 0 {
					t.Fatal(errno)
				}
				if errno = seed.Release(h); errno != 0 {
					t.Fatal(errno)
				}
				awaitMountWrites(t, seed)
				seed.Close()
			}
			wrapped := &loseFinalReplyAPI{API: api}
			f := mountHTTP(t, ts, key, folder.ID, cache, "lost-reply", wrapped)
			var h uint64
			if replace {
				attr, errno := f.Lookup(context.Background(), f.Root().Ino, "lost.txt")
				if errno != 0 {
					t.Fatal(errno)
				}
				h, errno = f.OpenWrite(context.Background(), attr.Ino, true)
				if errno != 0 {
					t.Fatal(errno)
				}
			} else {
				_, h, _ = f.Create(context.Background(), f.Root().Ino, "lost.txt")
			}
			want := "new bytes"
			if _, errno := f.Write(h, 0, []byte(want)); errno != 0 {
				t.Fatal(errno)
			}
			if errno := f.Release(h); errno != 0 {
				t.Fatal(errno)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				p := f.Pending()
				if len(p) == 1 && p[0].State == "transient" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if p := f.Pending(); len(p) != 1 || p[0].State != "transient" {
				t.Fatalf("lost reply did not persist: %#v", p)
			}
			f.Close()
			f = mountHTTP(t, ts, key, folder.ID, cache, "lost-reply", nil)
			defer f.Close()
			awaitMountWrites(t, f)
			nodes, err := api.Children(context.Background(), folder.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(nodes) != 1 || nodes[0].Name != "lost.txt" {
				t.Fatalf("lost reply produced copies: %#v", nodes)
			}
			if got := fileBody(t, s, key, nodes[0].ID); got != want {
				t.Fatalf("server content %q, want %q", got, want)
			}
			versions, err := s.store.Versions(context.Background(), accountID, nodes[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if replace && len(versions) != 1 {
				t.Fatalf("replace created %d prior versions, want 1", len(versions))
			}
			if !replace && len(versions) != 0 {
				t.Fatalf("new file has %d versions, want none", len(versions))
			}
			assertNoMountUploads(t, s, accountID)
		})
	}
}

func TestMountCloseDuringCommitAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := &commitBarrierAPI{API: mount.NewAPI(mustTestClient(t, ts.URL, key)), entered: make(chan struct{})}
	cache := filepath.Join(t.TempDir(), "cache")
	f := mountHTTP(t, ts, key, folder.ID, cache, "close-account", c)
	_, h, errno := f.Create(context.Background(), f.Root().Ino, "close.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("committed")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	select {
	case <-c.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("server did not commit final PATCH")
	}
	closed := make(chan struct{})
	go func() { f.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not finish after commit response cancellation")
	}
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, node := range nodes {
		if node.Name == "close.txt" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("server has %d close.txt entries: %#v", count, nodes)
	}
	second := mountHTTP(t, ts, key, folder.ID, cache, "close-account", nil)
	defer second.Close()
	awaitMountWrites(t, second)
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if strings.Contains(node.Name, "conflict") {
			t.Fatalf("lost final reply made an unnecessary copy: %#v", nodes)
		}
	}
	if len(nodes) != 1 {
		t.Fatalf("restart produced %d server nodes: %#v", len(nodes), nodes)
	}
	versions, err := s.store.Versions(context.Background(), accountID, nodes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 0 {
		t.Fatalf("lost final reply created %d historical versions, want none", len(versions))
	}
	assertNoMountUploads(t, s, accountID)
}

func TestMountQuotaRefusalKeepsLocalBytesAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	admin := adminKey(t, s)
	wantStatus(t, call(t, s.server, "PATCH", "/api/v1/accounts/"+accountID, admin, map[string]any{"quota_bytes": int64(4)}), 200)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	api := mount.NewAPI(mustTestClient(t, ts.URL, key))
	cache := filepath.Join(t.TempDir(), "cache")
	f := mountHTTP(t, ts, key, folder.ID, cache, "quota-account", api)
	_, h, errno := f.Create(context.Background(), f.Root().Ino, "quota-local.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(h, 0, []byte("four")); errno != 0 {
		t.Fatal(errno)
	}
	upload, _, _, err := api.CreateUpload(context.Background(), mount.UploadTarget{Folder: folder.ID, Name: "quota-fill.txt", OnConflict: "fail"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = api.UploadPiece(context.Background(), upload, 0, []byte("full")); err != nil {
		t.Fatal(err)
	}
	if errno = f.Release(h); errno != 0 {
		t.Fatal(errno)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		p := f.Pending()
		if len(p) == 1 && p[0].State == "quota" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pending := f.Pending()
	if len(pending) != 1 || pending[0].State != "quota" {
		t.Fatalf("quota spool state: %#v", pending)
	}
	dataFiles, err := filepath.Glob(filepath.Join(cache, "spool", "*", "*.data"))
	if err != nil || len(dataFiles) != 1 {
		t.Fatalf("spool files=%v err=%v", dataFiles, err)
	}
	b, err := os.ReadFile(dataFiles[0])
	if err != nil || string(b) != "four" {
		t.Fatalf("local bytes after quota refusal = %q, err %v", b, err)
	}
	f.Close()
	second := mountHTTP(t, ts, key, folder.ID, cache, "quota-account", nil)
	defer second.Close()
	_, h2, errno := second.Create(context.Background(), second.Root().Ino, "over-quota.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = second.Write(h2, 0, []byte("x")); errno != syscall.EDQUOT {
		t.Fatalf("over-quota write errno=%v", errno)
	}
	assertNoMountUploads(t, s, accountID)
}

func mustTestClient(t *testing.T, baseURL, key string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{BaseURL: baseURL, Credential: key})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func assertNoMountUploads(t *testing.T, s *integrationServer, accountID string) {
	t.Helper()
	var uploads int
	if err := s.store.Read(context.Background(), func(q store.Querier) error {
		return q.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM uploads WHERE account_id = ?", accountID).Scan(&uploads)
	}); err != nil {
		t.Fatal(err)
	}
	if uploads != 0 {
		t.Fatalf("server retained %d unfinished uploads", uploads)
	}
}

func assertUploadsBoundedBySpoolRecords(t *testing.T, s *integrationServer, accountID, cache, identity string) {
	t.Helper()
	var uploads int
	if err := s.store.Read(context.Background(), func(q store.Querier) error {
		return q.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM uploads WHERE account_id = ?", accountID).Scan(&uploads)
	}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(identity))
	files, err := filepath.Glob(filepath.Join(cache, "spool", hex.EncodeToString(sum[:])[:16], "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if uploads > len(files) {
		t.Fatalf("server has %d open uploads for %d pending spool records", uploads, len(files))
	}
}
