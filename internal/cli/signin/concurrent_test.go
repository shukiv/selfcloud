// SPDX-License-Identifier: AGPL-3.0-or-later

package signin

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/profile"
)

// duringWait replaces the approval wait: run happens where the person's approval would take its time, then the wait
// returns token. The tests share the seam, so they do not run in parallel.
func duringWait(t *testing.T, token string, run func()) {
	t.Helper()
	saved := waitForApproval
	waitForApproval = func(context.Context, *client.Client, Started) (string, time.Time, error) {
		if run != nil {
			run()
		}
		return token, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), nil
	}
	t.Cleanup(func() { waitForApproval = saved })
}

func update(t *testing.T, dir string, change func(*profile.File)) {
	t.Helper()
	if err := profile.Open(dir).Update(func(f *profile.File) error { change(f); return nil }); err != nil {
		t.Fatal(err)
	}
}

func accountProfile(url string) profile.Profile {
	return profile.Profile{URL: url, Kind: profile.KindAccount, Token: "sc_acct_other_key_value_0123456789abcdefghijk"}
}

// A profile removed while a login waits stays removed; the login adds only its own.
func TestLoginKeepsAProfileRemovedDuringTheWait(t *testing.T) {
	dir := isolate(t)
	saveProfile(t, dir, "x", profile.KindAccount, accountProfile("").Token, "https://x.example")
	saveProfile(t, dir, "keep", profile.KindAccount, accountProfile("").Token, "https://keep.example")
	srv := newFake(t, &script{})
	duringWait(t, testToken, func() {
		update(t, dir, func(f *profile.File) {
			delete(f.Profiles, "x")
			if f.Current == "x" {
				f.Current = ""
			}
		})
	})
	var out, errOut bytes.Buffer
	if code := Login([]string{"--url", srv.URL, "--profile", "work"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	f := loadProfiles(t, dir)
	if _, back := f.Profiles["x"]; back {
		t.Errorf("profile x came back after it was removed during the login")
	}
	if _, ok := f.Profiles["work"]; !ok {
		t.Errorf("the login's own profile is missing: %v", f.Profiles)
	}
	if _, ok := f.Profiles["keep"]; !ok {
		t.Errorf("an untouched profile was lost: %v", f.Profiles)
	}
}

// Two logins whose waits end together keep both profiles.
func TestTwoLoginsAtOnceKeepBothProfiles(t *testing.T) {
	dir := isolate(t)
	srv := newFake(t, &script{})
	var arrived sync.WaitGroup
	arrived.Add(2)
	var n atomic.Int32
	saved := waitForApproval
	waitForApproval = func(context.Context, *client.Client, Started) (string, time.Time, error) {
		tok := strings.Replace(testToken, "TESTDEVICE", "TESTDEVICE"+string(rune('A'+n.Add(1))), 1)
		arrived.Done()
		arrived.Wait()
		return tok, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), nil
	}
	t.Cleanup(func() { waitForApproval = saved })
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, name := range []string{"one", "two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out, errOut bytes.Buffer
			codes[i] = Login([]string{"--url", srv.URL, "--profile", name}, &out, &errOut)
		}()
	}
	wg.Wait()
	if codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("exit codes %v, want 0 0", codes)
	}
	f := loadProfiles(t, dir)
	if len(f.Profiles) != 2 || f.Profiles["one"].Token == f.Profiles["two"].Token {
		t.Fatalf("profiles = %+v, want one and two with their own tokens", f.Profiles)
	}
}

// A profile added, and made current, while a login waits is kept, and stays current.
func TestLoginKeepsAProfileAddedDuringTheWait(t *testing.T) {
	dir := isolate(t)
	srv := newFake(t, &script{})
	duringWait(t, testToken, func() {
		update(t, dir, func(f *profile.File) {
			f.Profiles["y"] = accountProfile("https://y.example")
			f.Current = "y"
		})
	})
	var out, errOut bytes.Buffer
	if code := Login([]string{"--url", srv.URL, "--profile", "work"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	f := loadProfiles(t, dir)
	if _, ok := f.Profiles["y"]; !ok {
		t.Errorf("profile y added during the login was lost: %v", f.Profiles)
	}
	if _, ok := f.Profiles["work"]; !ok {
		t.Errorf("the login's own profile is missing: %v", f.Profiles)
	}
	if f.Current != "y" {
		t.Errorf("current = %q, want y, the choice made during the login", f.Current)
	}
}

// A name taken during the wait refuses the login, leaves the file as it is, and ends the new token on the server.
func TestLoginRefusedWhenTheNameIsTakenDuringTheWait(t *testing.T) {
	dir := isolate(t)
	sc := &script{revoke: 204}
	srv := newFake(t, sc)
	duringWait(t, testToken, func() {
		update(t, dir, func(f *profile.File) { f.Profiles["work"] = accountProfile("https://other.example") })
	})
	var out, errOut bytes.Buffer
	if code := Login([]string{"--url", srv.URL, "--profile", "work"}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, errOut.String())
	}
	f := loadProfiles(t, dir)
	if len(f.Profiles) != 1 || f.Profiles["work"] != accountProfile("https://other.example") {
		t.Errorf("the file changed: %+v", f.Profiles)
	}
	if !strings.Contains(strings.Join(sc.seen, "\n"), "POST /api/v1/auth/cli/revoke bearer="+testToken) {
		t.Errorf("the new token was not revoked: %v", sc.seen)
	}
	if !strings.Contains(errOut.String(), "was created while you were signing in") {
		t.Errorf("the refusal is not clear: %q", errOut.String())
	}
	noToken(t, &out, &errOut)
}

// When the token cannot be ended, the refusal says it stays valid and how to end it.
func TestLoginRefusedAndTokenNotEnded(t *testing.T) {
	dir := isolate(t)
	srv := newFake(t, &script{revoke: 500})
	duringWait(t, testToken, func() {
		update(t, dir, func(f *profile.File) { f.Profiles["work"] = accountProfile("https://other.example") })
	})
	var out, errOut bytes.Buffer
	if code := Login([]string{"--url", srv.URL, "--profile", "work"}, &out, &errOut); code == 0 {
		t.Fatal("login succeeded")
	}
	if !strings.Contains(errOut.String(), "stays valid until it expires") {
		t.Errorf("the error does not say the token stays valid: %q", errOut.String())
	}
	noToken(t, &out, &errOut)
}
