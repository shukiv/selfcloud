// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/internal/release"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
	"golang.org/x/crypto/ssh"
)

func TestParseVersion(t *testing.T) {
	for _, good := range []string{"0.0.0", "1.2.3", "65535.0.0", "1.2.3-dev.0", "1.2.3-dev.4"} {
		v, err := ParseVersion(good)
		if err != nil {
			t.Errorf("ParseVersion(%q): %v", good, err)
			continue
		}
		if v.String() != good {
			t.Errorf("ParseVersion(%q).String() = %q", good, v.String())
		}
	}
	for _, bad := range []string{"", "dev", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "v1.2.3",
		"1.2.3-dev", "1.2.3-dev.", "1.2.3-dev.x", "1.2.3-rc.1"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("ParseVersion(%q) was accepted", bad)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	must := func(s string) Semver {
		t.Helper()
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.3-dev.4", -1}, // a release below its dev builds
		{"1.2.3-dev.4", "1.2.3", 1},  // a dev build above its release
		{"1.2.3-dev.4", "1.2.4", -1}, // the next release is above this dev build
		{"1.2.4", "1.2.3-dev.4", 1},  // and this dev build is below it
		{"1.2.3-dev.2", "1.2.3-dev.10", -1},
		{"1.2.3-dev.10", "1.2.3-dev.2", 1},
		{"1.2.3-dev.2", "1.2.3-dev.2", 0},
		{"1.2.3", "1.2.3", 0},
		{"1.2.3", "1.3.0", -1},
		{"2.0.0", "1.9.9", 1},
		{"1.2.3", "1.2.2", 1},
	}
	for _, c := range cases {
		if got := must(c.a).Compare(must(c.b)); got != c.want {
			t.Errorf("%s.Compare(%s) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := must(c.b).Compare(must(c.a)); got != -c.want {
			t.Errorf("%s.Compare(%s) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

// desktopSums builds a well-formed desktop SHA256SUMS for a version; the app never reads a package, so the hashes are
// only of test text.
func desktopSums(version string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# selfcloud desktop release %s commit %s\n", version, releasetest.Commit)
	for i, name := range release.DesktopNames(version) {
		fmt.Fprintf(&b, "%s  %s\n", releasetest.Hash([]byte(fmt.Sprintf("package %d %s", i, name))), name)
	}
	return []byte(b.String())
}

func signedDesktop(t *testing.T, key releasetest.Key, version, namespace string) (sums, sig []byte) {
	t.Helper()
	sums = desktopSums(version)
	if namespace == "" {
		namespace = release.DesktopNamespace
	}
	return sums, releasetest.Sign(t, key.Signer, sums, releasetest.Options{Namespace: namespace})
}

type releaseServer struct {
	*httptest.Server
	mu        sync.Mutex
	requests  []*http.Request
	onRequest func() // when set, runs on every release file request
}

// newReleaseServer serves the two release files and an optional info body; info == "" is a 404.
func newReleaseServer(t *testing.T, sums, sig []byte, info string) *releaseServer {
	t.Helper()
	r := &releaseServer{}
	mux := http.NewServeMux()
	record := func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, req.Clone(req.Context()))
		hook := r.onRequest
		r.mu.Unlock()
		if hook != nil {
			hook()
		}
		w.WriteHeader(http.StatusOK)
	}
	mux.HandleFunc("/desktop/SHA256SUMS", func(w http.ResponseWriter, req *http.Request) {
		record(w, req)
		_, _ = w.Write(sums)
	})
	mux.HandleFunc("/desktop/SHA256SUMS.sig", func(w http.ResponseWriter, req *http.Request) {
		record(w, req)
		_, _ = w.Write(sig)
	})
	mux.HandleFunc("/api/v1/info", func(w http.ResponseWriter, req *http.Request) {
		if info == "" {
			http.NotFound(w, req)
			return
		}
		record(w, req)
		_, _ = w.Write([]byte(info))
	})
	r.Server = httptest.NewServer(mux)
	t.Cleanup(r.Server.Close)
	return r
}

func (r *releaseServer) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func mustVersion(t *testing.T, s string) Semver {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func testChecker(t *testing.T, server string, running string, keys []ssh.PublicKey) (*UpdateChecker, *[]string) {
	t.Helper()
	logs := &[]string{}
	var mu sync.Mutex
	c := &UpdateChecker{
		Server:  server,
		Running: mustVersion(t, running),
		Keys:    keys,
		Client:  newUpdateClient(),
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			*logs = append(*logs, fmt.Sprintf(format, args...))
		},
	}
	return c, logs
}

func TestUpdateCheckerNewerSignedReleaseUsesTheGitHubLink(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	c, _ := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})

	notice, err := c.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if notice == nil || notice.Version != "1.2.4" {
		t.Fatalf("notice = %+v, want 1.2.4", notice)
	}
	if want := "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4"; notice.URL != want {
		t.Errorf("URL = %q, want %q", notice.URL, want)
	}
}

// infoTransport answers every request with the given /api/v1/info body, so link can be tried against any server name.
type infoTransport string

func (i infoTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(i))), Request: req, Header: http.Header{}}, nil
}

