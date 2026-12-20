// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

// The release set's two clients are small scripts, so the install script can run the one it installs.
var (
	releaseAmd64 = []byte("#!/bin/sh\necho release-amd64\n")
	releaseArm64 = []byte("#!/bin/sh\necho release-arm64\n")
)

// releaseDir writes a signed release 7 into a new cli.dir and returns the directory, its sums and its signature.
func releaseDir(t *testing.T, k releasetest.Key) (string, []byte, []byte) {
	t.Helper()
	dir := t.TempDir()
	sums := releasetest.Sums(7, releaseAmd64, releaseArm64)
	sig := releasetest.Sign(t, k.Signer, sums, releasetest.Options{})
	for name, b := range map[string][]byte{
		"selfcloud_linux_amd64": releaseAmd64,
		"selfcloud_linux_arm64": releaseArm64,
		"SHA256SUMS":            sums,
		"SHA256SUMS.sig":        sig,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, sums, sig
}

// logTo sends the server's log to a buffer the test reads.
func logTo(s *Server) *bytes.Buffer {
	buf := &bytes.Buffer{}
	s.log = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return buf
}

func TestCLIReleaseModeServesTheSet(t *testing.T) {
	dir, sums, sig := releaseDir(t, releasetest.NewKey(t))
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })

	for path, want := range map[string][]byte{
		"/cli/SHA256SUMS":            sums,
		"/cli/SHA256SUMS.sig":        sig,
		"/cli/selfcloud_linux_amd64": releaseAmd64,
		"/cli/selfcloud_linux_arm64": releaseArm64,
	} {
		rec := cliGet(t, s, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d: %s", path, rec.Code, rec.Body)
			continue
		}
		if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Errorf("GET %s served %q, want the release's file as it is", path, rec.Body.Bytes())
		}
		if got := rec.Header().Get("X-Selfcloud-Version"); got != "" {
			t.Errorf("GET %s carries X-Selfcloud-Version %q: the server offered its own binary", path, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q", path, got)
		}
	}
	for _, path := range []string{"/cli/SHA256SUMS", "/cli/SHA256SUMS.sig"} {
		rec := cliGet(t, s, http.MethodGet, path)
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("GET %s Content-Type = %q", path, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q", path, got)
		}
	}
	head := cliGet(t, s, http.MethodHead, "/cli/SHA256SUMS.sig")
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("HEAD /cli/SHA256SUMS.sig = %d with %d body bytes", head.Code, head.Body.Len())
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(sig)) {
		t.Errorf("HEAD /cli/SHA256SUMS.sig Content-Length = %q, want %d", got, len(sig))
	}
	if script := cliGet(t, s, http.MethodGet, "/install.sh").Body.String(); !strings.Contains(script, "ARCHES='amd64, arm64'") {
		t.Errorf("the install script does not offer both release arches")
	}
}

func TestCLIReleaseModeNeverServesTheOwnBinary(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
	dir, _, _ := releaseDir(t, releasetest.NewKey(t))
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	rec := cliGet(t, s, http.MethodGet, "/cli/selfcloud_linux_"+runtime.GOARCH)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	if bytes.Equal(rec.Body.Bytes(), ownExecutable(t)) {
		t.Error("release mode served the server's own binary")
	}
	if !strings.HasPrefix(cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS").Body.String(), "# selfcloud client release 7 ") {
		t.Error("release mode served sums the server computed")
	}
}

