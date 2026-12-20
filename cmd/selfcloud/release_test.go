// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
	releasekeys "github.com/shukiv/selfcloud/release"
)

// releaseSet writes a release set signed by k into a new directory, and k's public key into a keys file.
func releaseSet(t *testing.T, k releasetest.Key, n int) (dir, keys string) {
	t.Helper()
	dir = t.TempDir()
	amd64, arm64 := []byte("amd64 client"), []byte("arm64 client")
	sums := releasetest.Sums(n, amd64, arm64)
	for name, b := range map[string][]byte{
		"selfcloud_linux_amd64": amd64,
		"selfcloud_linux_arm64": arm64,
		"SHA256SUMS":            sums,
		"SHA256SUMS.sig":        releasetest.Sign(t, k.Signer, sums, releasetest.Options{}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keys = filepath.Join(t.TempDir(), "keys.pub")
	if err := os.WriteFile(keys, []byte("# test key\n"+k.Line()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, keys
}

func TestReleaseVerifyAcceptsAGoodSet(t *testing.T) {
	dir, keys := releaseSet(t, releasetest.NewKey(t), 7)
	for _, args := range [][]string{
		{"release", "verify", dir, "--keys", keys},
		{"release", "verify", "--keys", keys, dir},
		{"release", "verify", dir, "--keys", keys, "--number", "7"},
	} {
		code, out, errOut := runCmd(t, args...)
		if code != 0 || errOut != "" {
			t.Errorf("%v = %d, stderr %q", args[3:], code, errOut)
		}
		if want := "release 7 commit " + releasetest.Commit + "\n"; out != want {
			t.Errorf("%v stdout = %q, want %q", args[3:], out, want)
		}
	}
}

func TestReleaseVerifyRefusals(t *testing.T) {
	k := releasetest.NewKey(t)
	builtInReason := "no release key built in"
	if len(releasekeys.Keys()) > 0 {
		// A tagged build has keys, but none signed this test's set.
		builtInReason = "the signature is by a key this program does not trust"
	}
	cases := map[string]struct {
		change func(t *testing.T, dir, keys string) []string
		why    string
	}{
		"another release number": {func(t *testing.T, dir, keys string) []string {
			return []string{"--keys", keys, "--number", "8"}
		}, "not release 8"},
		"the built-in keys": {func(t *testing.T, dir, keys string) []string {
			return nil
		}, builtInReason},
		"a key that did not sign it": {func(t *testing.T, dir, keys string) []string {
			other := filepath.Join(t.TempDir(), "other.pub")
			if err := os.WriteFile(other, []byte(releasetest.NewKey(t).Line()), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", other}
		}, "does not trust"},
		"a keys file with no key": {func(t *testing.T, dir, keys string) []string {
			empty := filepath.Join(t.TempDir(), "empty.pub")
			if err := os.WriteFile(empty, []byte("# none\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", empty}
		}, "no key"},
		"a keys file with an option": {func(t *testing.T, dir, keys string) []string {
			bad := filepath.Join(t.TempDir(), "bad.pub")
			if err := os.WriteFile(bad, []byte("cert-authority "+k.Line()), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", bad}
		}, "release keys, line 1"},
		"a binary that does not match": {func(t *testing.T, dir, keys string) []string {
			if err := os.WriteFile(filepath.Join(dir, "selfcloud_linux_arm64"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", keys}
		}, "selfcloud_linux_arm64 does not match"},
		"a missing binary": {func(t *testing.T, dir, keys string) []string {
			if err := os.Remove(filepath.Join(dir, "selfcloud_linux_amd64")); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", keys}
		}, "selfcloud_linux_amd64:"},
		"a missing signature": {func(t *testing.T, dir, keys string) []string {
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS.sig")); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", keys}
		}, "SHA256SUMS.sig:"},
		"sums changed after signing": {func(t *testing.T, dir, keys string) []string {
			b, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
			if err != nil {
				t.Fatal(err)
			}
			changed := strings.Replace(string(b), "release 7 ", "release 9 ", 1)
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			return []string{"--keys", keys}
		}, "does not match the file"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, keys := releaseSet(t, k, 7)
			args := append([]string{"release", "verify", dir}, c.change(t, dir, keys)...)
			code, out, errOut := runCmd(t, args...)
			if code != exitcode.CheckFailed {
				t.Errorf("exit %d, want %d; stderr %q", code, exitcode.CheckFailed, errOut)
			}
			if out != "" {
				t.Errorf("stdout = %q", out)
			}
			if !strings.HasPrefix(errOut, "selfcloud release verify: ") || !strings.Contains(errOut, c.why) {
				t.Errorf("stderr = %q, want the reason %q", errOut, c.why)
			}
		})
	}
}

func TestReleaseVerifyUsage(t *testing.T) {
	dir, keys := releaseSet(t, releasetest.NewKey(t), 7)
	for _, args := range [][]string{
		{"release"},
		{"release", "sign", dir},
		{"release", "verify"},
		{"release", "verify", dir, dir},
		{"release", "verify", dir, "--keys", keys, "--number", "0"},
		{"release", "verify", dir, "--keys", keys, "--number", "07"},
		{"release", "verify", dir, "--keys", keys, "--number", "x"},
		{"release", "verify", dir, "--bogus"},
	} {
		code, out, _ := runCmd(t, args...)
		if code != exitcode.Usage || out != "" {
			t.Errorf("%v = %d, stdout %q; want %d", args, code, out, exitcode.Usage)
		}
	}
	code, out, errOut := runCmd(t, "help", "release")
	if code != 0 || out != releaseHelp || errOut != "" {
		t.Errorf("help release = %d %q %q", code, out, errOut)
	}
	if !strings.Contains(usage, "release verify DIR") {
		t.Error("the usage text does not list release verify")
	}
}
