// SPDX-License-Identifier: AGPL-3.0-or-later

package update

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/version"
)

const testScript = "#!/bin/sh\necho NEWVERSION\n"

func sumOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func sumsFor(name string, binary []byte) []byte {
	return []byte(sumOf(binary) + "  " + name + "\n")
}

type cliServer struct {
	*httptest.Server
	mu       sync.Mutex
	paths    []string
	auths    []string
	redirect string
	sums     []byte
	sig      []byte // nil: /cli/SHA256SUMS.sig answers 404
	sigFails bool   // /cli/SHA256SUMS.sig answers 500
	binary   []byte
}

func (s *cliServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	s.auths = append(s.auths, r.Header.Get("Authorization"))
	s.mu.Unlock()
	switch r.URL.Path {
	case "/cli/SHA256SUMS":
		if s.redirect != "" {
			http.Redirect(w, r, s.redirect, http.StatusFound)
			return
		}
		_, _ = w.Write(s.sums)
	case "/cli/SHA256SUMS.sig":
		if s.sigFails {
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		if s.sig == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(s.sig)
	case "/cli/selfcloud_linux_" + goarch:
		_, _ = w.Write(s.binary)
	default:
		http.NotFound(w, r)
	}
}

func newCLIServer(t *testing.T, sums, binary []byte) *cliServer {
	t.Helper()
	return startCLIServer(t, &cliServer{sums: sums, binary: binary})
}

// startCLIServer serves s, whose fields are all set before the first request.
func startCLIServer(t *testing.T, s *cliServer) *cliServer {
	t.Helper()
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

func (s *cliServer) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.paths...)
}

func (s *cliServer) hasPath(path string) bool {
	for _, p := range s.recorded() {
		if p == path {
			return true
		}
	}
	return false
}

func (s *cliServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.auths...)
}

func isolateUpdate(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", "")
	t.Setenv("SELFCLOUD_NO_UPDATE_NOTICE", "")
	// The tests are a keyless client unless they set keys with setKeys.
	setKeys(t, nil, 0)
}

func setPlatform(t *testing.T, osName, arch string) {
	t.Helper()
	oldOS, oldArch := goos, goarch
	goos, goarch = osName, arch
	t.Cleanup(func() { goos, goarch = oldOS, oldArch })
}

func setExecutable(t *testing.T, path string) {
	t.Helper()
	old := executable
	executable = func() (string, error) { return path, nil }
	t.Cleanup(func() { executable = old })
}

func writeExecutable(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "selfcloud")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runUpdate(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestUpToDate(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "already up to date (" + version.Version + ")\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if errOut != keylessNote+"\n" {
		t.Errorf("stderr = %q, want the keyless note alone", errOut)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested when it was already up to date")
	}
}

func TestUpToDateJSON(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))

	code, out, errOut := runUpdate(t, "--json", "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var got struct {
		Updated bool   `json:"updated"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q", err, out)
	}
	if got.Updated || got.Version != version.Version {
		t.Errorf("JSON = %+v", got)
	}
}

func TestUpdateReplacesTheClient(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	want := "updated " + version.Version + " → NEWVERSION\n"
	if out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if errOut != keylessNote+"\n" {
		t.Errorf("stderr = %q, want the keyless note alone", errOut)
	}
	if got, err := os.ReadFile(exe); err != nil || !bytes.Equal(got, binary) {
		t.Errorf("replaced file = %q, %v", got, err)
	}
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("mode = %04o, want 0755", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".selfcloud-update-") {
			t.Errorf("temporary file left: %s", ent.Name())
		}
	}
	if !srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was not requested")
	}
}

func TestUpdateJSON(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

	code, out, errOut := runUpdate(t, "--json", "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var got struct {
		Updated bool   `json:"updated"`
		From    string `json:"from"`
		To      string `json:"to"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q", err, out)
	}
	if !got.Updated || got.From != version.Version || got.To != "NEWVERSION" {
		t.Errorf("JSON = %+v", got)
	}
}

func TestChecksumMismatchKeepsTheOldFile(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	old := "#!/bin/sh\necho OLDBUILD\n"
	exe := writeExecutable(t, dir, old)
	setExecutable(t, exe)
	binary := []byte(testScript)
	sums := sumsFor("selfcloud_linux_amd64", []byte("something else"))
	srv := newCLIServer(t, sums, binary)

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.CheckFailed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q", out)
	}
	if want := keylessNote + "\nupdate: the downloaded client does not match the server's checksum\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if got, err := os.ReadFile(exe); err != nil || string(got) != old {
		t.Errorf("old file = %q, %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".selfcloud-update-") {
			t.Errorf("temporary file left: %s", ent.Name())
		}
	}
}

func TestDownloadedClientThatDoesNotRunIsRefused(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	old := "#!/bin/sh\necho OLDBUILD\n"
	exe := writeExecutable(t, dir, old)
	setExecutable(t, exe)
	binary := []byte("#!/bin/sh\nexit 3\n")
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.Failed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q", out)
	}
	if want := keylessNote + "\nupdate: the downloaded client does not run on this machine\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if got, err := os.ReadFile(exe); err != nil || string(got) != old {
		t.Errorf("old file = %q, %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".selfcloud-update-") {
			t.Errorf("temporary file left: %s", ent.Name())
		}
	}
}

func TestUnwritableDirectoryIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.Usage {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if out != "" {
		t.Errorf("stdout = %q", out)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := keylessNote + "\ncannot write " + resolved + ": run sudo selfcloud update --url '" + srv.URL +
		"', or run curl -fsSL '" + srv.URL + "/install.sh' | sh\n"
	if errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested even though the directory is not writable")
	}
}