func TestUpdateCheckerLinkAcceptsOnlyTheServersOwnHTTPSHost(t *testing.T) {
	const github = "https://github.com/shukiv/selfcloud/releases/tag/v1.2.4"
	cases := []struct {
		name, server, download, want string
	}{
		{"same host", "https://drive.example.com", "https://drive.example.com/desktop", "https://drive.example.com/desktop"},
		{"same host, other case", "https://Drive.Example.com", "https://drive.EXAMPLE.com/desktop", "https://drive.EXAMPLE.com/desktop"},
		{"explicit default port", "https://drive.example.com", "https://drive.example.com:443/desktop", "https://drive.example.com:443/desktop"},
		{"same non-default port", "https://drive.example.com:8443", "https://drive.example.com:8443/d", "https://drive.example.com:8443/d"},
		{"another host", "https://drive.example.com", "https://evil.example/desktop", github},
		{"a sibling subdomain", "https://drive.example.com", "https://cdn.example.com/desktop", github},
		{"userinfo", "https://drive.example.com", "https://drive.example.com@evil.example/desktop", github},
		{"userinfo on the same host", "https://drive.example.com", "https://user:pw@drive.example.com/desktop", github},
		{"http", "https://drive.example.com", "http://drive.example.com/desktop", github},
		{"another port", "https://drive.example.com", "https://drive.example.com:8443/desktop", github},
		{"server on another port", "https://drive.example.com:8443", "https://drive.example.com/desktop", github},
		{"an IP when the server is a name", "https://drive.example.com", "https://203.0.113.7/desktop", github},
		{"empty", "https://drive.example.com", "", github},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"desktop_download_url": tc.download})
			if err != nil {
				t.Fatal(err)
			}
			c, _ := testChecker(t, tc.server, "1.2.3", nil)
			c.Client = &http.Client{Transport: infoTransport(body)}
			base, err := url.Parse(tc.server)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.link(context.Background(), base, "1.2.4"); got != tc.want {
				t.Errorf("link = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUpdateCheckerSameOrOlderIsQuiet(t *testing.T) {
	key := releasetest.NewKey(t)
	keys := []ssh.PublicKey{key.Public}
	for _, candidate := range []string{"1.2.3", "1.2.2", "1.1.9"} {
		t.Run(candidate, func(t *testing.T) {
			sums, sig := signedDesktop(t, key, candidate, "")
			srv := newReleaseServer(t, sums, sig, "")
			c, logs := testChecker(t, srv.URL, "1.2.3", keys)
			notice, err := c.Check(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if notice != nil {
				t.Fatalf("notice = %+v, want none", notice)
			}
			if len(*logs) != 0 {
				t.Errorf("logs = %v, want none", *logs)
			}
		})
	}
}

func TestUpdateCheckerDevelopmentBuildIsBelowItsRelease(t *testing.T) {
	key := releasetest.NewKey(t)
	keys := []ssh.PublicKey{key.Public}

	t.Run("the same release is older", func(t *testing.T) {
		sums, sig := signedDesktop(t, key, "1.2.3", "")
		srv := newReleaseServer(t, sums, sig, "")
		c, logs := testChecker(t, srv.URL, "1.2.3-dev.4", keys)
		notice, err := c.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if notice != nil {
			t.Fatalf("notice = %+v, want none for the release below its dev build", notice)
		}
		if len(*logs) != 0 {
			t.Errorf("logs = %v, want none", *logs)
		}
	})

	t.Run("the next release is newer", func(t *testing.T) {
		sums, sig := signedDesktop(t, key, "1.2.4", "")
		srv := newReleaseServer(t, sums, sig, "")
		c, _ := testChecker(t, srv.URL, "1.2.3-dev.4", keys)
		notice, err := c.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if notice == nil || notice.Version != "1.2.4" {
			t.Fatalf("notice = %+v, want 1.2.4", notice)
		}
	})
}

func TestUpdateCheckerBadSignatureIsQuietAndLogged(t *testing.T) {
	key := releasetest.NewKey(t)
	sums := desktopSums("1.2.4")
	sig := releasetest.Sign(t, key.Signer, sums, releasetest.Options{Namespace: release.DesktopNamespace, BadSignature: true})
	srv := newReleaseServer(t, sums, sig, "")
	c, logs := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})

	notice, err := c.Check(context.Background())
	if err == nil {
		t.Fatal("bad signature was accepted")
	}
	if notice != nil {
		t.Fatalf("notice = %+v, want none", notice)
	}
	if len(*logs) != 1 {
		t.Fatalf("logged %d lines, want exactly one: %v", len(*logs), *logs)
	}
}

