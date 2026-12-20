// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/version"
)

func needSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on this machine")
	}
}

func cliGet(t *testing.T, s *Server, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func ownExecutable(t *testing.T) []byte {
	t.Helper()
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInstallScriptRoute(t *testing.T) {
	needSh(t)
	t.Parallel()
	const publicURL = "https://selfcloud.example"
	s := newTestServer(t, func(c *config.Config) {
		c.PublicURL = publicURL
		c.UI.Enabled = false
	})

	rec := cliGet(t, s, http.MethodGet, "/install.sh")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /install.sh = %d: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/x-shellscript; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}
	body := rec.Body.String()

	head := cliGet(t, s, http.MethodHead, "/install.sh")
	if head.Code != http.StatusOK {
		t.Errorf("HEAD /install.sh = %d", head.Code)
	}

	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}

	lines := strings.Split(strings.TrimSpace(body), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != `main "$@"` {
		t.Errorf("last line = %q, want main \"$@\"", last)
	}
	if !strings.Contains(body, shellQuote(publicURL)) {
		t.Errorf("the script does not hold the quoted public_url %q", publicURL)
	}
	if !strings.Contains(body, shellQuote(s.cli.current.archList())) {
		t.Errorf("the script does not hold the quoted arch list %q", s.cli.current.archList())
	}

	hostile := httptest.NewRequest(http.MethodGet, "/install.sh", nil)
	hostile.Host = "evil.example"
	hostile.Header.Set("X-Forwarded-Host", "$(id)")
	other := httptest.NewRecorder()
	s.Handler().ServeHTTP(other, hostile)
	if other.Code != http.StatusOK {
		t.Fatalf("hostile GET /install.sh = %d", other.Code)
	}
	if other.Body.String() != body {
		t.Error("a hostile Host or X-Forwarded-Host changed the script")
	}
}

func TestCLIFilesAreReadAtTheFirstRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if s.cli.loads.Load() != 0 {
		t.Fatal("New read the client files; it must wait for the first request")
	}
	rec := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cli/SHA256SUMS = %d: %s", rec.Code, rec.Body)
	}
	if s.cli.loads.Load() != 1 {
		t.Fatal("the first client request did not read the client files")
	}
}

func TestOffersOwnCLI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos string
		want bool
	}{
		{"linux", true},
		{"darwin", false},
	} {
		if got := offersOwnCLI(tc.goos); got != tc.want {
			t.Errorf("offersOwnCLI(%q) = %v, want %v", tc.goos, got, tc.want)
		}
	}
}

func TestShellQuote(t *testing.T) {
	needSh(t)
	t.Parallel()
	for _, in := range []string{
		"plain",
		"has a space",
		"it's",
		"$(id)",
		"`id`",
		"line one\nline two",
		"quote 'and' $(id) `cmd`\n",
	} {
		cmd := exec.Command("sh", "-c", "printf %s "+shellQuote(in))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%q: %v\n%s", in, err, out)
			continue
		}
		if string(out) != in {
			t.Errorf("%q quoted as %s printed %q", in, shellQuote(in), out)
		}
	}
}

