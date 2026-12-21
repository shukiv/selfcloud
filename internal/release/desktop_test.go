// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

// desktopFiles is one small fake package for each name a desktop release lists.
func desktopFiles(version string) map[string][]byte {
	files := map[string][]byte{}
	for i, name := range DesktopNames(version) {
		files[name] = []byte(fmt.Sprintf("desktop package %d: %s", i, name))
	}
	return files
}

// desktopSums builds a release's SHA256SUMS from files, in the order DesktopNames gives.
func desktopSums(version string, files map[string][]byte) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# selfcloud desktop release %s commit %s\n", version, releasetest.Commit)
	for _, name := range DesktopNames(version) {
		fmt.Fprintf(&b, "%s  %s\n", releasetest.Hash(files[name]), name)
	}
	return []byte(b.String())
}

// wantDesktopRefused checks that VerifyDesktop refuses sums with an error that names why.
func wantDesktopRefused(t *testing.T, sums, sig []byte, keys []ssh.PublicKey, why string) {
	t.Helper()
	rel, err := VerifyDesktop(sums, sig, keys)
	if err == nil {
		t.Fatalf("VerifyDesktop accepted it: %+v", rel)
	}
	if !strings.Contains(err.Error(), why) {
		t.Errorf("VerifyDesktop error = %q, want it to say %q", err, why)
	}
	if rel != (DesktopRelease{}) {
		t.Errorf("a refusal returned a release: %+v", rel)
	}
}