// TestUpdateCheckerRejectsAClientNamespaceSignature is the end-to-end guard: the app's own check refuses a desktop
// SHA256SUMS signed under the client namespace, not only internal/release's verifier.
func TestUpdateCheckerRejectsAClientNamespaceSignature(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", release.ClientNamespace)
	srv := newReleaseServer(t, sums, sig, "")
	c, logs := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})

	notice, err := c.Check(context.Background())
	if err == nil {
		t.Fatal("a client-namespace signature was accepted")
	}
	if notice != nil {
		t.Fatalf("notice = %+v, want none", notice)
	}
	if len(*logs) != 1 {
		t.Fatalf("logged %d lines, want exactly one", len(*logs))
	}
}

func TestUpdateCheckerMalformedFileIsQuiet(t *testing.T) {
	key := releasetest.NewKey(t)
	sums := []byte("not a desktop release\n")
	sig := releasetest.Sign(t, key.Signer, sums, releasetest.Options{Namespace: release.DesktopNamespace})
	srv := newReleaseServer(t, sums, sig, "")
	c, logs := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})

	if notice, err := c.Check(context.Background()); err == nil || notice != nil {
		t.Fatalf("Check = %+v, %v; want a quiet failure", notice, err)
	}
	if len(*logs) != 1 {
		t.Errorf("logged %d lines, want one for the bad release file", len(*logs))
	}
}

func TestUpdateChecker404OnEitherFileIsQuiet(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	for _, missing := range []string{"/desktop/SHA256SUMS", "/desktop/SHA256SUMS.sig"} {
		t.Run(missing, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/desktop/SHA256SUMS", func(w http.ResponseWriter, req *http.Request) {
				if missing == "/desktop/SHA256SUMS" {
					http.NotFound(w, req)
					return
				}
				_, _ = w.Write(sums)
			})
			mux.HandleFunc("/desktop/SHA256SUMS.sig", func(w http.ResponseWriter, req *http.Request) {
				if missing == "/desktop/SHA256SUMS.sig" {
					http.NotFound(w, req)
					return
				}
				_, _ = w.Write(sig)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			c, logs := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})
			notice, err := c.Check(context.Background())
			if err == nil || notice != nil {
				t.Fatalf("Check = %+v, %v; want a quiet failure", notice, err)
			}
			if len(*logs) != 0 {
				t.Errorf("logs = %v, want none: a 404 is not a signature failure", *logs)
			}
		})
	}
}

func TestUpdateCheckerOversizedBodyIsQuiet(t *testing.T) {
	key := releasetest.NewKey(t)
	big := strings.Repeat("x", release.MaxSums+1)
	srv := newReleaseServer(t, []byte(big), []byte("sig"), "")
	c, _ := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})
	if notice, err := c.Check(context.Background()); err == nil || notice != nil {
		t.Fatalf("Check = %+v, %v; want the oversized file refused", notice, err)
	}
}

func TestUpdateCheckerDoesNotFollowARedirect(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	other := newReleaseServer(t, sums, sig, "")
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, other.URL+req.URL.Path, http.StatusFound)
	}))
	defer first.Close()

	c, _ := testChecker(t, first.URL, "1.2.3", []ssh.PublicKey{key.Public})
	if notice, err := c.Check(context.Background()); err == nil || notice != nil {
		t.Fatalf("Check = %+v, %v; want the redirect refused", notice, err)
	}
	if other.count() != 0 {
		t.Errorf("the other host received %d requests, want none", other.count())
	}
}

