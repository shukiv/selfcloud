// SPDX-License-Identifier: AGPL-3.0-or-later

package update

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
	"github.com/shukiv/selfcloud/internal/version"
)

const oldScript = "#!/bin/sh\necho OLDBUILD\n"

// setKeys makes this program a client with keys (none: keyless) that is release mine.
func setKeys(t *testing.T, keys []ssh.PublicKey, mine int) {
	t.Helper()
	oldKeys, oldMine := releaseKeys, thisRelease
	releaseKeys, thisRelease = keys, mine
	t.Cleanup(func() { releaseKeys, thisRelease = oldKeys, oldMine })
}

// signedServer offers release n of binary for amd64, signed by k with o.
func signedServer(t *testing.T, k releasetest.Key, n int, binary []byte, o releasetest.Options) *cliServer {
	t.Helper()
	sums := releasetest.Sums(n, binary, []byte("an arm64 build"))
	return startCLIServer(t, &cliServer{sums: sums, binary: binary, sig: releasetest.Sign(t, k.Signer, sums, o)})
}

// keyedClient sets up linux/amd64 and this program, holding content, as release mine that trusts k.
func keyedClient(t *testing.T, k releasetest.Key, mine int, content string) string {
	t.Helper()
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setKeys(t, []ssh.PublicKey{k.Public}, mine)
	exe := writeExecutable(t, t.TempDir(), content)
	setExecutable(t, exe)
	return exe
}

func unchanged(t *testing.T, exe, content string) {
	t.Helper()
	if got, err := os.ReadFile(exe); err != nil || string(got) != content {
		t.Errorf("this program changed: %q, %v", got, err)
	}
}

// jsonEquals reports whether out is the JSON document want.
func jsonEquals(t *testing.T, out string, want map[string]any) bool {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v: %q", err, out)
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	return bytes.Equal(wantJSON, gotJSON)
}

func TestKeyedClientWithoutReleaseNumberRefusesUpdate(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 0, oldScript)
	srv := signedServer(t, k, 3, []byte(testScript), releasetest.Options{})
	want := "update: this program has no release number, so it cannot tell a newer release from an older one. " +
		"Reinstall it with its own key: curl -fsSL '" + srv.URL + "/install.sh' | SELFCLOUD_RELEASE_KEY='" +
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.Public))) + "' sh\n"
	for _, flags := range [][]string{nil, {"--check"}, {"--json"}, {"--check", "--json"}} {
		code, out, errOut := runUpdate(t, append(flags, "--url", srv.URL)...)
		if code != exitcode.CheckFailed || out != "" || errOut != want {
			t.Errorf("update %v = %d %q %q, want 5, empty stdout and %q", flags, code, out, errOut, want)
		}
	}
	if paths := srv.recorded(); len(paths) != 0 {
		t.Errorf("update made %d requests: %v", len(paths), paths)
	}
	unchanged(t, exe, oldScript)
}

func TestKeyedNoticeWithoutReleaseNumberCachesRefusal(t *testing.T) {
	k := releasetest.NewKey(t)
	keyedClient(t, k, 0, oldScript)
	setTerminal(t, true)
	at := time.Now()
	setNow(t, at)
	srv := signedServer(t, k, 3, []byte(testScript), releasetest.Options{})
	saveProfile(t, srv.URL, "scd_0123456789abcdef")
	wg := waitNotice(t)
	var out, errOut bytes.Buffer
	finish := StartNotice(nil, &out, &errOut, true)
	wg.Wait()
	finish()
	if out.Len() != 0 || errOut.Len() != 0 {
		t.Errorf("notice printed %q %q", out.String(), errOut.String())
	}
	if paths := srv.recorded(); len(paths) != 0 {
		t.Errorf("notice made %d requests: %v", len(paths), paths)
	}
	if e, ok := readCache(); !ok || e.Server != srv.URL || !e.CheckedAt.Equal(at) || e.UpdateAvailable {
		t.Errorf("expected a cached refusal, got %+v, ok = %v", e, ok)
	}
}