func TestCLIReleaseModeRefusesABrokenSet(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, dir string)
		cause  string
	}{
		"a binary that does not match": {func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "selfcloud_linux_arm64"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "selfcloud_linux_arm64 does not match"},
		"a missing binary": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "selfcloud_linux_amd64")); err != nil {
				t.Fatal(err)
			}
		}, "selfcloud_linux_amd64"},
		"missing sums": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS")); err != nil {
				t.Fatal(err)
			}
		}, "SHA256SUMS:"},
		"sums without the release header": {func(t *testing.T, dir string) {
			sums := releasetest.Hash(releaseAmd64) + "  selfcloud_linux_amd64\n" +
				releasetest.Hash(releaseArm64) + "  selfcloud_linux_arm64\n"
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "exactly three lines"},
		"a signature that is a directory": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "SHA256SUMS.sig"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "SHA256SUMS.sig"},
		"an empty signature": {func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.sig"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "SHA256SUMS.sig: empty"},
		"a dangling signature link": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
		}, "SHA256SUMS.sig"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, _, _ := releaseDir(t, releasetest.NewKey(t))
			c.change(t, dir)
			s := newTestServer(t, func(cfg *config.Config) { cfg.CLI.Dir = dir })
			logs := logTo(s)
			for _, path := range []string{"/cli/SHA256SUMS", "/cli/SHA256SUMS.sig", "/cli/selfcloud_linux_amd64",
				"/cli/selfcloud_linux_arm64", "/install.sh"} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					if rec := cliGet(t, s, method, path); rec.Code != http.StatusInternalServerError {
						t.Errorf("%s %s = %d, want 500", method, path, rec.Code)
					}
				}
			}
			if !strings.Contains(logs.String(), c.cause) {
				t.Errorf("the log does not name the cause %q:\n%s", c.cause, logs.String())
			}
		})
	}
}

// changeCLIFile preserves size and, for a rename, mtime so each test exercises one way to spot a change.
func changeCLIFile(t *testing.T, path string, data []byte, rename bool) {
	t.Helper()
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dst, stamp := path, old.ModTime().Add(-time.Hour)
	if rename {
		dst, stamp = path+".new", old.ModTime()
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dst, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if rename {
		if err := os.Rename(dst, path); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(info, old) == rename || info.Size() != old.Size() || info.ModTime().Equal(old.ModTime()) != rename {
		t.Fatalf("unexpected file metadata after changing %s", path)
	}
}

func TestCLIReleaseReload(t *testing.T) {
	for _, how := range []string{"in place", "rename"} {
		t.Run(how, func(t *testing.T) {
			k := releasetest.NewKey(t)
			dir, original, _ := releaseDir(t, k)
			s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
			logs := logTo(s)
			if r := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS"); r.Code != 200 || !bytes.Equal(r.Body.Bytes(), original) {
				t.Fatalf("initial sums = %d %q", r.Code, r.Body)
			}
			amd := bytes.ReplaceAll(releaseAmd64, []byte("release"), []byte("updated"))
			arm := bytes.ReplaceAll(releaseArm64, []byte("release"), []byte("updated"))
			changeCLIFile(t, filepath.Join(dir, "selfcloud_linux_arm64"), arm, how == "rename")
			for _, path := range []string{"/cli/selfcloud_linux_amd64", "/cli/selfcloud_linux_arm64", "/cli/SHA256SUMS",
				"/cli/SHA256SUMS.sig", "/install.sh"} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					if r := cliGet(t, s, method, path); r.Code != http.StatusInternalServerError {
						t.Errorf("%s %s = %d, want 500", method, path, r.Code)
					}
				}
			}
			if got := s.cli.loads.Load(); got != 2 {
				t.Errorf("loads through the failed reload = %d, want 2", got)
			}
			if !strings.Contains(logs.String(), "selfcloud_linux_arm64 does not match") {
				t.Error("the log does not name the changed binary")
			}

			sums := releasetest.Sums(8, amd, arm)
			files := map[string][]byte{
				"selfcloud_linux_amd64": amd,
				"selfcloud_linux_arm64": arm,
				"SHA256SUMS":            sums,
				"SHA256SUMS.sig":        releasetest.Sign(t, k.Signer, sums, releasetest.Options{}),
			}
			for name, data := range files {
				changeCLIFile(t, filepath.Join(dir, name), data, how == "rename")
			}
			for name, data := range files {
				r := cliGet(t, s, http.MethodGet, "/cli/"+name)
				if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), data) {
					t.Errorf("%s = %d %q, want release 8", name, r.Code, r.Body)
				}
				if strings.HasPrefix(name, "selfcloud_") && r.Header().Get("ETag") != strconv.Quote(releasetest.Hash(data)) {
					t.Errorf("%s has the wrong ETag", name)
				}
			}
			if got := s.cli.loads.Load(); got != 3 {
				t.Errorf("loads after the repair = %d, want 3", got)
			}
		})
	}
}

