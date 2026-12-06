// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

const testAdminKey = "sc_admin_TESTKEY_0123456789abcdefghijklmnopqrstuvwxyz"

// hostOf is the host the banner names for the fake server.
func hostOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

// accountKeyEnv points the shell at an account key through the environment, with no profile.
func accountKeyEnv(t *testing.T, token string) {
	t.Helper()
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", token)
}

func whoamiAnswer(kind, user, account, key string) map[string]any {
	out := map[string]any{"kind": kind, "scoped": false, "user": nil, "account": nil, "key": nil}
	if user != "" {
		out["user"] = map[string]any{"id": "usr_a", "name": user, "role": "member"}
	}
	if account != "" {
		out["account"] = map[string]any{"id": "acc_a", "name": account}
	}
	if key != "" {
		out["key"] = map[string]any{"id": "key_a", "name": key}
	}
	return out
}

func TestBannerNamesTheUser(t *testing.T) {
	f := newFakeDrive(t)
	f.whoami = whoamiAnswer("user", "Ann", "Acme", "")
	deviceProfile(t, f.srv.URL)
	_, out, _ := runShell(t, "")
	want := hostOf(t, f.srv.URL) + ", signed in as Ann. Type help for commands."
	if !strings.Contains(out, want) {
		t.Errorf("banner %q lacks %q", out, want)
	}
}

func TestBannerNamesTheAccountKey(t *testing.T) {
	f := newFakeDrive(t)
	f.whoami = whoamiAnswer("account_key", "", "Acme", "deploy")
	accountKeyEnv(t, testAccountKey)
	_, out, _ := runShell(t, "", "--url", f.srv.URL)
	want := hostOf(t, f.srv.URL) + ", signed in with the account key deploy. Type help for commands."
	if !strings.Contains(out, want) {
		t.Errorf("banner %q lacks %q", out, want)
	}
}

func TestBannerNamesTheAdminKey(t *testing.T) {
	f := newFakeDrive(t)
	f.whoami = whoamiAnswer("admin_key", "", "", "root")
	accountKeyEnv(t, testAdminKey)
	_, out, _ := runShell(t, "", "--url", f.srv.URL)
	want := hostOf(t, f.srv.URL) + ", signed in with the admin key root. Type help for commands."
	if !strings.Contains(out, want) {
		t.Errorf("banner %q lacks %q", out, want)
	}
}

func TestBannerOnAnOlderServer(t *testing.T) {
	f := newFakeDrive(t)
	deviceProfile(t, f.srv.URL)
	_, out, _ := runShell(t, "")
	want := hostOf(t, f.srv.URL) + ", signed in (profile work). Type help for commands."
	if !strings.Contains(out, want) {
		t.Errorf("banner %q lacks %q", out, want)
	}
}

func TestBannerSanitisesEveryName(t *testing.T) {
	const hostile = "A\u202eevil\u0007\u001b[31mred"
	for _, tc := range []struct {
		name   string
		kind   string
		answer map[string]any
		env    string
	}{
		{"user", "user", whoamiAnswer("user", hostile, "Acme", ""), ""},
		{"account", "account", whoamiAnswer("account_key", "", hostile, "deploy"), testAccountKey},
		{"key", "account_key", whoamiAnswer("account_key", "", "Acme", hostile), testAccountKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDrive(t)
			f.whoami = tc.answer
			if tc.env == "" {
				deviceProfile(t, f.srv.URL)
				_, out, _ := runShell(t, "")
				checkBannerSafe(t, out)
				if !strings.Contains(out, "?") {
					t.Errorf("banner holds no ?: %q", out)
				}
				return
			}
			accountKeyEnv(t, tc.env)
			_, out, _ := runShell(t, "", "--url", f.srv.URL)
			checkBannerSafe(t, out)
			if tc.name == "key" && !strings.Contains(out, "?") {
				t.Errorf("banner holds no ?: %q", out)
			}
		})
	}
}

func checkBannerSafe(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"\u202e", "\x07", "\x1b"} {
		if strings.Contains(text, bad) {
			t.Errorf("banner holds %q: %q", bad, text)
		}
	}
}