func TestKeyedNewerReleaseInstalls(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 3, oldScript)
	binary := []byte(testScript)
	srv := signedServer(t, k, 4, binary, releasetest.Options{})

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "updated " + version.Version + " → NEWVERSION\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want nothing from a keyed client", errOut)
	}
	if got, err := os.ReadFile(exe); err != nil || !bytes.Equal(got, binary) {
		t.Errorf("replaced file = %q, %v", got, err)
	}
	if !srv.hasPath("/cli/SHA256SUMS.sig") {
		t.Error("the signature was not read")
	}
}

func TestKeyedNewerReleaseCheck(t *testing.T) {
	k := releasetest.NewKey(t)
	keyedClient(t, k, 3, oldScript)
	srv := signedServer(t, k, 4, []byte(testScript), releasetest.Options{})

	code, out, errOut := runUpdate(t, "--check", "--url", srv.URL)
	if code != exitcode.UpdateAvailable {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "an update is available: selfcloud update\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	code, out, _ = runUpdate(t, "--check", "--json", "--url", srv.URL)
	if code != exitcode.UpdateAvailable || !jsonEquals(t, out, map[string]any{"update_available": true}) {
		t.Errorf("--check --json = %d %q", code, out)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("--check downloaded the binary")
	}
}

func TestKeyedSameReleaseSameHashIsUpToDate(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 4, testScript)
	srv := signedServer(t, k, 4, []byte(testScript), releasetest.Options{})

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 || out != "already up to date ("+version.Version+")\n" || errOut != "" {
		t.Errorf("update = %d %q %q", code, out, errOut)
	}
	code, out, errOut = runUpdate(t, "--check", "--url", srv.URL)
	if code != 0 || out != "up to date ("+version.Version+")\n" || errOut != "" {
		t.Errorf("update --check = %d %q %q", code, out, errOut)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested")
	}
	unchanged(t, exe, testScript)
}

func TestKeyedOlderReleaseIsKept(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 5, oldScript)
	srv := signedServer(t, k, 3, []byte(testScript), releasetest.Options{})

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "the server offers an older release (3); this program is release 5: kept\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	code, out, _ = runUpdate(t, "--check", "--url", srv.URL)
	if want := "the server offers an older release (3); this program is release 5\n"; code != 0 || out != want {
		t.Errorf("--check = %d %q, want 0 %q", code, out, want)
	}
	code, out, _ = runUpdate(t, "--check", "--json", "--url", srv.URL)
	if code != 0 || !jsonEquals(t, out, map[string]any{"update_available": false, "older_release": 3}) {
		t.Errorf("--check --json = %d %q", code, out)
	}
	code, out, _ = runUpdate(t, "--json", "--url", srv.URL)
	if code != 0 || !jsonEquals(t, out, map[string]any{"updated": false, "version": version.Version, "older_release": 3}) {
		t.Errorf("--json = %d %q", code, out)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("an older release was downloaded")
	}
	unchanged(t, exe, oldScript)
}

func TestKeyedSameReleaseOtherHashIsRefused(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 4, oldScript)
	srv := signedServer(t, k, 4, []byte(testScript), releasetest.Options{})

	for _, args := range [][]string{{"--url", srv.URL}, {"--check", "--url", srv.URL}} {
		code, out, errOut := runUpdate(t, args...)
		if code != exitcode.CheckFailed {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
		if out != "" {
			t.Errorf("%v: stdout = %q", args, out)
		}
		if want := "update: the server offers release 4, which this program is, with another checksum: refused\n"; errOut != want {
			t.Errorf("%v: stderr = %q, want %q", args, errOut, want)
		}
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested")
	}
	unchanged(t, exe, oldScript)
}

