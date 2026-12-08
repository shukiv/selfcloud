//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

type fakeFuseServer struct {
	waits    chan struct{}
	unmounts int
	once     sync.Once
}

func (s *fakeFuseServer) Wait() { <-s.waits }
func (s *fakeFuseServer) Unmount() error {
	s.unmounts++
	s.once.Do(func() { close(s.waits) })
	return nil
}

func saveHooks(t *testing.T) {
	t.Helper()
	oldDevice, oldLookup, oldStat, oldRun, oldStart, oldNew := checkFuseDevice, lookupHelper, statMount, runHelper, startFuse, newMountFS
	t.Cleanup(func() {
		checkFuseDevice, lookupHelper, statMount, runHelper, startFuse, newMountFS = oldDevice, oldLookup, oldStat, oldRun, oldStart, oldNew
	})
}
func setupStart(t *testing.T, m config.Mount, start func(*climount.FS, string) (fuseServer, error), opts *climount.Options) (Running, string) {
	t.Helper()
	saveHooks(t)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	path := filepath.Join(t.TempDir(), "mount")
	m.Path = path
	checkFuseDevice = func() error { return nil }
	lookupHelper = func(name string) (string, error) { return "/bin/fusermount3", nil }
	statMount = os.Stat
	runHelper = func(string, ...string) error { return nil }
	startFuse = start
	newMountFS = func(api climount.API, o climount.Options) (*climount.FS, error) {
		*opts = o
		return climount.New(api, o)
	}
	r, err := (Linux{logger: log.New(io.Discard, "", 0)}).Start(context.Background(), m, "https://example.test", "secret")
	if err != nil {
		t.Fatal(err)
	}
	return r, path
}

