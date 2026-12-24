// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/id"
)

func TestMountChecksFolderBeforeMounting(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			folder := id.New("fld")
			wantPath := "/api/v1/folders/" + folder + "/children"
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != wantPath || r.URL.Query().Get("limit") != "1" {
					t.Errorf("request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()
			setMountCommandEnv(t, srv.URL)
			var mounted bool
			oldMountFUSE := mountFUSE
			mountFUSE = func(*climount.FS, string) (*climount.Server, error) {
				mounted = true
				return nil, errors.New("unexpected mount")
			}
			t.Cleanup(func() { mountFUSE = oldMountFUSE })
			dir := t.TempDir()
			var stderr bytes.Buffer
			code := mountCommand([]string{"--folder", folder, "--read-only", "--cache", filepath.Join(t.TempDir(), "cache"), dir}, &bytes.Buffer{}, &stderr)
			wantCode := 4
			want := "selfcloud: folder " + folder + " does not exist or is not shared with you\n"
			if status == http.StatusForbidden {
				wantCode = 3
			}
			if status == http.StatusServiceUnavailable {
				wantCode = 1
				want = "selfcloud: cannot check folder " + folder + ":"
			}
			if code != wantCode || !strings.HasPrefix(stderr.String(), want) || mounted {
				t.Fatalf("exit=%d stderr=%q mounted=%v", code, stderr.String(), mounted)
			}
			if status != http.StatusServiceUnavailable && calls != 1 {
				t.Fatalf("server calls=%d, want 1", calls)
			}
		})
	}

	t.Run("200", func(t *testing.T) {
		folder := id.New("fld")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/whoami" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if r.URL.Path != "/api/v1/folders/"+folder+"/children" || r.URL.Query().Get("limit") != "1" {
				t.Errorf("request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		setMountCommandEnv(t, srv.URL)
		mounted := false
		oldMountFUSE := mountFUSE
		mountFUSE = func(*climount.FS, string) (*climount.Server, error) {
			mounted = true
			return nil, errors.New("mount reached")
		}
		t.Cleanup(func() { mountFUSE = oldMountFUSE })
		var stderr bytes.Buffer
		code := mountCommand([]string{"--folder", folder, "--read-only", "--cache", filepath.Join(t.TempDir(), "cache"), t.TempDir()}, &bytes.Buffer{}, &stderr)
		if code != 1 || !mounted || !strings.Contains(stderr.String(), "mount reached") {
			t.Fatalf("exit=%d stderr=%q mounted=%v", code, stderr.String(), mounted)
		}
	})
}