func TestKeyedUnsignedServerIsRefused(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 3, oldScript)
	binary := []byte(testScript)
	srv := newCLIServer(t, releasetest.Sums(4, binary, []byte("x")), binary)

	for _, args := range [][]string{{"--url", srv.URL}, {"--check", "--url", srv.URL}} {
		code, out, errOut := runUpdate(t, args...)
		if code != exitcode.CheckFailed {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
		if out != "" {
			t.Errorf("%v: stdout = %q", args, out)
		}
		want := "update: this server's client is not signed, and this program installs only signed releases. " +
			"The server's administrator must serve a signed release; this program stays as it is\n"
		if errOut != want {
			t.Errorf("%v: stderr = %q, want %q", args, errOut, want)
		}
		if strings.Contains(errOut, "install.sh") {
			t.Errorf("%v: stderr advises install.sh: %q", args, errOut)
		}
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested")
	}
	unchanged(t, exe, oldScript)
}

func TestKeyedBadSetsAreRefused(t *testing.T) {
	k := releasetest.NewKey(t)
	binary := []byte(testScript)
	cases := map[string]func(t *testing.T) *cliServer{
		"unknown key": func(t *testing.T) *cliServer {
			return signedServer(t, releasetest.NewKey(t), 4, binary, releasetest.Options{})
		},
		"bad signature": func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{BadSignature: true})
		},
		"the desktop namespace": func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{Namespace: "selfcloud-desktop-release"})
		},
		"sums without the header": func(t *testing.T) *cliServer {
			sums := []byte(releasetest.Hash(binary) + "  selfcloud_linux_amd64\n" +
				releasetest.Hash([]byte("x")) + "  selfcloud_linux_arm64\n")
			return startCLIServer(t, &cliServer{sums: sums, binary: binary,
				sig: releasetest.Sign(t, k.Signer, sums, releasetest.Options{})})
		},
		"sums changed after signing": func(t *testing.T) *cliServer {
			sig := releasetest.Sign(t, k.Signer, releasetest.Sums(4, binary, []byte("x")), releasetest.Options{})
			return startCLIServer(t, &cliServer{sums: releasetest.Sums(5, binary, []byte("x")), binary: binary, sig: sig})
		},
		"an empty signature": func(t *testing.T) *cliServer {
			return startCLIServer(t, &cliServer{sums: releasetest.Sums(4, binary, []byte("x")), binary: binary,
				sig: []byte{}})
		},
	}
	for name, server := range cases {
		t.Run(name, func(t *testing.T) {
			exe := keyedClient(t, k, 3, oldScript)
			srv := server(t)
			for _, args := range [][]string{{"--url", srv.URL}, {"--check", "--url", srv.URL}} {
				code, out, errOut := runUpdate(t, args...)
				if code != exitcode.CheckFailed {
					t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
				}
				if out != "" {
					t.Errorf("%v: stdout = %q", args, out)
				}
				if !strings.HasPrefix(errOut, "update: the server's client release is refused: ") ||
					strings.Count(errOut, "\n") != 1 {
					t.Errorf("%v: stderr = %q", args, errOut)
				}
			}
			if srv.hasPath("/cli/selfcloud_linux_amd64") {
				t.Error("the binary was requested")
			}
			unchanged(t, exe, oldScript)
		})
	}
}

func TestKeyedFailedSignatureRequestIsNotKeyless(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 3, oldScript)
	binary := []byte(testScript)
	srv := startCLIServer(t, &cliServer{sums: releasetest.Sums(4, binary, []byte("x")), binary: binary, sigFails: true})

	code, out, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.Failed {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if strings.Contains(errOut, keylessNote) {
		t.Errorf("stderr = %q", errOut)
	}
	if srv.hasPath("/cli/selfcloud_linux_amd64") {
		t.Error("the binary was requested after the signature request failed")
	}
	unchanged(t, exe, oldScript)
}