func TestStartWiresFolderCacheAndLimit(t *testing.T) {
	var opts climount.Options
	server := &fakeFuseServer{waits: make(chan struct{})}
	m := config.Mount{ID: "0123456789ab", What: "folder", FolderID: "fld_01234567890123456789012345", CacheGiB: 3}
	r, path := setupStart(t, m, func(_ *climount.FS, _ string) (fuseServer, error) {
		return server, nil
	}, &opts)
	m.Path = path
	defer r.Stop(context.Background())
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Folder != m.FolderID || opts.CacheDir != filepath.Join(cache, "selfcloud", "desktop", m.ID) || opts.CacheMax != 3<<30 {
		t.Fatalf("options = %+v", opts)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0700 {
		t.Fatalf("mount dir: %v %v", st, err)
	}
	if st, err := os.Stat(opts.CacheDir); err != nil || st.Mode().Perm() != 0700 {
		t.Fatalf("cache dir: %v %v", st, err)
	}
}

func TestStartDriveUsesEmptyFolderAndRejectsNonEmptyPath(t *testing.T) {
	var opts climount.Options
	server := &fakeFuseServer{waits: make(chan struct{})}
	m := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1}
	r, path := setupStart(t, m, func(_ *climount.FS, _ string) (fuseServer, error) {
		return server, nil
	}, &opts)
	m.Path = path
	if opts.Folder != "" {
		t.Fatalf("drive folder = %q", opts.Folder)
	}
	_ = r.Stop(context.Background())
	if err := os.WriteFile(filepath.Join(path, "keep"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Linux{}).Start(context.Background(), m, "https://example.test", "secret"); err == nil {
		t.Fatal("accepted non-empty directory")
	}
}

func TestStartRefusesStaleMountUntilExplicitCleanup(t *testing.T) {
	saveHooks(t)
	temp := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", temp)
	path := filepath.Join(temp, "mount")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	checkFuseDevice = func() error { return nil }
	lookupHelper = func(string) (string, error) { return "fusermount3", nil }
	checks, starts, unmounts := 0, 0, 0
	statMount = func(got string) (os.FileInfo, error) {
		if got == path && checks == 0 {
			checks++
			return nil, syscall.ENOTCONN
		}
		return os.Stat(got)
	}
	runHelper = func(_ string, args ...string) error {
		if len(args) != 2 || args[0] != "-u" || args[1] != path {
			t.Fatalf("helper args %v", args)
		}
		unmounts++
		return nil
	}
	startFuse = func(*climount.FS, string) (fuseServer, error) {
		starts++
		return &fakeFuseServer{waits: make(chan struct{})}, nil
	}
	newMountFS = climount.New
	linux := Linux{}
	mount := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1, Path: path}
	if _, err := linux.Start(context.Background(), mount, "https://example.test", "secret"); !errors.Is(err, ErrStaleMount) {
		t.Fatalf("Start error = %v, want ErrStaleMount", err)
	}
	if unmounts != 0 || starts != 0 {
		t.Fatalf("before explicit cleanup: unmounts=%d starts=%d", unmounts, starts)
	}
	if err := linux.CleanupStale(path); err != nil {
		t.Fatal(err)
	}
	if unmounts != 1 {
		t.Fatalf("explicit cleanup calls = %d, want 1", unmounts)
	}
	statMount = os.Stat
	r, err := linux.Start(context.Background(), mount, "https://example.test", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop(context.Background())
	if starts != 1 {
		t.Fatalf("start calls after cleanup = %d, want 1", starts)
	}
}

func TestStartFuseStaleMountDoesNotUnmountOrRetry(t *testing.T) {
	saveHooks(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	checkFuseDevice = func() error { return nil }
	lookupHelper = func(string) (string, error) { return "fusermount3", nil }
	statMount = os.Stat
	unmounts, starts := 0, 0
	runHelper = func(string, ...string) error { unmounts++; return nil }
	startFuse = func(*climount.FS, string) (fuseServer, error) {
		starts++
		return nil, syscall.ENOTCONN
	}
	newMountFS = climount.New
	_, err := (Linux{}).Start(context.Background(), config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1, Path: filepath.Join(t.TempDir(), "mount")}, "https://example.test", "secret")
	if !errors.Is(err, ErrStaleMount) || unmounts != 0 || starts != 1 {
		t.Fatalf("error=%v unmounts=%d starts=%d", err, unmounts, starts)
	}
}

func TestStopIsIdempotentAndStateDetectsServerExit(t *testing.T) {
	var opts climount.Options
	server := &fakeFuseServer{waits: make(chan struct{})}
	r, _ := setupStart(t, config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1}, func(*climount.FS, string) (fuseServer, error) { return server, nil }, &opts)
	if !r.State().Mounted {
		t.Fatal("expected mounted")
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if server.unmounts != 1 {
		t.Fatalf("unmount calls %d", server.unmounts)
	}
	server2 := &fakeFuseServer{waits: make(chan struct{})}
	r2, _ := setupStart(t, config.Mount{ID: "1123456789ab", What: "drive", CacheGiB: 1}, func(*climount.FS, string) (fuseServer, error) { return server2, nil }, &opts)
	server2.once.Do(func() { close(server2.waits) })
	deadline := time.Now().Add(time.Second)
	for r2.State().Mounted && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if state := r2.State(); state.Mounted || state.Err == "" {
		t.Fatalf("state after external exit = %+v", state)
	}
	_ = r2.Stop(context.Background())
}

func TestLinuxMountReadsHTTPFile(t *testing.T) {
	if os.Getenv("SELFCLOUD_DESKTOP_FUSE_TEST") != "1" {
		t.Skip("set SELFCLOUD_DESKTOP_FUSE_TEST=1 to run the real FUSE mount")
	}
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("/dev/fuse is unavailable")
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		t.Skip("fusermount3 is unavailable")
	}
	folderID, nodeID := "fld_01234567890123456789012345", "nod_01234567890123456789012345"
	const content = "real mount file"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/folders":
			_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"name":"Test","kind":"team","root_node_id":"nod_01234567890123456789012346"}],"next_cursor":""}`, folderID)
		case "/api/v1/shared":
			_, _ = w.Write([]byte(`{"items":[],"next_cursor":""}`))
		case "/api/v1/folders/" + folderID + "/children":
			_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"name":"hello.txt","kind":"file","etag":"\"v1\"","size":%d}],"next_cursor":""}`, nodeID, len(content))
		case "/api/v1/nodes/" + nodeID + "/content":
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(content)-1, len(content)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(content))
		case "/api/v1/changes/start":
			_, _ = w.Write([]byte(`{"cursor":"c0"}`))
		case "/api/v1/changes":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpServer.Close()
	path := filepath.Join(t.TempDir(), "mount")
	run, err := (Linux{}).Start(context.Background(), config.Mount{ID: "0123456789ab", What: "folder", FolderID: folderID, Path: path, CacheGiB: 1}, httpServer.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Stop(context.Background()) }()
	data, err := os.ReadFile(filepath.Join(path, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Fatalf("mounted data %q", data)
	}
}

func TestAvailableReasons(t *testing.T) {
	saveHooks(t)
	checkFuseDevice = func() error { return errors.New("missing") }
	lookupHelper = func(string) (string, error) { return "", errors.New("missing") }
	if ok, reason := (Linux{}).Available(); ok || reason != fuseUnavailable {
		t.Fatalf("device available = %v %q", ok, reason)
	}
	checkFuseDevice = func() error { return nil }
	lookupHelper = func(name string) (string, error) {
		if name == "fusermount" {
			return "/bin/fusermount", nil
		}
		return "", errors.New("missing")
	}
	if ok, reason := (Linux{}).Available(); !ok || reason != "" {
		t.Fatalf("helper available = %v %q", ok, reason)
	}
	lookupHelper = func(string) (string, error) { return "", errors.New("missing") }
	if ok, reason := (Linux{}).Available(); ok || reason != fuseUnavailable {
		t.Fatalf("helper missing = %v %q", ok, reason)
	}
}
