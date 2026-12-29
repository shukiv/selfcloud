// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
)

const kexEmail = "krw@example.com"

// kexSetup is a fixture whose WebDAV mount takes Basic credentials, with a key-started session, a password session and
// another key.
func kexSetup(t *testing.T) (k *krwFixture, keySess, pwSess testSession) {
	t.Helper()
	fx := newWebhookFixture(t, func(c *config.Config) {
		c.Dav.Enabled = true
		c.PublicURL = "https://drive.example.com"
	})
	id, key := newKey(t, fx.s, adminKey(t, fx.s), fx.acc.ID)
	usr := newMemberUser(t, fx.s, fx.key, fx.acc.ID, kexEmail)
	k = &krwFixture{fx: fx, keyID: id, key: key, usr: usr}
	keySess = linkSession(t, fx.s, key, fx.acc.ID, usr, nil)
	pwSess = sessionFrom(t, fx.s, login(t, fx.s, kexEmail, testPassword, ""))
	return k, keySess, pwSess
}

func kexDav(t *testing.T, k *krwFixture, secret string) int {
	t.Helper()
	return davBasic(t, k.fx.s, kexEmail, "PROPFIND", "/dav/", secret, "", map[string]string{"Depth": "0"}).Code
}

// TestKexTerminalEndsWhenItsKeyExpires: a terminal approved in a key-started session stops authenticating once the key
// expires, and not before; a terminal of a password session is unaffected.
func TestKexTerminalEndsWhenItsKeyExpires(t *testing.T) {
	t.Parallel()
	k, keySess, pwSess := kexSetup(t)
	s := k.fx.s
	_, keyTok := approvedToken(t, s, keySess)
	_, pwTok := approvedToken(t, s, pwSess)
	wantStatus(t, getWith(t, s, keyTok, "/api/v1/folders"), 200)

	krwExpire(t, s, k.keyID)

	wantError(t, getWith(t, s, keyTok, "/api/v1/folders"), 401, apierr.Unauthenticated)
	wantStatus(t, getWith(t, s, pwTok, "/api/v1/folders"), 200)
}

// TestKexTerminalApprovedBeforeExpiryGetsNoTokenAfterIt: a terminal approved in a key-started session but not yet
// polled gets no token once the key has expired.
func TestKexTerminalApprovedBeforeExpiryGetsNoTokenAfterIt(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	s := k.fx.s
	st := cliStart(t, s)
	wantStatus(t, cliApprove(t, s, keySess, st.UserCode), 200)
	krwExpire(t, s, k.keyID)
	wantError(t, cliPoll(t, s, st.DeviceCode), 400, apierr.ExpiredToken)
	if n := countOf(t, s, "SELECT COUNT(*) FROM cli_devices WHERE key_id = ?", k.keyID); n != 0 {
		t.Fatalf("%d terminals made for an expired key", n)
	}
}

// TestKexAppPasswordEndsWhenItsKeyExpires: an app password made in a key-started session stops working once the key
// expires, and not before; one made in a password session keeps working.
func TestKexAppPasswordEndsWhenItsKeyExpires(t *testing.T) {
	t.Parallel()
	k, keySess, pwSess := kexSetup(t)
	byKey := makeAppPassword(t, k.fx.s, keySess, "k", "write")
	byPw := makeAppPassword(t, k.fx.s, pwSess, "p", "write")
	if got := kexDav(t, k, byKey.Secret); got != 207 {
		t.Fatalf("before expiry: %d, want 207", got)
	}

	krwExpire(t, k.fx.s, k.keyID)

	if got := kexDav(t, k, byKey.Secret); got != 401 {
		t.Fatalf("after expiry the key's app password answers %d, want 401", got)
	}
	if got := kexDav(t, k, byPw.Secret); got != 207 {
		t.Fatalf("a password session's app password answers %d, want 207", got)
	}
}

// TestKexApproveHeldAcrossExpiryIsRefused: the key expires after the request authenticated and before its write; the
// terminal is not approved.
func TestKexApproveHeldAcrossExpiryIsRefused(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	s := k.fx.s
	st := cliStart(t, s)
	s.beforeWrite = func() {
		s.beforeWrite = nil
		krwExpire(t, s, k.keyID)
	}
	e := wantError(t, cliApprove(t, s, keySess, st.UserCode), 401, apierr.Unauthenticated)
	if !strings.Contains(e.Message, "the session has ended") {
		t.Fatalf("message %q", e.Message)
	}
	if n := countOf(t, s, "SELECT COUNT(*) FROM cli_device_requests WHERE approved_at IS NOT NULL"); n != 0 {
		t.Fatalf("%d requests approved", n)
	}
}

// TestKexAppPasswordCreateHeldAcrossExpiryIsRefused: the same for making an app password.
func TestKexAppPasswordCreateHeldAcrossExpiryIsRefused(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	s := k.fx.s
	s.beforeWrite = func() {
		s.beforeWrite = nil
		krwExpire(t, s, k.keyID)
	}
	rec := callSession(t, s, keySess, "POST", apwPath, map[string]any{"name": "late"})
	wantError(t, rec, 401, apierr.Unauthenticated)
	if n := countOf(t, s, "SELECT COUNT(*) FROM app_passwords"); n != 0 {
		t.Fatalf("%d app passwords made", n)
	}
}

// TestKexOtherAccountsKeyIsNotAccepted: a terminal or an app password whose key_id names a key of another account is
// refused, as if the key were gone.
func TestKexOtherAccountsKeyIsNotAccepted(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	s := k.fx.s
	_, tok := approvedToken(t, s, keySess)
	apw := makeAppPassword(t, s, keySess, "k", "write")
	other, _ := newAccount(t, s, adminKey(t, s), "Other")
	otherKey, _ := newKey(t, s, adminKey(t, s), other.ID)
	wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 200)

	krwExec(t, s, "UPDATE cli_devices SET key_id = ? WHERE key_id = ?", otherKey, k.keyID)
	krwExec(t, s, "UPDATE app_passwords SET key_id = ? WHERE key_id = ?", otherKey, k.keyID)
	krwExec(t, s, "UPDATE sessions SET key_id = ? WHERE key_id = ?", otherKey, k.keyID)

	wantError(t, getWith(t, s, tok, "/api/v1/folders"), 401, apierr.Unauthenticated)
	if got := kexDav(t, k, apw.Secret); got != 401 {
		t.Fatalf("an app password naming another account's key answers %d, want 401", got)
	}
}

// TestKexKeyReadFailureIsNotAnEndedCredential: when the key cannot be read, a terminal's request answers 500 and not 401,
// and an approved but unpolled request is kept, so a database error does not tell the terminal its sign-in is dead.
func TestKexKeyReadFailureIsNotAnEndedCredential(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	s := k.fx.s
	_, tok := approvedToken(t, s, keySess)
	st := cliStart(t, s)
	wantStatus(t, cliApprove(t, s, keySess, st.UserCode), 200)

	krwExec(t, s, "ALTER TABLE api_keys RENAME TO api_keys_off")

	wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 500)
	wantStatus(t, cliPoll(t, s, st.DeviceCode), 500)
	if n := countOf(t, s, "SELECT COUNT(*) FROM cli_device_requests WHERE approved_at IS NOT NULL"); n != 1 {
		t.Fatalf("%d approved requests kept, want 1", n)
	}
	if n := countOf(t, s, "SELECT COUNT(*) FROM cli_devices WHERE key_id = ? AND revoked_at IS NULL", k.keyID); n != 1 {
		t.Fatalf("%d live terminals, want 1", n)
	}
}