func TestKeyedDownloadMustMatchTheSignedHash(t *testing.T) {
	k := releasetest.NewKey(t)
	exe := keyedClient(t, k, 3, oldScript)
	sums := releasetest.Sums(4, []byte(testScript), []byte("x"))
	srv := startCLIServer(t, &cliServer{sums: sums, binary: []byte("#!/bin/sh\necho OTHER\n"),
		sig: releasetest.Sign(t, k.Signer, sums, releasetest.Options{})})

	code, _, errOut := runUpdate(t, "--url", srv.URL)
	if code != exitcode.CheckFailed {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if want := "update: the downloaded client does not match the server's checksum\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	unchanged(t, exe, oldScript)
}

func TestKeylessClientReadsNoSignature(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	exe := writeExecutable(t, t.TempDir(), oldScript)
	setExecutable(t, exe)
	binary := []byte(testScript)
	// A signed set: the keyless client takes it on the checksums alone, as it did before signed releases.
	srv := signedServer(t, releasetest.NewKey(t), 4, binary, releasetest.Options{})

	code, out, errOut := runUpdate(t, "--check", "--url", srv.URL)
	if code != exitcode.UpdateAvailable || out != "an update is available: selfcloud update\n" {
		t.Errorf("--check = %d %q", code, out)
	}
	if errOut != keylessNote+"\n" {
		t.Errorf("stderr = %q, want the keyless note", errOut)
	}
	code, _, errOut = runUpdate(t, "--url", srv.URL)
	if code != 0 || errOut != keylessNote+"\n" {
		t.Errorf("update = %d, stderr %q", code, errOut)
	}
	if srv.hasPath("/cli/SHA256SUMS.sig") {
		t.Error("a keyless client read the signature")
	}
	if got, err := os.ReadFile(exe); err != nil || !bytes.Equal(got, binary) {
		t.Errorf("replaced file = %q, %v", got, err)
	}
}

// waitNotice makes finish wait for the whole background check, so a loaded machine cannot turn a notice into silence.
func waitNotice(t *testing.T) *sync.WaitGroup {
	t.Helper()
	var wg sync.WaitGroup
	wg.Add(1)
	noticeEnded = wg.Done
	t.Cleanup(func() { noticeEnded = nil })
	return &wg
}

func TestKeyedNotice(t *testing.T) {
	k := releasetest.NewKey(t)
	binary := []byte(testScript)
	cases := []struct {
		name   string
		mine   int
		server func(t *testing.T) *cliServer
		notice bool
	}{
		{"a newer signed release", 3, func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{})
		}, true},
		{"an older signed release", 5, func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{})
		}, false},
		{"the same release with another hash", 4, func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{})
		}, false},
		{"an unsigned set", 3, func(t *testing.T) *cliServer {
			return newCLIServer(t, releasetest.Sums(4, binary, []byte("x")), binary)
		}, false},
		{"a bad signature", 3, func(t *testing.T) *cliServer {
			return signedServer(t, k, 4, binary, releasetest.Options{BadSignature: true})
		}, false},
		{"an unknown key", 3, func(t *testing.T) *cliServer {
			return signedServer(t, releasetest.NewKey(t), 4, binary, releasetest.Options{})
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			keyedClient(t, k, c.mine, oldScript)
			setTerminal(t, true)
			setNow(t, time.Now())
			srv := c.server(t)
			saveProfile(t, srv.URL, "scd_0123456789abcdef")
			wg := waitNotice(t)

			var out, errOut bytes.Buffer
			finish := StartNotice(nil, &out, &errOut, true)
			wg.Wait()
			finish()
			want := ""
			if c.notice {
				want = "A newer client is available: selfcloud update\n"
			}
			if errOut.String() != want {
				t.Errorf("stderr = %q, want %q", errOut.String(), want)
			}
			if !srv.hasPath("/cli/SHA256SUMS.sig") {
				t.Error("a keyed client's notice did not read the signature")
			}
			if srv.hasPath("/cli/selfcloud_linux_amd64") {
				t.Error("the notice downloaded the binary")
			}
		})
	}
}