func TestCLIOwnBinary(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
	s := newTestServer(t)
	exe := ownExecutable(t)
	name := "selfcloud_linux_" + runtime.GOARCH
	sum := sha256.Sum256(exe)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`

	rec := cliGet(t, s, http.MethodGet, "/cli/"+name)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cli/%s = %d: %s", name, rec.Code, rec.Body)
	}
	if !bytes.Equal(rec.Body.Bytes(), exe) {
		t.Errorf("the binary route did not serve the test executable (%d bytes, want %d)", rec.Body.Len(), len(exe))
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="selfcloud"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("X-Selfcloud-Version"); got != version.Version {
		t.Errorf("X-Selfcloud-Version = %q, want %q", got, version.Version)
	}
	if got := rec.Header().Get("ETag"); got != etag {
		t.Errorf("ETag = %q, want %q", got, etag)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}

	ranged := httptest.NewRequest(http.MethodGet, "/cli/"+name, nil)
	ranged.Header.Set("Range", "bytes=10-19")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ranged)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("Range = %d, want 206", rr.Code)
	}
	if !bytes.Equal(rr.Body.Bytes(), exe[10:20]) {
		t.Errorf("Range body = %q, want %q", rr.Body.Bytes(), exe[10:20])
	}

	head := cliGet(t, s, http.MethodHead, "/cli/"+name)
	if head.Code != http.StatusOK {
		t.Errorf("HEAD = %d", head.Code)
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD body = %d bytes, want none", head.Body.Len())
	}
	if got := head.Header().Get("Content-Length"); got != fmt.Sprint(len(exe)) {
		t.Errorf("HEAD Content-Length = %q, want %d", got, len(exe))
	}
}

func TestCLISHA256SUMS(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
	s := newTestServer(t)
	exe := ownExecutable(t)
	sum := sha256.Sum256(exe)

	rec := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cli/SHA256SUMS = %d: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	want := fmt.Sprintf("%s  selfcloud_linux_%s", hex.EncodeToString(sum[:]), runtime.GOARCH)
	if !strings.Contains(rec.Body.String(), want+"\n") {
		t.Errorf("SHA256SUMS = %q, want a line %q", rec.Body.String(), want)
	}
}

func TestCLINotFoundPaths(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "cli")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "selfcloud_linux_386"), []byte("not offered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "selfcloud_linux_amd64"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })

	for _, path := range []string{
		"/cli/selfcloud_linux_mips",
		"/cli/selfcloud_darwin_arm64",
		"/cli/",
		"/cli/../config.yml",
		"/cli/../selfcloud_linux_amd64",
		"/cli/%2e%2e/x",
		"/cli/%2e%2e/selfcloud_linux_amd64",
		"/cli/sub/selfcloud_linux_arm64",
		"/cli/selfcloud_linux_386",
	} {
		rec := cliGet(t, s, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (%s)", path, rec.Code, rec.Body)
			continue
		}
		if e := decodeError(t, rec); e.Code != apierr.NotFound {
			t.Errorf("GET %s error code = %s, want not_found", path, e.Code)
		}
	}
}

func TestCLIDirOtherArch(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
	other := "arm64"
	if runtime.GOARCH == "arm64" {
		other = "amd64"
	}
	dir := t.TempDir()
	fake := []byte("a fake client binary")
	otherName := "selfcloud_linux_" + other
	if err := os.WriteFile(filepath.Join(dir, otherName), fake, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "selfcloud_linux_"+runtime.GOARCH), []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })

	rec := cliGet(t, s, http.MethodGet, "/cli/"+otherName)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), fake) {
		t.Fatalf("GET /cli/%s = %d %q, want the dir file", otherName, rec.Code, rec.Body)
	}
	if got := rec.Header().Get("X-Selfcloud-Version"); got != "" {
		t.Errorf("a dir binary carries X-Selfcloud-Version %q", got)
	}

	exe := ownExecutable(t)
	ownSum := sha256.Sum256(exe)
	own := cliGet(t, s, http.MethodHead, "/cli/selfcloud_linux_"+runtime.GOARCH)
	if got := own.Header().Get("Content-Length"); got != fmt.Sprint(len(exe)) {
		t.Errorf("a dir file for the server's own arch changed the length to %q, want %d", got, len(exe))
	}
	if got := own.Header().Get("ETag"); got != `"`+hex.EncodeToString(ownSum[:])+`"` {
		t.Errorf("a dir file for the server's own arch changed the ETag to %q", got)
	}

	sums := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS").Body.String()
	sum := sha256.Sum256(fake)
	want := fmt.Sprintf("%s  %s", hex.EncodeToString(sum[:]), otherName)
	if !strings.Contains(sums, want+"\n") {
		t.Errorf("SHA256SUMS = %q, want a line %q", sums, want)
	}

	script := cliGet(t, s, http.MethodGet, "/install.sh").Body.String()
	for _, arch := range []string{runtime.GOARCH, other} {
		if !strings.Contains(script, arch) {
			t.Errorf("the install script does not name the offered arch %q", arch)
		}
	}
}

func TestCLIDownloadRateLimit(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
	s := newTestServer(t)
	path := "/cli/selfcloud_linux_" + runtime.GOARCH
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
	if got := cliGet(t, s, http.MethodGet, "/install.sh"); got.Code != http.StatusOK {
		t.Errorf("install.sh after the limit = %d, want 200", got.Code)
	}
}

func TestCLIRoutesKeepTheWebFallback(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, path := range []string{"/cli-approve", "/an-unknown-client-route"} {
		rec := cliGet(t, s, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want the app page", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET %s Content-Type = %q, want HTML", path, ct)
		}
	}
}

func cliEnv(home, path string) []string {
	var out []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "HOME=") || strings.HasPrefix(e, "PATH=") || strings.HasPrefix(e, "SELFCLOUD_RELEASE_KEY=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "HOME="+home, "PATH="+path, "SELFCLOUD_TEST_CLI_STANDIN=1")
}

func writeUname(t *testing.T, dir, machine string) {
	t.Helper()
	body := "#!/bin/sh\ncase \"$1\" in\n-s) echo Linux ;;\n-m) echo " + machine + " ;;\n*) echo unknown ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCLIInstallScriptEndToEnd(t *testing.T) {
	parallelUnlessRace(t)
	needSh(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl on this machine")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum on this machine")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}

	s := newTestServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	s.cfg.PublicURL = srv.URL
	script := cliGet(t, s, http.MethodGet, "/install.sh").Body.String()
	exe := ownExecutable(t)

	run := func(t *testing.T, machine string) (string, string, error) {
		t.Helper()
		stub := t.TempDir()
		writeUname(t, stub, machine)
		home := t.TempDir()
		cmd := exec.Command("sh", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Dir = home
		cmd.Env = cliEnv(home, stub+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		return string(out), home, err
	}

	t.Run("the own arch installs", func(t *testing.T) {
		out, home, err := run(t, runtime.GOARCH)
		if err != nil {
			t.Fatalf("install script: %v\n%s", err, out)
		}
		dest := filepath.Join(home, ".local", "bin", "selfcloud")
		info, err := os.Stat(dest)
		if err != nil {
			t.Fatalf("installed file: %v", err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Errorf("installed mode = %o, want 755", info.Mode().Perm())
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, exe) {
			t.Errorf("installed bytes differ from the test executable (%d bytes, want %d)", len(got), len(exe))
		}
		want := "Sign in with: selfcloud login --url '" + srv.URL + "'"
		installed := "Installed " + dest + " (test)"
		installedAt := strings.Index(out, installed)
		signInAt := strings.Index(out, want)
		if installedAt < 0 {
			t.Errorf("output does not hold the installed line %q:\n%s", installed, out)
		}
		if signInAt < 0 {
			t.Errorf("output does not hold %q:\n%s", want, out)
		} else if installedAt > signInAt {
			t.Errorf("the installed line comes after the sign-in line:\n%s", out)
		}
		if last := strings.TrimSpace(out); !strings.HasSuffix(last, want) {
			t.Errorf("output does not end with %q:\n%s", want, out)
		}
	})

	t.Run("an unsupported arch installs nothing", func(t *testing.T) {
		out, home, err := run(t, "armv7l")
		if err == nil {
			t.Fatalf("an armv7l install succeeded:\n%s", out)
		}
		if !strings.Contains(out, s.cli.current.archList()) {
			t.Errorf("the refusal does not name the offered list %q:\n%s", s.cli.current.archList(), out)
		}
		if !strings.Contains(out, "armv7l") {
			t.Errorf("the refusal does not name this machine:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "selfcloud")); !os.IsNotExist(err) {
			t.Errorf("an unsupported arch left a file behind: %v", err)
		}
	})

	t.Run("a checksum mismatch installs nothing", func(t *testing.T) {
		s.cliServeBytes = func(name string) ([]byte, bool) {
			if name == "selfcloud_linux_"+runtime.GOARCH {
				return []byte("different bytes"), true
			}
			return nil, false
		}
		defer func() { s.cliServeBytes = nil }()
		out, home, err := run(t, runtime.GOARCH)
		if err == nil {
			t.Fatalf("an install with a bad checksum succeeded:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "selfcloud")); !os.IsNotExist(err) {
			t.Errorf("a bad checksum left a file behind: %v", err)
		}
	})
}
