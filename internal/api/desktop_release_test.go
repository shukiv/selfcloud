// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/release"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

// desktopDir writes a signed desktop release into a new directory and returns the directory, its sums and its
// signature. The server hosts only these two files, never the packages.
func desktopDir(t *testing.T, k releasetest.Key, version string) (dir string, sums, sig []byte) {
	t.Helper()
	dir = t.TempDir()
	var b strings.Builder
	fmt.Fprintf(&b, "# selfcloud desktop release %s commit %s\n", version, releasetest.Commit)
	for _, name := range release.DesktopNames(version) {
		fmt.Fprintf(&b, "%s  %s\n", releasetest.Hash([]byte(name)), name)
	}
	sums = []byte(b.String())
	sig = releasetest.Sign(t, k.Signer, sums, releasetest.Options{Namespace: release.DesktopNamespace})
	for name, data := range map[string][]byte{"SHA256SUMS": sums, "SHA256SUMS.sig": sig} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, sums, sig
}

func TestDesktopReleaseServesTheSet(t *testing.T) {
	dir, sums, sig := desktopDir(t, releasetest.NewKey(t), "1.2.3")
	s := newTestServer(t, func(c *config.Config) { c.Desktop.Dir = dir })

	for path, want := range map[string][]byte{
		"/desktop/SHA256SUMS":     sums,
		"/desktop/SHA256SUMS.sig": sig,
	} {
		rec := cliGet(t, s, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d: %s", path, rec.Code, rec.Body)
			continue
		}
		if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Errorf("GET %s served %q, want the release's file as it is", path, rec.Body.Bytes())
		}
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("GET %s Content-Type = %q", path, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q", path, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q", path, got)
		}
	}
	for path, want := range map[string][]byte{
		"/desktop/SHA256SUMS":     sums,
		"/desktop/SHA256SUMS.sig": sig,
	} {
		head := cliGet(t, s, http.MethodHead, path)
		if head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Errorf("HEAD %s = %d with %d body bytes", path, head.Code, head.Body.Len())
		}
		if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(want)) {
			t.Errorf("HEAD %s Content-Length = %q, want %d", path, got, len(want))
		}
	}
}

func TestDesktopReleaseUnavailable(t *testing.T) {
	cases := map[string]struct {
		dir func(t *testing.T) string
	}{
		"no desktop.dir": {func(t *testing.T) string { return "" }},
		"only SHA256SUMS": {func(t *testing.T) string {
			dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		"only the signature": {func(t *testing.T) string {
			dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		"an empty signature": {func(t *testing.T) string {
			dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.sig"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		"bad sums": {func(t *testing.T) string {
			dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte("# nope\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
		"a symlinked file": {func(t *testing.T) string {
			dir, sums, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
			target := filepath.Join(t.TempDir(), "sums")
			if err := os.WriteFile(target, sums, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "SHA256SUMS")); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := c.dir(t)
			s := newTestServer(t, func(cfg *config.Config) { cfg.Desktop.Dir = dir })
			for _, path := range []string{"/desktop/SHA256SUMS", "/desktop/SHA256SUMS.sig"} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					rec := cliGet(t, s, method, path)
					if rec.Code != http.StatusNotFound {
						t.Errorf("%s %s = %d, want 404", method, path, rec.Code)
						continue
					}
					if method != http.MethodGet {
						continue
					}
					e := decodeError(t, rec)
					if e.Code != apierr.NotFound {
						t.Errorf("%s error code = %s, want not_found", path, e.Code)
					}
					if !strings.Contains(e.Message, "no desktop release") {
						t.Errorf("%s message = %q, want the no-release answer", path, e.Message)
					}
				}
			}
		})
	}
}

func TestDesktopPathsAreNotFound(t *testing.T) {
	dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
	s := newTestServer(t, func(c *config.Config) { c.Desktop.Dir = dir })
	for _, path := range []string{
		"/desktop",
		"/desktop/",
		"/desktop/x",
		"/desktop/../cli/SHA256SUMS",
		"/desktop/%2e%2e/x",
	} {
		rec := cliGet(t, s, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
			continue
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Errorf("GET %s redirected to %q", path, loc)
		}
		if e := decodeError(t, rec); e.Code != apierr.NotFound {
			t.Errorf("GET %s error code = %s, want not_found", path, e.Code)
		}
	}
}

func TestDesktopDownloadRateLimit(t *testing.T) {
	dir, _, _ := desktopDir(t, releasetest.NewKey(t), "1.2.3")
	s := newTestServer(t, func(c *config.Config) { c.Desktop.Dir = dir })
	const path = "/desktop/SHA256SUMS"
	for i := 0; i < 30; i++ {
		if rec := cliGet(t, s, http.MethodHead, path); rec.Code != http.StatusOK {
			t.Fatalf("download %d = %d, want 200", i+1, rec.Code)
		}
	}
	rec := cliGet(t, s, http.MethodHead, path)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the 31st download = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("a 429 has no Retry-After")
	}
	if e := decodeError(t, rec); e.Code != apierr.RateLimited {
		t.Errorf("the 31st download error = %s, want rate_limited", e.Code)
	}
}

func TestInfoDesktopDownloadURL(t *testing.T) {
	s := newTestServer(t)
	rec := do(t, s.Handler(), http.MethodGet, "/api/v1/info")
	if strings.Contains(rec.Body.String(), "desktop_download_url") {
		t.Errorf("/api/v1/info names desktop_download_url while it is unset: %s", rec.Body)
	}

	const url = "https://downloads.example.com/desktop"
	set := newTestServer(t, func(c *config.Config) { c.Desktop.DownloadURL = url })
	got := decode[infoResponse](t, do(t, set.Handler(), http.MethodGet, "/api/v1/info"))
	if got.DesktopDownloadURL != url {
		t.Errorf("desktop_download_url = %q, want %q", got.DesktopDownloadURL, url)
	}
}