func TestUpdateCheckerRequestsCarryNoCredential(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, `{"desktop_download_url":"https://downloads.example/desktop"}`)
	c, _ := testChecker(t, srv.URL, "1.2.3", []ssh.PublicKey{key.Public})
	if _, err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.requests) != 3 {
		t.Fatalf("made %d requests, want three (two files and info)", len(srv.requests))
	}
	for _, req := range srv.requests {
		if req.Header.Get("User-Agent") != "Selfcloud-Desktop" {
			t.Errorf("%s User-Agent = %q", req.URL.Path, req.Header.Get("User-Agent"))
		}
		if got := req.Header.Get("Authorization"); got != "" {
			t.Errorf("%s carried Authorization %q", req.URL.Path, got)
		}
		if got := req.Header.Get("Cookie"); got != "" {
			t.Errorf("%s carried Cookie %q", req.URL.Path, got)
		}
	}
}

func TestUpdateCheckerWithoutKeysMakesNoRequest(t *testing.T) {
	srv := newReleaseServer(t, desktopSums("1.2.4"), []byte("sig"), "")
	c, _ := testChecker(t, srv.URL, "1.2.3", nil)
	if notice, err := c.Check(context.Background()); err != nil || notice != nil {
		t.Fatalf("Check = %+v, %v; want nil, nil", notice, err)
	}
	if srv.count() != 0 {
		t.Errorf("made %d requests without a key, want none", srv.count())
	}
}

func TestRandomJitterBounds(t *testing.T) {
	for i := 0; i < 1000; i++ {
		if d := randomJitter(); d < 0 || d >= updateMaxDelay {
			t.Fatalf("randomJitter = %v, want 0..%v", d, updateMaxDelay)
		}
	}
}

// writeConfig writes a desktop.json with the update setting, which nil leaves on.
func writeConfig(t *testing.T, path, server string, enabled *bool) {
	t.Helper()
	f := config.File{Version: 1, Server: server, Language: "en", Theme: "system", Mounts: []config.Mount{}, UpdateCheck: enabled}
	if err := config.Save(path, f); err != nil {
		t.Fatal(err)
	}
}

func boolPtr(v bool) *bool { return &v }

// testUpdates builds a service with an injected client, keys, version and sleeper.
func testUpdates(t *testing.T, path, server, version string, client *http.Client, keys []ssh.PublicKey, jitter time.Duration) *UpdateService {
	t.Helper()
	s := NewUpdates(path, nil)
	s.version = version
	s.client = client
	s.keys = func() ([]ssh.PublicKey, error) { return keys, nil }
	s.jitter = func() time.Duration { return jitter }
	s.signedIn = func(string) bool { return true }
	return s
}

// fakeSleeper simulates time: it records each wait and stops the run once total reaches stop.
func fakeSleeper(stop time.Duration, waits *[]time.Duration, onSleep func(int)) func(context.Context, time.Duration) bool {
	total := time.Duration(0)
	n := 0
	return func(_ context.Context, d time.Duration) bool {
		n++
		*waits = append(*waits, d)
		total += d
		if onSleep != nil {
			onSleep(n)
		}
		return total < stop
	}
}

func TestUpdateServiceMakesNoRequestsWhenOff(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, boolPtr(false))
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	s.sleep = fakeSleeper(24*time.Hour, waits, nil)

	s.run(context.Background())

	if srv.count() != 0 {
		t.Errorf("made %d requests while off, want none", srv.count())
	}
	if len(*waits) == 0 {
		t.Error("the schedule did not wait at all")
	}
}

func TestUpdateServiceChecksAtStartAndOnceADay(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	const jitter = 30 * time.Minute
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, jitter)
	s.sleep = fakeSleeper(72*time.Hour, waits, nil)

	s.run(context.Background())

	if got := srv.count(); got != 6 {
		t.Errorf("made %d release file requests over three days, want six (three checks)", got)
	}
	if len(*waits) != 3 {
		t.Fatalf("waited %d times, want three", len(*waits))
	}
	for i, d := range *waits {
		if want := updateInterval + jitter; d != want {
			t.Errorf("wait %d = %v, want %v", i, d, want)
		}
	}
	if notice := s.Notice(); notice == nil || notice.Version != "1.2.4" {
		t.Errorf("notice = %+v, want 1.2.4", notice)
	}
}

