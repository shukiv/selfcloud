// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
)

func TestMountIdentityRequiresServerIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"user":{"id":"usr_mount_test"}}`))
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := mountIdentity(&conn.Conn{Client: c})
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("identity=%q err=%v", got, err)
	}
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer failed.Close()
	c, err = client.New(client.Options{BaseURL: failed.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got, err = mountIdentity(&conn.Conn{Client: c}); err == nil || got != "" || !strings.Contains(err.Error(), "did not identify") {
		t.Fatalf("failed identity=%q err=%v", got, err)
	}
}

func TestReadOnlyMountSkipsIdentityLookup(t *testing.T) {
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
	got, err := mountIdentityFor(&conn.Conn{Client: c}, true)
	if err != nil || got != "" {
		t.Fatalf("read-only identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
		t.Fatal("read-only mount performed identity lookup")
	default:
	}
	got, err = mountIdentityFor(&conn.Conn{Client: c}, false)
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("writable identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
	default:
		t.Fatal("writable mount skipped identity lookup")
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
