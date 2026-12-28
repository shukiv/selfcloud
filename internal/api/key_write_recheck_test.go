// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// krwHeld starts a request whose body stays open after its first byte, and returns the function that finishes it. The
// first byte is read only after the request authenticated, so what the test does between the two calls lands after the
// credential check and before the handler's write.
func krwHeld(t *testing.T, s *Server, method, path, cred string) func(rest string) *httptest.ResponseRecorder {
	t.Helper()
	pr, pw := io.Pipe()
	req := httptest.NewRequest(method, path, pr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(rec, req)
	}()
	wrote := make(chan error, 1)
	go func() { _, err := pw.Write([]byte("{")); wrote <- err }()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("the held request stopped before it read its body: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held request never read its body")
	}
	return func(rest string) *httptest.ResponseRecorder {
		t.Helper()
		if _, err := pw.Write([]byte(rest)); err != nil {
			t.Fatalf("finishing the held body: %v", err)
		}
		pw.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the held request never answered")
		}
		return rec
	}
}

// krwExec runs one statement with bound arguments against the server's database.
func krwExec(t *testing.T, s *Server, stmt string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatal(err)
	}
}

// krwExpire makes the key's expiry a past time, as the clock passing it would.
func krwExpire(t *testing.T, s *Server, keyID string) {
	t.Helper()
	krwExec(t, s, "UPDATE api_keys SET expires_at = ? WHERE id = ?", time.Now().Add(-time.Minute).UnixMilli(), keyID)
}

// krwRevokeOnly revokes the key in the row and does nothing else, as a revoke whose link and session delete missed.
func krwRevokeOnly(t *testing.T, s *Server, accID, keyID string) {
	t.Helper()
	err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		return tx.RevokeAPIKey(context.Background(), accID, keyID, store.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

type krwFixture struct {
	fx    *webhookFixture
	keyID string
	key   string
	usr   string
}

func krwSetup(t *testing.T) *krwFixture {
	t.Helper()
	fx := newWebhookFixture(t)
	id, key := newKey(t, fx.s, adminKey(t, fx.s), fx.acc.ID)
	usr := newMemberUser(t, fx.s, fx.key, fx.acc.ID, "krw@example.com")
	return &krwFixture{fx: fx, keyID: id, key: key, usr: usr}
}

func (k *krwFixture) linkPath() string {
	return "/api/v1/accounts/" + k.fx.acc.ID + "/users/" + k.usr + "/sign-in-links"
}

func (k *krwFixture) links(t *testing.T) int {
	t.Helper()
	return countOf(t, k.fx.s, "SELECT COUNT(*) FROM sign_in_links WHERE key_id = ?", k.keyID)
}

// TestKrwSignInLinkHeldAcrossRevokeIsRefused: a link request that authenticated before its key was revoked is refused in
// its write, and no link row is made.
func TestKrwSignInLinkHeldAcrossRevokeIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	finish := krwHeld(t, k.fx.s, "POST", k.linkPath(), k.key)
	revokeKey(t, k.fx, k.keyID)
	wantError(t, finish("}"), 401, apierr.Unauthenticated)
	if n := k.links(t); n != 0 {
		t.Fatalf("%d sign-in links made by the revoked key", n)
	}
}

// TestKrwSignInLinkHeldAcrossExpiryIsRefused: the same for a key that expired, not revoked, with its own answer.
func TestKrwSignInLinkHeldAcrossExpiryIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	finish := krwHeld(t, k.fx.s, "POST", k.linkPath(), k.key)
	krwExpire(t, k.fx.s, k.keyID)
	e := wantError(t, finish("}"), 401, apierr.Unauthenticated)
	if !strings.Contains(e.Message, "expired") {
		t.Fatalf("message %q does not say the key expired", e.Message)
	}
	if n := k.links(t); n != 0 {
		t.Fatalf("%d sign-in links made by the expired key", n)
	}
}

// TestKrwRedeemAfterRevokeIsRefused: a link made before the revoke, left behind by a revoke that missed it, starts no
// session.
func TestKrwRedeemAfterRevokeIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	_, tok := signInLinkOf(t, k.fx.s, k.key, k.fx.acc.ID, k.usr, nil)
	krwRevokeOnly(t, k.fx.s, k.fx.acc.ID, k.keyID)
	wantError(t, redeem(t, k.fx.s, tok), 400, apierr.InvalidRequest)
	if n := countOf(t, k.fx.s, "SELECT COUNT(*) FROM sessions WHERE key_id = ?", k.keyID); n != 0 {
		t.Fatalf("%d sessions made from a revoked key's link", n)
	}
}

// TestKrwRedeemAfterExpiryIsRefused: an expired key's link is refused the same way.
func TestKrwRedeemAfterExpiryIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	_, tok := signInLinkOf(t, k.fx.s, k.key, k.fx.acc.ID, k.usr, nil)
	krwExpire(t, k.fx.s, k.keyID)
	wantError(t, redeem(t, k.fx.s, tok), 400, apierr.InvalidRequest)
}