func TestCLIReleaseReloadChecksMetadataFiles(t *testing.T) {
	for _, name := range []string{"SHA256SUMS", "SHA256SUMS.sig"} {
		t.Run(name, func(t *testing.T) {
			dir, _, _ := releaseDir(t, releasetest.NewKey(t))
			s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
			const path = "/cli/selfcloud_linux_arm64"
			if r := cliGet(t, s, http.MethodHead, path); r.Code != 200 {
				t.Fatalf("initial HEAD = %d", r.Code)
			}
			file := filepath.Join(dir, name)
			old, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(file, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(file, old.ModTime(), old.ModTime()); err != nil {
				t.Fatal(err)
			}
			if r := cliGet(t, s, http.MethodHead, path); r.Code != 500 {
				t.Errorf("HEAD with empty %s = %d, want 500", name, r.Code)
			}
		})
	}
}

func TestCLIOwnModeReload(t *testing.T) {
	dir := t.TempDir()
	name := "selfcloud_linux_arm64"
	if runtime.GOARCH == "arm64" {
		name = "selfcloud_linux_amd64"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	if r := cliGet(t, s, http.MethodGet, "/cli/"+name); r.Code != 200 || r.Body.String() != "old" {
		t.Fatalf("initial download = %d %q", r.Code, r.Body)
	}
	data := []byte("new")
	changeCLIFile(t, path, data, false)
	sum := releasetest.Hash(data)
	if r := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS"); r.Code != 200 || !strings.Contains(r.Body.String(), sum+"  "+name+"\n") {
		t.Errorf("reloaded sums = %d %q", r.Code, r.Body)
	}
	r := cliGet(t, s, http.MethodGet, "/cli/"+name)
	if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), data) || r.Header().Get("ETag") != strconv.Quote(sum) {
		t.Errorf("reloaded binary = %d %q, ETag %q", r.Code, r.Body, r.Header().Get("ETag"))
	}
	if got := s.cli.loads.Load(); got != 2 {
		t.Errorf("loads = %d, want 2", got)
	}
}

func TestCLIConcurrentReload(t *testing.T) {
	dir, _, sig := releaseDir(t, releasetest.NewKey(t))
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	check := func(wantCode int, wantLoads uint64) {
		t.Helper()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				r := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS")
				if r.Code != wantCode {
					t.Errorf("GET sums = %d, want %d", r.Code, wantCode)
				}
			})
		}
		wg.Wait()
		if got := s.cli.loads.Load(); got != wantLoads {
			t.Errorf("loads = %d, want %d", got, wantLoads)
		}
	}
	check(200, 1)
	check(200, 1)
	path := filepath.Join(dir, "SHA256SUMS.sig")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(500, 2)
	if err := os.WriteFile(path, sig, 0o644); err != nil {
		t.Fatal(err)
	}
	check(200, 3)
}

func TestCLIUnreadableFileIsNotReadOnEveryRequest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	dir, _, _ := releaseDir(t, releasetest.NewKey(t))
	path := filepath.Join(dir, "selfcloud_linux_arm64")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	logs := logTo(s)
	for range 5 {
		if r := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS"); r.Code != 500 {
			t.Fatalf("GET sums with an unreadable binary = %d, want 500", r.Code)
		}
	}
	if got := s.cli.loads.Load(); got != 1 {
		t.Errorf("loads with an unreadable binary = %d, want 1", got)
	}
	if !strings.Contains(logs.String(), "permission denied") {
		t.Errorf("the log does not name the cause:\n%s", logs.String())
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s.cli.mu.Lock()
	s.cli.retryAt = time.Time{} // the retry delay has passed
	s.cli.mu.Unlock()
	if r := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS"); r.Code != 200 {
		t.Errorf("GET sums after the repair = %d, want 200", r.Code)
	}
	if got := s.cli.loads.Load(); got != 2 {
		t.Errorf("loads after the repair = %d, want 2", got)
	}
}