func TestMountFeatureCheckUsesExitCodes(t *testing.T) {
	t.Run("401 is refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/info" {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		setMountCommandEnv(t, srv.URL)
		var stderr bytes.Buffer
		code := mountCommand([]string{t.TempDir()}, &bytes.Buffer{}, &stderr)
		if code != 3 || !strings.Contains(stderr.String(), "selfcloud: cannot check server mount features:") {
			t.Fatalf("exit=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("429 is failed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/info" {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()
		setMountCommandEnv(t, srv.URL)
		var stderr bytes.Buffer
		code := mountCommand([]string{t.TempDir()}, &bytes.Buffer{}, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "selfcloud: cannot check server mount features:") {
			t.Fatalf("exit=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("unreachable server is failed", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		serverURL := srv.URL
		srv.Close()
		setMountCommandEnv(t, serverURL)
		var stderr bytes.Buffer
		code := mountCommand([]string{t.TempDir()}, &bytes.Buffer{}, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "selfcloud: cannot check server mount features:") {
			t.Fatalf("exit=%d stderr=%q", code, stderr.String())
		}
	})
}

func TestMountRejectsMalformedFolderBeforeConnecting(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer srv.Close()
	setMountCommandEnv(t, srv.URL)
	var stderr bytes.Buffer
	code := mountCommand([]string{"--folder", "abc", t.TempDir()}, &bytes.Buffer{}, &stderr)
	if code != 2 || stderr.String() != "selfcloud: a folder is named by its fld_ id\n" || requests != 0 {
		t.Fatalf("exit=%d stderr=%q requests=%d", code, stderr.String(), requests)
	}
}

func setMountCommandEnv(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("SELFCLOUD_URL", serverURL)
	t.Setenv("SELFCLOUD_TOKEN", "scd_mount_test_token")
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
}

func TestReadOnlyMountResolvesIdentity(t *testing.T) {
	calls := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			calls <- struct{}{}
			_, _ = w.Write([]byte(`{"user":{"id":"usr_mount_test"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	cn := &conn.Conn{Client: c}
	got, err := mountIdentityFor(cn, true)
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("read-only identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
	default:
		t.Fatal("read-only mount skipped identity lookup")
	}
	got, err = mountIdentityFor(cn, false)
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("writable identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
	default:
		t.Fatal("writable mount skipped identity lookup")
	}
}

func TestMountIdentityFailureExitsWithoutMounting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/info":
			_, _ = w.Write([]byte(`{"features":["upload_node_etag"]}`))
		case "/api/v1/whoami":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setMountCommandEnv(t, server.URL)
	mounted := false
	oldMountFUSE := mountFUSE
	mountFUSE = func(*climount.FS, string) (*climount.Server, error) {
		mounted = true
		return nil, errors.New("unexpected mount")
	}
	t.Cleanup(func() { mountFUSE = oldMountFUSE })
	var stderr bytes.Buffer
	code := mountCommand([]string{"--cache", filepath.Join(t.TempDir(), "cache"), t.TempDir()}, &bytes.Buffer{}, &stderr)
	if code != 1 || mounted || !strings.Contains(stderr.String(), "selfcloud: cannot identify the account for the write spool:") {
		t.Fatalf("exit=%d stderr=%q mounted=%v", code, stderr.String(), mounted)
	}
}

func TestReadOnlyIdentityFailureDisablesBlockCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/info":
			_, _ = w.Write([]byte(`{"features":["upload_node_etag"]}`))
		case "/api/v1/whoami":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setMountCommandEnv(t, server.URL)
	cache := filepath.Join(t.TempDir(), "cache")
	oldMountFUSE := mountFUSE
	cacheAbsentAtMount := false
	mountFUSE = func(*climount.FS, string) (*climount.Server, error) {
		_, err := os.Stat(filepath.Join(cache, "blocks"))
		cacheAbsentAtMount = os.IsNotExist(err)
		return nil, errors.New("mount reached")
	}
	t.Cleanup(func() { mountFUSE = oldMountFUSE })
	var stderr bytes.Buffer
	code := mountCommand([]string{"--read-only", "--cache", cache, t.TempDir()}, &bytes.Buffer{}, &stderr)
	if code != 1 || !cacheAbsentAtMount || !strings.Contains(stderr.String(), "selfcloud: cannot identify the account; the mount keeps no block cache\n") {
		t.Fatalf("exit=%d cacheAbsent=%v stderr=%q", code, cacheAbsentAtMount, stderr.String())
	}
}

func TestMountReadOnlyRequiresUploadETagFeature(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		status   int
		wantRO   bool
		wantLine string
		wantErr  bool
	}{
		{name: "feature present", body: `{"features":["upload_node_etag"]}`},
		{name: "feature absent", body: `{"features":[]}`, wantRO: true, wantLine: "selfcloud: this server is too old for saving through the mount; mounted read-only\n"},
		{name: "info error", status: http.StatusBadRequest, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/api/v1/info" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c, err := client.New(client.Options{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			got, err := mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
			if (err != nil) != tc.wantErr || got != tc.wantRO || stderr.String() != tc.wantLine {
				t.Fatalf("readOnly=%v err=%v stderr=%q", got, err, stderr.String())
			}
			if calls != 1 {
				t.Fatalf("info calls %d; want 1", calls)
			}
		})
	}
	var stderr bytes.Buffer
	got, err := mountReadOnlyFor(nil, true, &stderr)
	if err != nil || !got || stderr.Len() != 0 {
		t.Fatalf("explicit read-only got=%v err=%v stderr=%q", got, err, stderr.String())
	}
}

func TestMountCapabilityGateAgainstRealHandler(t *testing.T) {
	_, real := newRealServer(t)
	infoCalls := 0
	stripFeature := false
	wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/info" {
			infoCalls++
		}
		rec := httptest.NewRecorder()
		real.Handler().ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if stripFeature && r.URL.Path == "/api/v1/info" && rec.Code == http.StatusOK {
			var info map[string]json.RawMessage
			if err := json.Unmarshal(body, &info); err != nil {
				t.Errorf("decode real server info: %v", err)
				return
			}
			var features []string
			if err := json.Unmarshal(info["features"], &features); err != nil {
				t.Errorf("decode real server feature list: %v", err)
				return
			}
			filtered := features[:0]
			for _, feature := range features {
				if feature != "upload_node_etag" {
					filtered = append(filtered, feature)
				}
			}
			info["features"], _ = json.Marshal(filtered)
			body, _ = json.Marshal(info)
			rec.Header().Del("Content-Length")
		}
		for key, values := range rec.Header() {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	}))
	defer wrapped.Close()

	c, err := client.New(client.Options{BaseURL: wrapped.URL})
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	readOnly, err := mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
	if err != nil || readOnly || stderr.Len() != 0 {
		t.Fatalf("real server readOnly=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 1 {
		t.Fatalf("real server info calls %d, want 1", infoCalls)
	}

	stripFeature = true
	stderr.Reset()
	readOnly, err = mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
	const wantLine = "selfcloud: this server is too old for saving through the mount; mounted read-only\n"
	if err != nil || !readOnly || stderr.String() != wantLine {
		t.Fatalf("stripped-feature readOnly=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 2 {
		t.Fatalf("wrapped server info calls %d, want 2", infoCalls)
	}

	stderr.Reset()
	readOnly, err = mountReadOnlyFor(&conn.Conn{Client: c}, true, &stderr)
	if err != nil || !readOnly || stderr.Len() != 0 {
		t.Fatalf("explicit read-only got=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 2 {
		t.Fatalf("--read-only made info call; total calls %d, want 2", infoCalls)
	}
}

func TestCheckMountpoint(t *testing.T) {
	root := t.TempDir()
	if err := checkMountpoint(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing mount point accepted")
	}
	if err := checkMountpoint(root); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(file); err == nil {
		t.Fatal("file mount point accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "entry"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(root); err == nil {
		t.Fatal("non-empty mount point accepted")
	}
	old := mountStat
	mountStat = func(string) (os.FileInfo, error) { return nil, syscall.ENOTCONN }
	t.Cleanup(func() { mountStat = old })
	err := checkMountpoint(root)
	if err == nil || !strings.Contains(err.Error(), "mount left by a process that ended") || !strings.Contains(err.Error(), "`fusermount -u "+root+"` first") {
		t.Fatalf("stale mount error = %v", err)
	}
}

func TestParseMountSize(t *testing.T) {
	for in, want := range map[string]int64{"4M": 4 << 20, "3G": 3 << 30, "10GB": 10 << 30, "1T": 1 << 40, "10GiB": 10 << 30} {
		got, err := parseMountSize(in)
		if err != nil || got != want {
			t.Errorf("parseMountSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1G", "nope", "10e9", "1M"} {
		if _, err := parseMountSize(in); err == nil {
			t.Errorf("parseMountSize(%q) succeeded", in)
		}
	}
}

func TestParseMountSpoolMax(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "64M": 64 << 20, "1GiB": 1 << 30} {
		got, err := parseMountSpoolMax(in)
		if err != nil || got != want {
			t.Errorf("parseMountSpoolMax(%q)=%d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"-1G", "nope", "1e9"} {
		if _, err := parseMountSpoolMax(in); err == nil {
			t.Errorf("parseMountSpoolMax(%q) succeeded", in)
		}
	}
}

// TestMountStartupCleansServerMessage: the server's error message reaches stderr with control characters replaced.
func TestMountStartupCleansServerMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"down","message":"bad \u001b[31mred\u0007"}}`))
	}))
	defer srv.Close()
	setMountCommandEnv(t, srv.URL)
	var stderr bytes.Buffer
	mountCommand([]string{t.TempDir()}, &bytes.Buffer{}, &stderr)
	got := stderr.String()
	if strings.ContainsAny(got, "\x1b\x07") || !strings.Contains(got, "bad ") {
		t.Fatalf("stderr %q", got)
	}
}

// TestPendingLineCleansPath: a pending path built from server names prints without control characters.
func TestPendingLineCleansPath(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		got := pendingLine(climount.PendingWrite{Path: "/a\x1b[2Jb\x07", Size: 2, Sent: 1, RetryBlocked: blocked})
		if strings.ContainsAny(got, "\x1b\x07") || !strings.Contains(got, "/a ") {
			t.Errorf("blocked=%v line %q", blocked, got)
		}
	}
}