func TestCheck(t *testing.T) {
	t.Run("up to date", func(t *testing.T) {
		isolateUpdate(t)
		setPlatform(t, "linux", "amd64")
		dir := t.TempDir()
		exe := writeExecutable(t, dir, testScript)
		setExecutable(t, exe)
		binary := []byte(testScript)
		srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

		code, out, errOut := runUpdate(t, "--check", "--url", srv.URL)
		if code != 0 {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		if want := "up to date (" + version.Version + ")\n"; out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
		if srv.hasPath("/cli/selfcloud_linux_amd64") {
			t.Error("the binary was requested")
		}
	})
	t.Run("an update is available", func(t *testing.T) {
		isolateUpdate(t)
		setPlatform(t, "linux", "amd64")
		dir := t.TempDir()
		exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
		setExecutable(t, exe)
		binary := []byte(testScript)
		srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

		code, out, errOut := runUpdate(t, "--check", "--url", srv.URL)
		if code != exitcode.UpdateAvailable {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		if want := "an update is available: selfcloud update\n"; out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
		if srv.hasPath("/cli/selfcloud_linux_amd64") {
			t.Error("the binary was requested")
		}
	})
	t.Run("JSON", func(t *testing.T) {
		isolateUpdate(t)
		setPlatform(t, "linux", "amd64")
		dir := t.TempDir()
		exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
		setExecutable(t, exe)
		binary := []byte(testScript)
		srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

		code, out, errOut := runUpdate(t, "--check", "--json", "--url", srv.URL)
		if code != exitcode.UpdateAvailable {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		var got struct {
			Available bool `json:"update_available"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("stdout is not JSON: %v: %q", err, out)
		}
		if !got.Available {
			t.Errorf("JSON = %+v", got)
		}
	})
}

func TestRedirectIsRefused(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	srv := newCLIServer(t, nil, nil)
	srv.redirect = "/cli/SHA256SUMS-elsewhere"

	code, _, errOut := runUpdate(t, "--check", "--url", srv.URL)
	if code != exitcode.Failed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if srv.hasPath("/cli/SHA256SUMS-elsewhere") {
		t.Error("the redirect was followed")
	}
}

func TestInsecureFlagsAreRefused(t *testing.T) {
	for _, flag := range []string{"--insecure-http", "--insecure-skip-verify"} {
		t.Run(flag, func(t *testing.T) {
			isolateUpdate(t)
			setPlatform(t, "linux", "amd64")
			dir := t.TempDir()
			exe := writeExecutable(t, dir, testScript)
			setExecutable(t, exe)
			srv := newCLIServer(t, nil, nil)

			code, _, errOut := runUpdate(t, flag, "--url", srv.URL)
			if code != exitcode.Usage {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if want := "update: a client is only replaced over a checked https connection\n"; errOut != want {
				t.Errorf("stderr = %q, want %q", errOut, want)
			}
			if len(srv.recorded()) != 0 {
				t.Errorf("requests were made: %v", srv.recorded())
			}
		})
	}
}

func TestUnsupportedPlatformIsRefused(t *testing.T) {
	cases := []struct{ osName, arch string }{
		{"darwin", "amd64"},
		{"linux", "386"},
	}
	for _, c := range cases {
		t.Run(c.osName+"_"+c.arch, func(t *testing.T) {
			isolateUpdate(t)
			setPlatform(t, c.osName, c.arch)
			dir := t.TempDir()
			exe := writeExecutable(t, dir, testScript)
			setExecutable(t, exe)
			srv := newCLIServer(t, nil, nil)

			code, _, errOut := runUpdate(t, "--url", srv.URL)
			if code != exitcode.Usage {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if want := "update: this client updates itself on Linux amd64 and arm64 only\n"; errOut != want {
				t.Errorf("stderr = %q, want %q", errOut, want)
			}
			if len(srv.recorded()) != 0 {
				t.Errorf("requests were made: %v", srv.recorded())
			}
		})
	}
}

func TestNoAuthorizationIsSent(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)
	dirProfile, err := profile.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.Open(dirProfile).Save(profile.File{
		Version: 1, Current: "home",
		Profiles: map[string]profile.Profile{
			"home": {URL: srv.URL, Kind: profile.KindDevice, Token: "scd_0123456789abcdef"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	code, _, errOut := runUpdate(t, "--profile", "home", "--check")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	for _, auth := range srv.authorizations() {
		if auth != "" {
			t.Errorf("an Authorization header was sent: %q", auth)
		}
	}
}

func TestSumsAreBounded(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	srv := newCLIServer(t, bytes.Repeat([]byte("x"), 64<<10+1), nil)

	code, _, errOut := runUpdate(t, "--check", "--url", srv.URL)
	if code != exitcode.Failed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested")
	}
}

func TestNoClientForTheArchitecture(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "arm64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, testScript)
	setExecutable(t, exe)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), nil)

	code, _, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.Failed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := keylessNote + "\nupdate: the server offers no client for linux/arm64\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

func TestReportedVersionIsSanitised(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte("#!/bin/sh\nprintf 'BAD\\033[31m\\n'\n")
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "→ BAD?[31m\n") {
		t.Errorf("stdout = %q", out)
	}
}

func TestRunRejectsArguments(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	code, _, _ := runUpdate(t, "extra")
	if code != exitcode.Usage {
		t.Errorf("exit %d, want %d", code, exitcode.Usage)
	}
}

func TestUpdateAvailableConstant(t *testing.T) {
	if exitcode.UpdateAvailable != 9 {
		t.Errorf("UpdateAvailable = %d, want 9", exitcode.UpdateAvailable)
	}
}