func TestUpdateServiceTurningTheCheckOnStartsIt(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, boolPtr(false))
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	s.sleep = fakeSleeper(5*time.Minute, waits, func(n int) {
		if n == 2 {
			writeConfig(t, path, srv.URL, boolPtr(true))
		}
	})

	s.run(context.Background())

	if srv.count() == 0 {
		t.Fatal("turning the check on did not make a request")
	}
	if notice := s.Notice(); notice == nil {
		t.Error("no notice after the check was turned on")
	}
}

func TestUpdateServiceTurningTheCheckOffClearsTheNotice(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	shown := false
	s.sleep = fakeSleeper(48*time.Hour, waits, func(n int) {
		if n == 1 {
			shown = s.Notice() != nil
			writeConfig(t, path, srv.URL, boolPtr(false))
		}
	})

	s.run(context.Background())

	if !shown {
		t.Error("the first check did not show a notice")
	}
	if notice := s.Notice(); notice != nil {
		t.Errorf("notice = %+v, want nil after the check was turned off", notice)
	}
}

func TestUpdateServiceDevelopmentVersionNeverChecks(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "dev", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	s.sleep = fakeSleeper(time.Minute, waits, nil)

	s.Start()
	if s.cancel != nil {
		t.Error("Start began a schedule for a dev build")
	}
	s.run(context.Background())

	if srv.count() != 0 {
		t.Errorf("a dev build made %d requests, want none", srv.count())
	}
}

func TestUpdateServiceChecksOnlyWhenSignedInToThatServer(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	signed := false
	s.signedIn = func(server string) bool { return signed && server == srv.URL }
	s.sleep = fakeSleeper(5*time.Minute, waits, func(n int) {
		if n == 1 {
			if srv.count() != 0 {
				t.Errorf("a typed-in server was asked %d times before sign-in, want none", srv.count())
			}
			signed = true
		}
	})

	s.run(context.Background())

	if got := srv.count(); got != 2 {
		t.Errorf("made %d release file requests, want two (one check after sign-in)", got)
	}
	if s.Notice() == nil {
		t.Error("no notice after sign-in")
	}
}

func TestUpdateServiceWithoutAnAuthSourceNeverChecks(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	s.signedIn = nil
	s.sleep = fakeSleeper(5*time.Minute, waits, nil)

	s.run(context.Background())

	if srv.count() != 0 {
		t.Errorf("made %d requests with no sign-in source, want none", srv.count())
	}
}

func TestUpdateServiceClearsTheNoticeBeforeCheckingAnotherServer(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	first := newReleaseServer(t, sums, sig, "")
	other := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, first.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, first.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	var shownBefore, atSecondCheck bool
	s.sleep = fakeSleeper(48*time.Hour, waits, func(n int) {
		if n == 1 {
			shownBefore = s.Notice() != nil
			writeConfig(t, path, other.URL, nil)
			// The next check on the other server sees what the UI would show at that moment.
			other.mu.Lock()
			other.onRequest = func() { atSecondCheck = s.Notice() != nil }
			other.mu.Unlock()
		}
	})

	s.run(context.Background())

	if !shownBefore {
		t.Fatal("the first check did not show a notice")
	}
	if other.count() == 0 {
		t.Fatal("the other server was never checked")
	}
	if atSecondCheck {
		t.Error("the old notice was still shown when the new server was asked")
	}
}

func TestUpdateServiceSigningOutClearsTheNotice(t *testing.T) {
	key := releasetest.NewKey(t)
	sums, sig := signedDesktop(t, key, "1.2.4", "")
	srv := newReleaseServer(t, sums, sig, "")
	path := filepath.Join(t.TempDir(), "desktop.json")
	writeConfig(t, path, srv.URL, nil)
	waits := &[]time.Duration{}
	s := testUpdates(t, path, srv.URL, "1.2.3", newUpdateClient(), []ssh.PublicKey{key.Public}, 0)
	signed := true
	s.signedIn = func(string) bool { return signed }
	s.sleep = fakeSleeper(48*time.Hour, waits, func(n int) {
		if n == 1 {
			signed = false
		}
	})

	s.run(context.Background())

	if notice := s.Notice(); notice != nil {
		t.Errorf("notice = %+v, want nil after sign-out", notice)
	}
}