func TestCLIReleaseOverwriteDuringDownloadFailsTheNextRequest(t *testing.T) {
	dir, _, _ := releaseDir(t, releasetest.NewKey(t))
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	logs := logTo(s)
	// The hook runs after the metadata check and before ServeContent reads its first byte. That download may carry
	// the new bytes under the old ETag; the client's hash check refuses them, so only the next request is asserted.
	s.cliServeBytes = func(name string) ([]byte, bool) {
		changeCLIFile(t, filepath.Join(dir, name), bytes.Repeat([]byte("x"), len(releaseArm64)), false)
		return nil, false
	}
	const path = "/cli/selfcloud_linux_arm64"
	if r := cliGet(t, s, http.MethodGet, path); r.Code != 200 {
		t.Fatalf("interrupted download = %d", r.Code)
	}
	s.cliServeBytes = nil
	for _, p := range []string{path, "/cli/selfcloud_linux_amd64", "/cli/SHA256SUMS", "/cli/SHA256SUMS.sig", "/install.sh"} {
		if r := cliGet(t, s, http.MethodGet, p); r.Code != 500 {
			t.Errorf("GET %s after the overwrite = %d, want 500", p, r.Code)
		}
	}
	if got := s.cli.loads.Load(); got != 2 {
		t.Errorf("loads = %d, want 2", got)
	}
	if !strings.Contains(logs.String(), "selfcloud_linux_arm64 does not match") {
		t.Errorf("the log does not name the changed binary:\n%s", logs.String())
	}
}

func TestCLISignatureIsNotFoundWhenUnsigned(t *testing.T) {
	s := newTestServer(t)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := cliGet(t, s, method, "/cli/SHA256SUMS.sig")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s /cli/SHA256SUMS.sig = %d, want 404", method, rec.Code)
		}
		if method == http.MethodGet {
			e := decodeError(t, rec)
			if e.Code != apierr.NotFound {
				t.Errorf("error code = %s, want not_found", e.Code)
			}
			// The route's own answer, not the catch-all's: the route is matched before /cli/{file}.
			if !strings.Contains(e.Message, "not signed") {
				t.Errorf("message = %q, want the unsigned answer", e.Message)
			}
		}
	}
	if sums := cliGet(t, s, http.MethodGet, "/cli/SHA256SUMS").Body.String(); strings.HasPrefix(sums, "#") {
		t.Errorf("an unsigned set has a release header: %q", sums)
	}
}

// recorder keeps the paths of the requests that reach the server.
type recorder struct {
	mu    sync.Mutex
	paths []string
	next  http.Handler
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.paths = append(r.paths, req.URL.Path)
	r.mu.Unlock()
	r.next.ServeHTTP(w, req)
}

func (r *recorder) cliRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, p := range r.paths {
		if strings.HasPrefix(p, "/cli/") {
			n++
		}
	}
	return n
}

func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = nil
}

