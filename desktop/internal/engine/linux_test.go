//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/internal/cli/client"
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
	oldRename, oldUID := renameMount, currentUID
	t.Cleanup(func() {
		checkFuseDevice, lookupHelper, statMount, runHelper, startFuse, newMountFS = oldDevice, oldLookup, oldStat, oldRun, oldStart, oldNew
		renameMount, currentUID = oldRename, oldUID
	})
}
func setupStart(t *testing.T, m config.Mount, start func(*climount.FS, string) (fuseServer, error), opts *climount.Options, serverURL ...string) (Running, string) {
	t.Helper()
	cacheBase := t.TempDir()
	server := "https://example.test"
	token := "secret"
	if len(serverURL) > 0 {
		server = serverURL[0]
	} else {
		identityServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/whoami" {
				_, _ = w.Write([]byte(`{"user":{"id":"usr_engine_test"}}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer identityServer.Close()
		server = identityServer.URL
	}
	if len(serverURL) > 1 {
		token = serverURL[1]
	}
	return setupStartWithContext(t, context.Background(), m, start, opts, cacheBase, server, token)
}

func setupStartWithContext(t *testing.T, ctx context.Context, m config.Mount, start func(*climount.FS, string) (fuseServer, error), opts *climount.Options, cacheBase, server, token string) (Running, string) {
	t.Helper()
	saveHooks(t)
	t.Setenv("XDG_CACHE_HOME", cacheBase)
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
	r, err := (Linux{logger: log.New(io.Discard, "", 0)}).Start(ctx, m, server, token)
	if err != nil {
		t.Fatal(err)
	}
	return r, path
}

// noSysInfo is a FileInfo that does not carry the system's stat data.
type noSysInfo struct{ os.FileInfo }

func (noSysInfo) Sys() any { return nil }

// identityServerURL is a server that identifies every token, for tests where the identity is not the point.
func identityServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			_, _ = w.Write([]byte(`{"user":{"id":"usr_engine_test"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestStartIdentityFailureLeavesLegacySpoolReadOnly(t *testing.T) {
	requests := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		requests++
		_, _ = w.Write([]byte(`{}`)) // a definite answer that names no account
	}))
	defer httpServer.Close()
	ctx := context.Background()
	cacheBase := t.TempDir()
	cache := filepath.Join(cacheBase, "selfcloud", "desktop", "0123456789ab")
	cl, err := client.New(client.Options{BaseURL: httpServer.URL, Credential: "token-a"})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := climount.New(climount.NewAPI(cl), climount.Options{CacheDir: cache, Identity: "selfcloud-mount-local", SpoolReserve: 0})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("selfcloud-mount-local"))
	legacyDir := filepath.Join(cache, "spool", hex.EncodeToString(sum[:])[:16])
	legacy.Close()
	const recordID = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(legacyDir, recordID+".json"), []byte(`{"id":"`+recordID+`","folder":"fld_test","parent_route":"/","name":"leftover.txt","size":8,"state":"queued","closed":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, recordID+".data"), []byte("leftover"), 0600); err != nil {
		t.Fatal(err)
	}
	server := &fakeFuseServer{waits: make(chan struct{})}
	start := func(*climount.FS, string) (fuseServer, error) { return server, nil }
	var opts climount.Options
	mount := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1}
	running, _ := setupStartWithContext(t, ctx, mount, start, &opts, cacheBase, httpServer.URL, "token-a")
	defer running.Stop(context.Background())
	if !opts.ReadOnly || opts.Identity != "" || requests == 0 {
		t.Fatalf("options=%+v identity requests=%d", opts, requests)
	}
	if !running.State().ReadOnly {
		t.Fatal("a mount the server did not identify must say it is read-only")
	}
	if _, err := os.Stat(filepath.Join(legacyDir, recordID+".json")); err != nil {
		t.Fatalf("read-only mount changed legacy record: %v", err)
	}
}

func TestStartPassesServerIdentityToWriteSpool(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		id := "usr_a"
		if r.Header.Get("Authorization") == "Bearer token-b" {
			id = "usr_b"
		}
		_, _ = fmt.Fprintf(w, `{"user":{"id":%q}}`, id)
	}))
	defer httpServer.Close()
	var identities []string
	for _, token := range []string{"token-a", "token-b"} {
		server := &fakeFuseServer{waits: make(chan struct{})}
		start := func(*climount.FS, string) (fuseServer, error) { return server, nil }
		var opts climount.Options
		m := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1}
		r, _ := setupStart(t, m, start, &opts, httpServer.URL, token)
		identities = append(identities, opts.Identity)
		cl, err := client.New(client.Options{BaseURL: httpServer.URL, Credential: token})
		if err != nil {
			t.Fatal(err)
		}
		want, err := climount.MountIdentity(cl)
		if err != nil {
			t.Fatal(err)
		}
		if opts.ReadOnly || opts.Identity != want || !strings.Contains(opts.Identity, "user:") {
			t.Fatalf("identity options = %+v", opts)
		}
		_ = r.Stop(context.Background())
	}
	if identities[0] == identities[1] {
		t.Fatalf("desktop mount identities are equal: %q", identities[0])
	}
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

func TestStartMountPathPermissions(t *testing.T) {
	saveHooks(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	server := identityServerURL(t)
	startFuse = func(*climount.FS, string) (fuseServer, error) {
		return &fakeFuseServer{waits: make(chan struct{})}, nil
	}
	existingDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	check := func(t *testing.T, path string, want os.FileMode, wantErr string) {
		t.Helper()
		m := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1, Path: path}
		run, err := (Linux{}).Start(t.Context(), m, server, "secret")
		if err == nil {
			defer run.Stop(context.Background())
			if wantErr != "" {
				t.Errorf("Start succeeded, want %q", wantErr)
			}
		} else if wantErr == "" || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("Start error = %v, want %q", err, wantErr)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("mount directory mode = %#o, want %#o", got, want)
		}
	}

	t.Run("existing", func(t *testing.T) {
		check(t, existingDir(t), 0755, "")
	})
	t.Run("new", func(t *testing.T) {
		check(t, filepath.Join(t.TempDir(), "nested", "mount"), 0700, "")
	})
	t.Run("nonempty", func(t *testing.T) {
		dir := existingDir(t)
		if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		check(t, dir, 0755, "mount directory is not empty")
	})
	t.Run("symlink", func(t *testing.T) {
		dir := existingDir(t)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		check(t, link, 0755, "")
	})
	t.Run("owned by another user", func(t *testing.T) {
		saveHooks(t)
		currentUID = func() int { return os.Getuid() + 1 }
		const wantErr = "mount path is owned by another user"
		t.Run("existing", func(t *testing.T) {
			check(t, existingDir(t), 0755, wantErr)
		})
		t.Run("symlink", func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(existingDir(t), link); err != nil {
				t.Fatal(err)
			}
			check(t, link, 0755, wantErr)
		})
	})
	t.Run("no owner information", func(t *testing.T) {
		saveHooks(t)
		statMount = func(name string) (os.FileInfo, error) {
			st, err := os.Stat(name)
			if err != nil {
				return nil, err
			}
			return noSysInfo{st}, nil
		}
		check(t, existingDir(t), 0755, "mount path is owned by another user")
	})
	t.Run("created during start", func(t *testing.T) {
		saveHooks(t)
		parent := t.TempDir()
		path := filepath.Join(parent, "mount")
		other := existingDir(t)
		statMount = func(name string) (os.FileInfo, error) {
			st, err := os.Stat(name)
			if errors.Is(err, os.ErrNotExist) {
				if err := os.Rename(other, path); err != nil {
					t.Fatal(err)
				}
			}
			return st, err
		}
		check(t, path, 0755, "")
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) != 1 {
			t.Errorf("mount parent contains %v, want only the mount directory: %v", entries, err)
		}
	})
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"EINVAL", syscall.EINVAL},
		{"ENOSYS", syscall.ENOSYS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveHooks(t)
			t.Run("new", func(t *testing.T) {
				renameMount = func(int, string, int, string, uint) error { return tc.err }
				parent := filepath.Join(t.TempDir(), "nested")
				check(t, filepath.Join(parent, "mount"), 0700, "")
				entries, err := os.ReadDir(parent)
				if err != nil || len(entries) != 1 {
					t.Errorf("mount parent contains %v, want only the mount directory: %v", entries, err)
				}
			})
			t.Run("existing", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "mount")
				other := existingDir(t)
				renameMount = func(int, string, int, string, uint) error {
					if err := os.Rename(other, path); err != nil {
						t.Fatal(err)
					}
					return tc.err
				}
				check(t, path, 0755, "")
			})
		})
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
	if _, err := linux.Start(context.Background(), mount, identityServerURL(t), "secret"); !errors.Is(err, ErrStaleMount) {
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
	r, err := linux.Start(context.Background(), mount, identityServerURL(t), "secret")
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
	_, err := (Linux{}).Start(context.Background(), config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1, Path: filepath.Join(t.TempDir(), "mount")}, identityServerURL(t), "secret")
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

// startWith runs Start against a server and a cache base; it returns the error instead of failing the test.
func startWith(t *testing.T, cacheBase, server string, started *int) (Running, error) {
	t.Helper()
	saveHooks(t)
	t.Setenv("XDG_CACHE_HOME", cacheBase)
	checkFuseDevice = func() error { return nil }
	lookupHelper = func(string) (string, error) { return "/bin/fusermount3", nil }
	statMount = os.Stat
	runHelper = func(string, ...string) error { return nil }
	startFuse = func(*climount.FS, string) (fuseServer, error) {
		*started++
		return &fakeFuseServer{waits: make(chan struct{})}, nil
	}
	m := config.Mount{ID: "0123456789ab", What: "drive", CacheGiB: 1, Path: filepath.Join(t.TempDir(), "mount")}
	return (Linux{logger: log.New(io.Discard, "", 0)}).Start(context.Background(), m, server, "token-a")
}

func TestStartWithServerNotAnsweringDoesNotMountReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }},
		{"too many requests", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		}},
		{"proxy 403 without envelope", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }},
		{"proxy 401 without envelope", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }},
		{"unreachable", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := "http://127.0.0.1:1"
			if tc.handler != nil {
				httpServer := httptest.NewServer(tc.handler)
				defer httpServer.Close()
				url = httpServer.URL
			}
			started := 0
			r, err := startWith(t, t.TempDir(), url, &started)
			if err == nil {
				_ = r.Stop(context.Background())
			}
			if !errors.Is(err, ErrServerNotAnswering) || started != 0 {
				t.Fatalf("err=%v mounts started=%d, want ErrServerNotAnswering and no mount", err, started)
			}
		})
	}
}

// The server's own 403 (with its error envelope) is a definite answer: the account is not identified, the mount is
// read-only.
func TestStartWithEnvelope403MountsReadOnly(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"no"}}`))
	}))
	defer httpServer.Close()
	started := 0
	r, err := startWith(t, t.TempDir(), httpServer.URL, &started)
	if err != nil || started != 1 {
		t.Fatalf("err=%v mounts started=%d, want a read-only mount", err, started)
	}
	_ = r.Stop(context.Background())
}