func TestKeylessNoticeReadsNoSignature(t *testing.T) {
	isolateUpdate(t)
	setPlatform(t, "linux", "amd64")
	setTerminal(t, true)
	setNow(t, time.Now())
	setExecutable(t, writeExecutable(t, t.TempDir(), oldScript))
	srv := signedServer(t, releasetest.NewKey(t), 4, []byte(testScript), releasetest.Options{})
	saveProfile(t, srv.URL, "scd_0123456789abcdef")
	wg := waitNotice(t)

	var out, errOut bytes.Buffer
	finish := StartNotice(nil, &out, &errOut, true)
	wg.Wait()
	finish()
	if want := "A newer client is available: selfcloud update\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if srv.hasPath("/cli/SHA256SUMS.sig") {
		t.Error("a keyless notice read the signature")
	}
}

// A keyed client with no release number names this server's install.sh and the program's own key, pinned.
func TestNoReleaseNumberMessageCarriesKeyAndServer(t *testing.T) {
	k := releasetest.NewKey(t)
	keyedClient(t, k, 0, oldScript)
	srv := signedServer(t, k, 3, []byte(testScript), releasetest.Options{})
	_, _, errOut := runUpdate(t, "--url", srv.URL)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.Public)))
	for _, part := range []string{line, srv.URL + "/install.sh", "SELFCLOUD_RELEASE_KEY="} {
		if !strings.Contains(errOut, part) {
			t.Errorf("stderr %q lacks %q", errOut, part)
		}
	}
}

// Hostile base URLs stay inside one quoted word; a quote in one closes the word, is escaped, and reopens it.
func TestInstallCommandQuotesHostileBase(t *testing.T) {
	k := releasetest.NewKey(t)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.Public)))
	for _, tc := range []struct {
		name, base string
		keys       []ssh.PublicKey
		want       string
	}{
		{"semicolon", "https://x.example/;id", nil, "curl -fsSL 'https://x.example/;id/install.sh' | sh"},
		{"dollar", "https://x.example/$HOME", nil, "curl -fsSL 'https://x.example/$HOME/install.sh' | sh"},
		{"subst", "https://x.example/a%20$(id)", nil, "curl -fsSL 'https://x.example/a%20$(id)/install.sh' | sh"},
		{"quote", "https://x.example/it's", nil, `curl -fsSL 'https://x.example/it'\''s/install.sh' | sh`},
		{"all keyed", "https://x.example/a;b$HOME/it's", []ssh.PublicKey{k.Public},
			`curl -fsSL 'https://x.example/a;b$HOME/it'\''s/install.sh' | SELFCLOUD_RELEASE_KEY='` + key + `' sh`},
	} {
		if got := installCommand(tc.base, tc.keys); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Both advice lines keep a hostile base in one quoted word; only a keyed client pins its key.
func TestAdviceLinesQuoteHostileBase(t *testing.T) {
	k := releasetest.NewKey(t)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.Public)))
	base := "https://x.example/a;b$HOME/it's"
	q := `'https://x.example/a;b$HOME/it'\''s'`
	qi := `'https://x.example/a;b$HOME/it'\''s/install.sh'`
	keyed := []ssh.PublicKey{k.Public}

	wantNo := "this program has no release number, so it cannot tell a newer release from an older one. " +
		"Reinstall it with its own key: curl -fsSL " + qi + " | SELFCLOUD_RELEASE_KEY='" + key + "' sh"
	if got := noReleaseMessage(base, keyed); got != wantNo {
		t.Errorf("no release: %q, want %q", got, wantNo)
	}
	wantKeyed := "cannot write /opt/bin: run sudo selfcloud update --url " + q + ", or run curl -fsSL " + qi +
		" | SELFCLOUD_RELEASE_KEY='" + key + "' sh"
	if got := cannotWriteMessage("/opt/bin", base, keyed); got != wantKeyed {
		t.Errorf("keyed cannot write: %q, want %q", got, wantKeyed)
	}
	wantKeyless := "cannot write /opt/bin: run sudo selfcloud update --url " + q + ", or run curl -fsSL " + qi + " | sh"
	got := cannotWriteMessage("/opt/bin", base, nil)
	if got != wantKeyless || strings.Contains(got, "SELFCLOUD_RELEASE_KEY") {
		t.Errorf("keyless cannot write: %q, want %q", got, wantKeyless)
	}
}
