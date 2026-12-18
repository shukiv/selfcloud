// SPDX-License-Identifier: AGPL-3.0-or-later

package update

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/profile"
)

func setTerminal(t *testing.T, on bool) {
	t.Helper()
	old := isTerminal
	isTerminal = func(io.Writer) bool { return on }
	t.Cleanup(func() { isTerminal = old })
}

func setNow(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = old })
}

func saveProfile(t *testing.T, url, token string) {
	t.Helper()
	dir, err := profile.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.Open(dir).Save(profile.File{
		Version: 1, Current: "home",
		Profiles: map[string]profile.Profile{
			"home": {URL: url, Kind: profile.KindDevice, Token: token},
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *cliServer) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = nil
	s.auths = nil
}

func cachePathForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "selfcloud", "update-check")
}

func TestNoticePrintsOnceAndCaches(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, true)
	at := time.Now()
	setNow(t, at)
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)
	saveProfile(t, srv.URL, "scd_0123456789abcdef")

	var out, errOut bytes.Buffer
	finish := StartNotice(nil, &out, &errOut, true)
	finish()
	if out.String() != "" {
		t.Errorf("stdout = %q", out.String())
	}
	if want := "A newer client is available: selfcloud update\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if !srv.hasPath("/cli/SHA256SUMS") {
		t.Error("the sums were not requested")
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested")
	}
	for _, auth := range srv.authorizations() {
		if auth != "" {
			t.Errorf("an Authorization header was sent: %q", auth)
		}
	}
	info, err := os.Stat(cachePathForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cache mode = %04o, want 0600", info.Mode().Perm())
	}

	srv.reset()
	var out2, err2 bytes.Buffer
	finish2 := StartNotice(nil, &out2, &err2, true)
	finish2()
	if err2.String() != "" {
		t.Errorf("second stderr = %q", err2.String())
	}
	if len(srv.recorded()) != 0 {
		t.Errorf("a second check was made within a day: %v", srv.recorded())
	}
}

func TestNoticeOffATerminalMakesNoRequest(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, false)
	setNow(t, time.Now())
	dir := t.TempDir()
	setExecutable(t, writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n"))
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))
	saveProfile(t, srv.URL, "scd_0123456789abcdef")

	var out, errOut bytes.Buffer
	finish := StartNotice(nil, &out, &errOut, true)
	finish()
	if len(srv.recorded()) != 0 {
		t.Errorf("requests were made off a terminal: %v", srv.recorded())
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestNoticeIsSilentWhenItShouldNotRun(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		remote bool
		optOut bool
	}{
		{"not a remote command", nil, false, false},
		{"--json", []string{"--json"}, true, false},
		{"-json", []string{"-json"}, true, false},
		{"--json=true", []string{"--json=true"}, true, false},
		{"opted out", nil, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			isolateUpdate(t)
			setPlatform(t, "linux", "amd64")
			setTerminal(t, true)
			setNow(t, time.Now())
			if c.optOut {
				t.Setenv("SELFCLOUD_NO_UPDATE_NOTICE", "1")
			}
			dir := t.TempDir()
			setExecutable(t, writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n"))
			srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))
			saveProfile(t, srv.URL, "scd_0123456789abcdef")

			var out, errOut bytes.Buffer
			finish := StartNotice(c.args, &out, &errOut, c.remote)
			finish()
			if len(srv.recorded()) != 0 {
				t.Errorf("requests were made: %v", srv.recorded())
			}
			if errOut.String() != "" {
				t.Errorf("stderr = %q", errOut.String())
			}
		})
	}
}

// blockingSums is a server whose sums answer waits until the test is done.
func blockingSums(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = w.Write([]byte("x  selfcloud_linux_amd64\n"))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func TestNoticeGivesUpOnASlowServer(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, true)
	setNow(t, time.Now())
	dir := t.TempDir()
	setExecutable(t, writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n"))
	var wg sync.WaitGroup
	wg.Add(1)
	noticeEnded = wg.Done
	t.Cleanup(func() { noticeEnded = nil })
	// Cleanup releases and closes the server, waits for the check, restores the hook, then removes temp dirs.
	t.Cleanup(func() {
		waited := make(chan struct{})
		go func() {
			wg.Wait()
			close(waited)
		}()
		select {
		case <-waited:
		case <-time.After(5 * time.Second):
			t.Error("notice goroutine still running")
		}
	})
	srv := blockingSums(t)
	saveProfile(t, srv.URL, "scd_0123456789abcdef")

	var out, errOut bytes.Buffer
	finish := StartNotice(nil, &out, &errOut, true)
	start := time.Now()
	finish()
	// finish waits noticeWait (300 ms) at most; a busy machine adds overhead. The fault this catches is a wait for the whole
	// 2 s fetch limit, so the ceiling sits between the two.
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Errorf("finish took %s", elapsed)
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestNoticeChecksAgainWhenTheExecutableChanges(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, true)
	at := time.Now()
	setNow(t, at)
	dir := t.TempDir()
	exe := writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n")
	setExecutable(t, exe)
	binary := []byte(testScript)
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", binary), binary)
	saveProfile(t, srv.URL, "scd_0123456789abcdef")

	var out, errOut bytes.Buffer
	StartNotice(nil, &out, &errOut, true)()
	if !srv.hasPath("/cli/SHA256SUMS") {
		t.Fatal("the first check made no request")
	}

	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho ANOTHER-LONGER-OLDBUILD\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.reset()
	var out2, err2 bytes.Buffer
	StartNotice(nil, &out2, &err2, true)()
	if !srv.hasPath("/cli/SHA256SUMS") {
		t.Error("a changed executable did not trigger a new check")
	}
}

func TestNoticeStopsWhenTheProfileIsNotUsable(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, true)
	setNow(t, time.Now())
	dir := t.TempDir()
	setExecutable(t, writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n"))
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))

	var out, errOut bytes.Buffer
	StartNotice(nil, &out, &errOut, true)()
	if len(srv.recorded()) != 0 {
		t.Errorf("requests were made without a profile: %v", srv.recorded())
	}
	if errOut.String() != "" {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestNoticeIgnoresUnsupportedPlatforms(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "darwin", "amd64")
	setTerminal(t, true)
	setNow(t, time.Now())
	dir := t.TempDir()
	setExecutable(t, writeExecutable(t, dir, "#!/bin/sh\necho OLDBUILD\n"))
	srv := newCLIServer(t, sumsFor("selfcloud_linux_amd64", []byte(testScript)), []byte(testScript))
	saveProfile(t, srv.URL, "scd_0123456789abcdef")

	var out, errOut bytes.Buffer
	StartNotice(nil, &out, &errOut, true)()
	if len(srv.recorded()) != 0 {
		t.Errorf("requests were made on an unsupported platform: %v", srv.recorded())
	}
}