// An offline start fails, and the next start with the server back is writable and counts last session's pending write.
func TestOfflineStartThenOnlineStartKeepsPendingWrite(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" { // nothing else answers, so the spool cannot drain during the check
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"user":{"id":"usr_engine_test"}}`))
	}))
	defer httpServer.Close()
	cacheBase := t.TempDir()
	cache := filepath.Join(cacheBase, "selfcloud", "desktop", "0123456789ab")
	cl, err := client.New(client.Options{BaseURL: httpServer.URL, Credential: "token-a"})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := climount.MountIdentity(cl)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := climount.New(climount.NewAPI(cl), climount.Options{CacheDir: cache, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	spoolDir := filepath.Join(cache, "spool", hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte(identity)); return s[:] }())[:16])
	prev.Close()
	const recordID = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(spoolDir, recordID+".json"), []byte(`{"id":"`+recordID+`","folder":"fld_test","parent_route":"/","name":"left.txt","size":4,"state":"queued","closed":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spoolDir, recordID+".data"), []byte("left"), 0600); err != nil {
		t.Fatal(err)
	}
	started := 0
	if _, err := startWith(t, cacheBase, "http://127.0.0.1:1", &started); !errors.Is(err, ErrServerNotAnswering) || started != 0 {
		t.Fatalf("offline start: err=%v started=%d", err, started)
	}
	r, err := startWith(t, cacheBase, httpServer.URL, &started)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop(context.Background())
	st := r.State()
	if st.ReadOnly || !st.Mounted || st.Pending != 1 {
		t.Fatalf("online start after offline: %+v", st)
	}
}