// installWithKey runs the server's install script with SELFCLOUD_RELEASE_KEY set to key, or unset when set is false.
func installWithKey(t *testing.T, script, key string, set bool) (string, string, error) {
	t.Helper()
	stub := t.TempDir()
	writeUname(t, stub, runtime.GOARCH)
	home := t.TempDir()
	cmd := exec.Command("sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Dir = home
	cmd.Env = cliEnv(home, stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	if set {
		cmd.Env = append(cmd.Env, "SELFCLOUD_RELEASE_KEY="+key)
	}
	out, err := cmd.CombinedOutput()
	return string(out), filepath.Join(home, ".local", "bin", "selfcloud"), err
}

func needInstallTools(t *testing.T) {
	t.Helper()
	needSh(t)
	for _, tool := range []string{"curl", "sha256sum", "ssh-keygen", "grep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool + " on this machine")
		}
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test runs on an architecture the server does not offer")
	}
}

func TestCLIInstallScriptChecksTheReleaseKey(t *testing.T) {
	needInstallTools(t)
	k := releasetest.NewKey(t)
	dir, _, _ := releaseDir(t, k)
	s := newTestServer(t, func(c *config.Config) { c.CLI.Dir = dir })
	rec := &recorder{next: s.Handler()}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	s.cfg.PublicURL = srv.URL
	script := cliGet(t, s, http.MethodGet, "/install.sh").Body.String()
	want := releaseAmd64
	if runtime.GOARCH == "arm64" {
		want = releaseArm64
	}
	keyLine := strings.TrimSuffix(k.Line(), "\n")

	t.Run("the right key installs", func(t *testing.T) {
		out, dest, err := installWithKey(t, script, keyLine+" release key 1", true)
		if err != nil {
			t.Fatalf("install script: %v\n%s", err, out)
		}
		if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, want) {
			t.Errorf("installed %q, %v", got, err)
		}
		if !strings.Contains(out, "Signed release 7 checked with SELFCLOUD_RELEASE_KEY.\n") {
			t.Errorf("output does not say the release was checked:\n%s", out)
		}
	})
	t.Run("a wrong key stops it", func(t *testing.T) {
		other := strings.TrimSuffix(releasetest.NewKey(t).Line(), "\n")
		out, dest, err := installWithKey(t, script, other, true)
		if err == nil {
			t.Fatalf("an install with the wrong key succeeded:\n%s", out)
		}
		if !strings.Contains(out, "does not check with SELFCLOUD_RELEASE_KEY") {
			t.Errorf("output = %s", out)
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Errorf("a wrong key left a file behind: %v", err)
		}
	})
	for name, bad := range map[string]string{
		"a cert-authority prefix":         "cert-authority " + keyLine,
		"an option prefix":                `command="sh" ` + keyLine,
		"a second line":                   keyLine + "\ncert-authority " + keyLine,
		"a key line then a newline":       keyLine + "\n",
		"another key type":                "ssh-rsa AAAAB3NzaC1yc2E",
		"empty":                           "",
		"a shell substitution":            "ssh-ed25519 AAAA$(touch x)",
		"a principal in front of the key": "selfcloud-release " + keyLine,
	} {
		t.Run("a malformed key stops it before any download: "+name, func(t *testing.T) {
			rec.reset()
			out, dest, err := installWithKey(t, script, bad, true)
			if err == nil {
				t.Fatalf("an install with key %q succeeded:\n%s", bad, out)
			}
			if !strings.Contains(out, "SELFCLOUD_RELEASE_KEY must be one line") {
				t.Errorf("output = %s", out)
			}
			if n := rec.cliRequests(); n != 0 {
				t.Errorf("%d requests under /cli were made before the key was refused", n)
			}
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Errorf("a malformed key left a file behind: %v", err)
			}
		})
	}
	t.Run("unset installs and says the release was not checked", func(t *testing.T) {
		out, dest, err := installWithKey(t, script, "", false)
		if err != nil {
			t.Fatalf("install script: %v\n%s", err, out)
		}
		if !strings.Contains(out, "signed release 7, not checked: set SELFCLOUD_RELEASE_KEY to check it\n") {
			t.Errorf("output does not say the release was not checked:\n%s", out)
		}
		if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, want) {
			t.Errorf("installed %q, %v", got, err)
		}
	})
}

func TestCLIInstallScriptOnAnUnsignedServer(t *testing.T) {
	needInstallTools(t)
	s := newTestServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	s.cfg.PublicURL = srv.URL
	script := cliGet(t, s, http.MethodGet, "/install.sh").Body.String()

	out, dest, err := installWithKey(t, script, "", false)
	if err != nil {
		t.Fatalf("install script: %v\n%s", err, out)
	}
	if !strings.HasPrefix(out, "unsigned\n") && !strings.Contains(out, "\nunsigned\n") {
		t.Errorf("output does not say the set is unsigned:\n%s", out)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Errorf("nothing was installed: %v", err)
	}

	out, dest, err = installWithKey(t, script, strings.TrimSuffix(releasetest.NewKey(t).Line(), "\n"), true)
	if err == nil {
		t.Fatalf("a pinned key installed an unsigned client:\n%s", out)
	}
	if !strings.Contains(out, "not signed") {
		t.Errorf("output = %s", out)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("an unsigned set left a file behind with a pinned key: %v", err)
	}
}
