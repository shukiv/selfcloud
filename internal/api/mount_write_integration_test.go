// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/store"
)

type commitBarrierAPI struct {
	mount.API
	entered chan struct{}
	once    sync.Once
}

func (a *commitBarrierAPI) UploadPiece(ctx context.Context, uploadID string, off int64, r io.Reader, n int64) (int64, string, error) {
	next, node, err := a.API.UploadPiece(ctx, uploadID, off, r, n)
	if err == nil && node != "" {
		a.once.Do(func() { close(a.entered) })
		<-ctx.Done()
	}
	return next, node, err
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
		upload, e := api.CreateUpload(context.Background(), mount.UploadTarget{Folder: folder.ID, Name: name, OnConflict: onConflict, IfMatch: ifMatch}, int64(len(data)))
		if e != nil {
			t.Fatalf("create server upload %s: %v", name, e)
		}
		_, nodeID, e := api.UploadPiece(context.Background(), upload, 0, bytes.NewReader([]byte(data)), int64(len(data)))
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
		}
	}
	if !found {
		t.Fatalf("recovered open spool was not saved as a conflict copy: %#v", nodes)
	}
	assertNoMountUploads(t, s, accountID)
}

func TestMountCloseDuringCommitAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := &commitBarrierAPI{API: mount.NewAPI(mustTestClient(t, ts.URL, key)), entered: make(chan struct{})}
	f := mountHTTP(t, ts, key, folder.ID, filepath.Join(t.TempDir(), "cache"), "close-account", c)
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
	assertNoMountUploads(t, s, accountID)
}

func TestMountQuotaRefusalKeepsLocalBytesAgainstServer(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	admin := adminKey(t, s)
	wantStatus(t, call(t, s, "PATCH", "/api/v1/accounts/"+accountID, admin, map[string]any{"quota_bytes": int64(4)}), 200)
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
	upload, err := api.CreateUpload(context.Background(), mount.UploadTarget{Folder: folder.ID, Name: "quota-fill.txt", OnConflict: "fail"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = api.UploadPiece(context.Background(), upload, 0, bytes.NewReader([]byte("full")), 4); err != nil {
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

func assertNoMountUploads(t *testing.T, s *Server, accountID string) {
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