// TestKrwSessionOfRevokedKeyEnds: a session a key's link began dies on its next call once the key is revoked, even when
// the revoke's own session delete missed it.
func TestKrwSessionOfRevokedKeyEnds(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	sess := linkSession(t, k.fx.s, k.key, k.fx.acc.ID, k.usr, nil)
	wantStatus(t, callSession(t, k.fx.s, sess, "GET", "/api/v1/me", nil), 200)
	krwRevokeOnly(t, k.fx.s, k.fx.acc.ID, k.keyID)
	wantError(t, callSession(t, k.fx.s, sess, "GET", "/api/v1/me", nil), 401, apierr.Unauthenticated)
}

// TestKrwWebhookCreateHeldAcrossRevokeIsRefused: an endpoint is not created in a write after its key was revoked.
func TestKrwWebhookCreateHeldAcrossRevokeIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	finish := krwHeld(t, k.fx.s, "POST", k.fx.base(), k.key)
	revokeKey(t, k.fx, k.keyID)
	wantError(t, finish(`"url":"https://hooks.example.com/in","events":["file.created"]}`), 401, apierr.Unauthenticated)
	if n := countOf(t, k.fx.s, "SELECT COUNT(*) FROM webhook_endpoints WHERE account_id = ?", k.fx.acc.ID); n != 0 {
		t.Fatalf("%d endpoints made by the revoked key", n)
	}
}

// TestKrwWebhookCreateHeldAcrossExpiryIsRefused: the same for an expired key.
func TestKrwWebhookCreateHeldAcrossExpiryIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	finish := krwHeld(t, k.fx.s, "POST", k.fx.base(), k.key)
	krwExpire(t, k.fx.s, k.keyID)
	e := wantError(t, finish(`"url":"https://hooks.example.com/in","events":["file.created"]}`), 401, apierr.Unauthenticated)
	if !strings.Contains(e.Message, "expired") {
		t.Fatalf("message %q does not say the key expired", e.Message)
	}
}

// TestKrwWebhookUrlChangeHeldAcrossRevokeIsRefused: an endpoint is not re-pointed in a write after its key was revoked.
func TestKrwWebhookUrlChangeHeldAcrossRevokeIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	hook := hookBy(t, k.fx, k.key)
	finish := krwHeld(t, k.fx.s, "PATCH", k.fx.base()+"/"+hook, k.key)
	revokeKey(t, k.fx, k.keyID)
	wantError(t, finish(`"url":"https://elsewhere.example.com/in"}`), 401, apierr.Unauthenticated)
	if e := k.fx.endpoint(t, hook); e.URL != "https://hooks.example.com/in" || e.KeyRevokedAt == nil {
		t.Fatalf("endpoint changed or released: url %q, key_revoked_at %v", e.URL, e.KeyRevokedAt)
	}
}

// TestKrwWebhookRotateAcrossRevokeIsRefused: a rotation that began before the revoke and writes after it is refused and
// the endpoint's secret and hold stay. A rotation reads no body, so the revoke runs from the test hook that fires just
// before the write.
func TestKrwWebhookRotateAcrossRevokeIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	hook := hookBy(t, k.fx, k.key)
	before := k.fx.endpoint(t, hook)
	k.fx.s.beforeWrite = func() {
		k.fx.s.beforeWrite = nil
		revokeKey(t, k.fx, k.keyID)
	}
	wantError(t, call(t, k.fx.s, "POST", k.fx.base()+"/"+hook+"/secret", k.key, nil), 401, apierr.Unauthenticated)
	after := k.fx.endpoint(t, hook)
	if string(after.SecretEnc) != string(before.SecretEnc) || after.KeyRevokedAt == nil {
		t.Fatalf("endpoint re-keyed or released: key_revoked_at %v", after.KeyRevokedAt)
	}
}

// TestKrwLiveKeyStillWorks: with a live key the create, change, rotate and redeem all go through.
func TestKrwLiveKeyStillWorks(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	finish := krwHeld(t, k.fx.s, "POST", k.linkPath(), k.key)
	rec := finish("}")
	wantStatus(t, rec, 201)
	hook := hookBy(t, k.fx, k.key)
	wantStatus(t, call(t, k.fx.s, "PATCH", k.fx.base()+"/"+hook, k.key, map[string]any{"url": "https://elsewhere.example.com/in"}), 200)
	wantStatus(t, call(t, k.fx.s, "POST", k.fx.base()+"/"+hook+"/secret", k.key, nil), 200)
	_, tok := signInLinkOf(t, k.fx.s, k.key, k.fx.acc.ID, k.usr, nil)
	wantStatus(t, redeem(t, k.fx.s, tok), 200)
}

// TestKrwSessionNamingAnotherAccountsKeyIsRefused: a session whose key_id names a key of another account is ended, as if
// the key were revoked.
func TestKrwSessionNamingAnotherAccountsKeyIsRefused(t *testing.T) {
	t.Parallel()
	k := krwSetup(t)
	sess := linkSession(t, k.fx.s, k.key, k.fx.acc.ID, k.usr, nil)
	wantStatus(t, callSession(t, k.fx.s, sess, "GET", "/api/v1/me", nil), 200)
	other, _ := newAccount(t, k.fx.s, adminKey(t, k.fx.s), "Other")
	otherKey, _ := newKey(t, k.fx.s, adminKey(t, k.fx.s), other.ID)
	krwExec(t, k.fx.s, "UPDATE sessions SET key_id = ? WHERE key_id = ?", otherKey, k.keyID)
	wantError(t, callSession(t, k.fx.s, sess, "GET", "/api/v1/me", nil), 401, apierr.Unauthenticated)
}