func TestDesktopNames(t *testing.T) {
	want := []string{
		"selfcloud-desktop_1.2.3_linux_amd64.AppImage",
		"selfcloud-desktop_1.2.3_linux_amd64.deb",
		"selfcloud-desktop_1.2.3_windows_amd64.exe",
		"selfcloud-desktop_1.2.3_windows_amd64_setup.exe",
	}
	got := DesktopNames("1.2.3")
	if len(got) != len(want) {
		t.Fatalf("DesktopNames = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("DesktopNames[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestVerifyDesktopAcceptsAGoodSet(t *testing.T) {
	k := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	files := desktopFiles("1.2.3")
	sums := desktopSums("1.2.3", files)
	sig := releasetest.Sign(t, k.Signer, sums, releasetest.Options{Namespace: DesktopNamespace})
	rel, err := VerifyDesktop(sums, sig, []ssh.PublicKey{other.Public, k.Public})
	if err != nil {
		t.Fatalf("VerifyDesktop: %v", err)
	}
	if want := (DesktopRelease{Version: "1.2.3", Commit: releasetest.Commit}); rel != want {
		t.Errorf("DesktopRelease = %+v, want %+v", rel, want)
	}
	_, hashes, err := ParseDesktopSums(sums)
	if err != nil {
		t.Fatalf("ParseDesktopSums: %v", err)
	}
	for _, name := range DesktopNames("1.2.3") {
		if hashes[name] != releasetest.Hash(files[name]) {
			t.Errorf("hash of %s = %q", name, hashes[name])
		}
	}
}

func TestDesktopNamespaceIsolation(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	desktop := desktopSums("1.2.3", desktopFiles("1.2.3"))
	t.Run("a desktop set signed as a client is refused", func(t *testing.T) {
		sig := releasetest.Sign(t, k.Signer, desktop, releasetest.Options{Namespace: ClientNamespace})
		wantDesktopRefused(t, desktop, sig, keys, "namespace")
	})
	t.Run("a client set signed as a desktop is refused", func(t *testing.T) {
		client := validSums()
		sig := releasetest.Sign(t, k.Signer, client, releasetest.Options{Namespace: DesktopNamespace})
		if _, err := Verify(client, sig, keys); err == nil || !strings.Contains(err.Error(), "namespace") {
			t.Errorf("Verify error = %v, want a namespace refusal", err)
		}
	})
}

func TestVerifyDesktopRefusesSignatureFaults(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	sums := desktopSums("1.2.3", desktopFiles("1.2.3"))
	sign := func(o releasetest.Options) []byte {
		o.Namespace = DesktopNamespace
		return releasetest.Sign(t, k.Signer, sums, o)
	}
	t.Run("wrong key", func(t *testing.T) {
		other := releasetest.NewKey(t)
		wantDesktopRefused(t, sums, releasetest.Sign(t, other.Signer, sums,
			releasetest.Options{Namespace: DesktopNamespace}), keys, "does not trust")
	})
	t.Run("tampered sums", func(t *testing.T) {
		sig := sign(releasetest.Options{})
		changed := append([]byte{}, sums...)
		changed[len(changed)-30] ^= 1
		wantDesktopRefused(t, changed, sig, keys, "does not match")
	})
}

func TestParseDesktopSumsRefusesBadShapes(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	files := desktopFiles("1.2.3")
	names := DesktopNames("1.2.3")
	hashOf := func(name string) string { return releasetest.Hash(files[name]) }
	header := func(version string) string {
		return "# selfcloud desktop release " + version + " commit " + releasetest.Commit + "\n"
	}
	good := string(desktopSums("1.2.3", files))
	line := func(name string) string { return hashOf(name) + "  " + name + "\n" }
	otherVersion := DesktopNames("1.2.4")

	cases := map[string]struct{ sums, why string }{
		"four lines": {header("1.2.3") + line(names[0]) + line(names[1]) + line(names[2]), "five lines"},
		"six lines": {good + releasetest.Hash([]byte("extra")) + "  extra\n" + releasetest.Hash([]byte("more")) + "  more\n",
			"five lines"},
		"a duplicate name": {header("1.2.3") + line(names[0]) + line(names[1]) + line(names[0]) + line(names[3]),
			"twice"},
		"a name of another version": {header("1.2.3") + line(names[0]) + line(names[1]) + line(names[2]) +
			releasetest.Hash([]byte("x")) + "  " + otherVersion[3] + "\n", "not one of this version"},
		"an unknown name": {header("1.2.3") + line(names[0]) + line(names[1]) + line(names[2]) +
			releasetest.Hash(files[names[2]]) + "  selfcloud-desktop_1.2.3_linux_amd64.rpm\n", "not one of this version"},
		"a carriage return": {strings.ReplaceAll(good, "\n", "\r\n"), "carriage return"},
		"no final newline":  {strings.TrimSuffix(good, "\n"), "newline"},
		"a suffix on the version": {header("1.2.3-dev.4") +
			line(names[0]) + line(names[1]) + line(names[2]) + line(names[3]), "desktop release header"},
		"a leading zero": {header("01.2.3") + line(names[0]) + line(names[1]) + line(names[2]) + line(names[3]), "desktop release header"},
		"- a version field above 65535": {header("1.2.65536") + line(names[0]) + line(names[1]) + line(names[2]) +
			line(names[3]), "65535"},
		"an upper-case hash": {header("1.2.3") + strings.ToUpper(hashOf(names[0])) + "  " + names[0] + "\n" +
			line(names[1]) + line(names[2]) + line(names[3]), "not a desktop checksum"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sums := []byte(c.sums)
			sig := releasetest.Sign(t, k.Signer, sums, releasetest.Options{Namespace: DesktopNamespace})
			wantDesktopRefused(t, sums, sig, keys, c.why)
		})
	}
}

func TestParseDesktopSumsEitherOrder(t *testing.T) {
	files := desktopFiles("1.2.3")
	names := DesktopNames("1.2.3")
	sums := "# selfcloud desktop release 1.2.3 commit " + releasetest.Commit + "\n"
	for i := len(names) - 1; i >= 0; i-- {
		sums += releasetest.Hash(files[names[i]]) + "  " + names[i] + "\n"
	}
	rel, hashes, err := ParseDesktopSums([]byte(sums))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "1.2.3" || len(hashes) != len(names) {
		t.Errorf("ParseDesktopSums = %+v %v", rel, hashes)
	}
}

func TestDesktopSumsBounds(t *testing.T) {
	k := releasetest.NewKey(t)
	keys := []ssh.PublicKey{k.Public}
	files := desktopFiles("1.2.3")
	sums := desktopSums("1.2.3", files)
	sig := releasetest.Sign(t, k.Signer, sums, releasetest.Options{Namespace: DesktopNamespace})
	rel, err := VerifyDesktop(sums, sig, keys)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "1.2.3" {
		t.Errorf("release = %+v", rel)
	}

	longSums := append(append([]byte{}, sums...), strings.Repeat("x", MaxSums+1-len(sums))...)
	wantDesktopRefused(t, longSums, releasetest.Sign(t, k.Signer, longSums,
		releasetest.Options{Namespace: DesktopNamespace}), keys, "SHA256SUMS is too long")
	longSig := append(append([]byte{}, sig...), strings.Repeat("\n", MaxSig+1-len(sig))...)
	wantDesktopRefused(t, sums, longSig, keys, "signature is too long")
}
