// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// newKey makes another account key with the admin key and returns its ID and its secret.
func newKey(t *testing.T, s *Server, admin, accID string) (string, string) {
	t.Helper()
	rec := call(t, s, "POST", "/api/v1/accounts/"+accID+"/keys", admin, map[string]any{"name": "extra"})
	wantStatus(t, rec, 201)
	k := decode[createdKey](t, rec)
	return k.ID, k.Key
}

// hookBy registers an active webhook endpoint with cred and returns its ID.
func hookBy(t *testing.T, fx *webhookFixture, cred string) string {
	t.Helper()
	rec := call(t, fx.s, "POST", fx.base(), cred, map[string]any{"url": "https://hooks.example.com/in", "events": []string{"file.created"}})
	wantStatus(t, rec, 201)
	return decode[struct {
		ID string `json:"id"`
	}](t, rec).ID
}

// revokeKey revokes keyID with the admin key.
func revokeKey(t *testing.T, fx *webhookFixture, keyID string) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/keys/"+keyID, adminKey(t, fx.s), nil), 204)
}

// heldHook revokes a fresh key that registered one endpoint, and returns the endpoint and the key it needs to change it.
func heldHook(t *testing.T) (*webhookFixture, string, string) {
	t.Helper()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	keyID, key := newKey(t, fx.s, admin, fx.acc.ID)
	_, keep := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, key)
	revokeKey(t, fx, keyID)
	// The revoked key can no longer change it; a second key of the account does, as an application would after a rotation.
	return fx, hook, keep
}

// TestKeyRevokeEndsWhatItStarted: revoking key A ends the sessions its sign-in links started, deletes its unspent links
// and holds its webhooks. Key B's, the password session's and an old no-key session's are not touched.
func TestKeyRevokeEndsWhatItStarted(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	s, acc := fx.s, fx.acc
	admin := adminKey(t, s)
	idA, keyA := newKey(t, s, admin, acc.ID)
	_, keyB := newKey(t, s, admin, acc.ID)
	usr := newMemberUser(t, s, fx.key, acc.ID, "u@example.com")

	sessA := linkSession(t, s, keyA, acc.ID, usr, nil)
	_, spentA := signInLinkOf(t, s, keyA, acc.ID, usr, nil) // made and not redeemed before the revoke
	sessB := linkSession(t, s, keyB, acc.ID, usr, nil)
	pwSess := sessionFrom(t, s, login(t, s, "u@example.com", testPassword, ""))
	// A session from before the key was recorded: inserted with no key, as an old row.
	old := insertPlainSession(t, s, usr, acc.ID)

	hookA := hookBy(t, fx, keyA)
	// A delegated token A minted cannot register a webhook (only the account key does), so no endpoint can carry a
	// token's registration; a token's principal ID is its MintedBy key and would be held the same way.
	f := newFolder(t, s, keyA, acc.ID, "Mine")
	tok := mintToken(t, s, keyA, acc.ID, f.ID, "")
	rec := call(t, s, "POST", fx.base(), tok, map[string]any{"url": "https://hooks.example.com/tok", "events": []string{"file.created"}})
	if rec.Code != 403 && rec.Code != 404 {
		t.Fatalf("a token registered a webhook: %d %s", rec.Code, rec.Body)
	}
	hookB := hookBy(t, fx, keyB)
	if e := fx.endpoint(t, hookA); e.CreatedBy != idA {
		t.Fatalf("created_by = %q, want key A's ID %q", e.CreatedBy, idA)
	}
	// A second, A-registered endpoint that is already paused, and a third that is disabled, are held too.
	pausedA := hookBy(t, fx, keyA)
	wantStatus(t, call(t, s, "PATCH", fx.base()+"/"+pausedA, keyA, map[string]any{"state": "paused"}), 200)
	disabledA := hookBy(t, fx, keyA)
	disableEndpoint(t, fx, disabledA, "failing")

	revokeKey(t, fx, idA)

	wantError(t, callSession(t, s, sessA, "GET", "/api/v1/me", nil), 401, apierr.Unauthenticated)
	wantError(t, redeem(t, s, spentA), 400, apierr.InvalidRequest)
	for name, sess := range map[string]testSession{"key B's": sessB, "password": pwSess, "old no-key": old} {
		if rec := callSession(t, s, sess, "GET", "/api/v1/me", nil); rec.Code != 200 {
			t.Errorf("%s session answered %d: %s", name, rec.Code, rec.Body)
		}
	}
	for _, c := range []struct {
		hook, state string
		held        bool
	}{{hookA, store.WebhookPaused, true}, {pausedA, store.WebhookPaused, true}, {disabledA, store.WebhookDisabled, true},
		{hookB, store.WebhookActive, false}} {
		e := fx.endpoint(t, c.hook)
		if e.State != c.state || (e.KeyRevokedAt != nil) != c.held {
			t.Errorf("endpoint %s: state %s, key_revoked_at %v; want %s, held %v", c.hook, e.State, e.KeyRevokedAt, c.state, c.held)
		}
	}
	if e := fx.endpoint(t, disabledA); e.DisabledReason != "failing" {
		t.Errorf("the disabled endpoint's reason = %q, want failing", e.DisabledReason)
	}

	entries, _, err := s.store.AuditLog(context.Background(), acc.ID, "", true, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Action != "key.revoke" {
			continue
		}
		found = true
		got, _ := json.Marshal(e.Details)
		// The three endpoints A registered that were active or paused: hookA and pausedA. disabledA is held, not counted.
		if want := `{"app_passwords_deleted":0,"devices_revoked":0,"links_cancelled":1,"requests_cancelled":0,"sessions_ended":1,"webhooks_held":2}`; string(got) != want {
			t.Errorf("key.revoke details = %s, want %s", got, want)
		}
	}
	if !found {
		t.Fatal("no key.revoke audit entry")
	}
}

// insertPlainSession inserts a session with no key directly, as a row made before the key was recorded.
func insertPlainSession(t *testing.T, s *Server, usr, accID string) testSession {
	t.Helper()
	secret, hash := auth.NewToken()
	csrf, _ := auth.NewToken()
	now := store.Now()
	if err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		return tx.InsertSession(context.Background(), &store.Session{IDHash: hash, UserID: usr, AccountID: accID,
			CSRFToken: csrf, CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour)})
	}); err != nil {
		t.Fatal(err)
	}
	return testSession{cookie: &http.Cookie{Name: s.sessionCookie, Value: secret}, csrf: csrf}
}

// TestHeldWebhookNeedsAURLOrASecret: the endpoint was registered by the revoked key, so both owners are left. A state
// change is a conflict naming both; a rotation alone keeps the hold; a new URL with state active is refused (the secret
// is left); after a rotation the same URL saved again clears the hold and state active works with it.
func TestHeldWebhookNeedsAURLOrASecret(t *testing.T) {
	t.Parallel()
	fx, hook, key := heldHook(t)
	for _, state := range []string{"active", "paused"} {
		e := wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"state": state}), 409, apierr.Conflict)
		if e.Message != heldBothText {
			t.Errorf("message = %q", e.Message)
		}
	}
	if e := fx.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("a refused change moved it: %s, %v", e.State, e.KeyRevokedAt)
	}
	// A description with an unchanged URL is not a state change and leaves the hold.
	wantStatus(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"description": "d"}), 200)
	if e := fx.endpoint(t, hook); e.KeyRevokedAt == nil {
		t.Fatal("a description change cleared the hold")
	}

	// A new URL with state active does not release a secret the revoked key knew.
	e := wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"url": "https://hooks.example.com/new", "state": "active"}), 409, apierr.Conflict)
	if e.Message != heldSecretText {
		t.Errorf("message = %q", e.Message)
	}
	if e := fx.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil || e.URL != "https://hooks.example.com/in" {
		t.Fatalf("a refused change moved it: %s, %v, %s", e.State, e.KeyRevokedAt, e.URL)
	}

	// A rotation alone keeps the hold: the URL is still the revoked key's.
	rec := call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", key, nil)
	wantStatus(t, rec, 200)
	if got := decode[map[string]any](t, rec)["key_revoked_at"]; got == nil {
		t.Error("answer key_revoked_at = null, want it set")
	}
	if e := fx.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("after a rotation: %s, %v; want paused, held", e.State, e.KeyRevokedAt)
	}
	e = wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"state": "active"}), 409, apierr.Conflict)
	if e.Message != heldURLText {
		t.Errorf("message = %q", e.Message)
	}

	// The same URL saved again with state active.
	wantStatus(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"url": "https://hooks.example.com/in", "state": "active"}), 200)
	if e := fx.endpoint(t, hook); e.State != store.WebhookActive || e.KeyRevokedAt != nil {
		t.Fatalf("after rotation and re-save: %s, %v", e.State, e.KeyRevokedAt)
	}
}

// TestHeldWebhookShowsKeyRevokedAt: the list and the single read carry key_revoked_at.
func TestHeldWebhookShowsKeyRevokedAt(t *testing.T) {
	t.Parallel()
	fx, hook, key := heldHook(t)
	one := decode[map[string]any](t, call(t, fx.s, "GET", fx.base()+"/"+hook, key, nil))
	if _, err := time.Parse(time.RFC3339, one["key_revoked_at"].(string)); err != nil {
		t.Errorf("single read key_revoked_at = %v", one["key_revoked_at"])
	}
	list := decode[listResponse[map[string]any]](t, call(t, fx.s, "GET", fx.base(), key, nil))
	if len(list.Items) != 1 || list.Items[0]["key_revoked_at"] == nil {
		t.Errorf("list = %v", list.Items)
	}
}

// TestHeldWebhookGetsNoDelivery: an event made while the endpoint is held is not queued for it (the paused rule).
func TestHeldWebhookGetsNoDelivery(t *testing.T) {
	t.Parallel()
	fx, hook, key := heldHook(t)
	one := newFolder(t, fx.s, key, fx.acc.ID, "One")
	putNode(t, fx.s, key, one.ID, "/while-held.txt", "p")
	if got := countOf(t, fx.s, "SELECT COUNT(*) FROM webhook_deliveries WHERE endpoint_id = ?", hook); got != 0 {
		t.Fatalf("a held endpoint has %d deliveries, want 0", got)
	}
}

// TestPasswordChangeCarriesTheKeyAndTheRevokeEndsIt: the session a password change makes from a key's session carries the
// key, and the key's revoke ends it.
func TestPasswordChangeCarriesTheKeyAndTheRevokeEndsIt(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	s, acc := fx.s, fx.acc
	idA, keyA := newKey(t, s, adminKey(t, s), acc.ID)
	usr := newMemberUser(t, s, fx.key, acc.ID, "pw@example.com")
	fresh := changePassword(t, s, linkSession(t, s, keyA, acc.ID, usr, nil))
	if got := sessionOfCookie(t, s, fresh).KeyID; got != idA {
		t.Fatalf("the new session's key = %q, want %q", got, idA)
	}
	revokeKey(t, fx, idA)
	wantError(t, callSession(t, s, fresh, "GET", "/api/v1/me", nil), 401, apierr.Unauthenticated)
}

// TestRestoreUnreadableSecretKeepsTheHold: a held endpoint disabled as secret_unreadable and restored is paused, and the
// hold stays. No path but a URL change or a rotation clears it, and none makes the endpoint active.
func TestRestoreUnreadableSecretKeepsTheHold(t *testing.T) {
	t.Parallel()
	fx, hook, _ := heldHook(t)
	disableEndpoint(t, fx, hook, store.WebhookDisabledSecret)
	ctx := context.Background()
	var restored bool
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		var err error
		restored, err = tx.RestoreUnreadableSecret(ctx, fx.acc.ID, hook, store.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if e := fx.endpoint(t, hook); !restored || e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("restored %v: state %s, key_revoked_at %v; want paused and still held", restored, e.State, e.KeyRevokedAt)
	}
}

// TestHeldDisabledWebhookRotationPausesAndClears: a held endpoint that is also disabled becomes paused by a secret
// rotation, and stays held until its URL is saved again by a usable key.
func TestHeldDisabledWebhookRotationPausesAndClears(t *testing.T) {
	t.Parallel()
	fx, hook, key := heldHook(t)
	disableEndpoint(t, fx, hook, "failing")
	wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"state": "active"}), 409, apierr.Conflict)
	wantStatus(t, call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", key, nil), 200)
	if e := fx.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("after a rotation: %s, %v; want paused, held", e.State, e.KeyRevokedAt)
	}
	wantStatus(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"url": "https://hooks.example.com/in"}), 200)
	if e := fx.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt != nil {
		t.Fatalf("after the re-save: %s, %v; want paused, clear", e.State, e.KeyRevokedAt)
	}
}

// TestKeyRevokeEndsTerminalsAndAppPasswords: a terminal approved and an app password made in a session a key's sign-in
// link started end with the key, and a terminal approved but not yet polled gets no token. A device and an app password
// of a password session, and those of another key's session, stay (decision 287, migration 0077).
func TestKeyRevokeEndsTerminalsAndAppPasswords(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t, davOn)
	s, acc := fx.s, fx.acc
	admin := adminKey(t, s)
	idA, keyA := newKey(t, s, admin, acc.ID)
	_, keyB := newKey(t, s, admin, acc.ID)
	usr := newMemberUser(t, s, fx.key, acc.ID, "u@example.com")

	sessA := linkSession(t, s, keyA, acc.ID, usr, nil)
	sessB := linkSession(t, s, keyB, acc.ID, usr, nil)
	pwSess := sessionFrom(t, s, login(t, s, "u@example.com", testPassword, ""))

	_, devA := approvedToken(t, s, sessA)
	_, devB := approvedToken(t, s, sessB)
	_, devPW := approvedToken(t, s, pwSess)
	apwA := makeAppPassword(t, s, sessA, "a", "")
	apwB := makeAppPassword(t, s, sessB, "b", "")
	apwPW := makeAppPassword(t, s, pwSess, "pw", "")
	// A terminal approved by A's session that has not polled yet.
	pending := cliStart(t, s)
	wantStatus(t, cliApprove(t, s, sessA, pending.UserCode), 200)

	for _, tok := range []string{devA, devB, devPW} {
		wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 200)
	}
	if got := countOf(t, s, "SELECT COUNT(*) FROM app_passwords WHERE key_id = ?", idA); got != 1 {
		t.Fatalf("app passwords of key A = %d, want 1", got)
	}

	revokeKey(t, fx, idA)

	wantError(t, getWith(t, s, devA, "/api/v1/folders"), 401, apierr.Unauthenticated)
	wantStatus(t, getWith(t, s, devB, "/api/v1/folders"), 200)
	wantStatus(t, getWith(t, s, devPW, "/api/v1/folders"), 200)
	if got := countOf(t, s, "SELECT COUNT(*) FROM app_passwords WHERE id = ?", apwA.ID); got != 0 {
		t.Errorf("key A's app password rows = %d, want 0", got)
	}
	for _, id := range []string{apwB.ID, apwPW.ID} {
		if got := countOf(t, s, "SELECT COUNT(*) FROM app_passwords WHERE id = ?", id); got != 1 {
			t.Errorf("app password %s rows = %d, want 1", id, got)
		}
	}
	// The unpolled terminal is refused like an expired sign-in.
	wantError(t, cliPoll(t, s, pending.DeviceCode), 400, apierr.ExpiredToken)

	entries, _, err := s.store.AuditLog(context.Background(), acc.ID, "", true, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Action != "key.revoke" {
			continue
		}
		found = true
		got, _ := json.Marshal(e.Details)
		for _, want := range []string{`"devices_revoked":1`, `"requests_cancelled":1`, `"app_passwords_deleted":1`} {
			if !strings.Contains(string(got), want) {
				t.Errorf("key.revoke details = %s, want %s", got, want)
			}
		}
	}
	if !found {
		t.Fatal("no key.revoke audit entry")
	}
}

// repointedHook: key K0 registers an endpoint; K1 (a current key) then changes it with change; the admin revokes K1.
// It returns the endpoint after the revoke and the webhooks_held count of the key.revoke audit entry.
func repointedHook(t *testing.T, change func(fx *webhookFixture, hook, k1 string)) (*store.WebhookEndpoint, any) {
	t.Helper()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	_, k0 := newKey(t, fx.s, admin, fx.acc.ID)
	k1ID, k1 := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, k0)
	change(fx, hook, k1)
	revokeKey(t, fx, k1ID)
	entries, _, err := fx.s.store.AuditLog(context.Background(), fx.acc.ID, "", true, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var held any
	for _, e := range entries {
		if e.Action == "key.revoke" {
			held = e.Details["webhooks_held"]
		}
	}
	got, err := fx.s.store.WebhookEndpoint(context.Background(), fx.acc.ID, hook)
	if err != nil {
		t.Fatal(err)
	}
	return got, held
}

// TestRevokeHoldsAnEndpointTheKeyRepointed: the endpoint K0 made is re-pointed by K1; revoking K1 holds it.
func TestRevokeHoldsAnEndpointTheKeyRepointed(t *testing.T) {
	t.Parallel()
	got, held := repointedHook(t, func(fx *webhookFixture, hook, k1 string) {
		wantStatus(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, k1, map[string]any{"url": "https://attacker.example.com/in"}), 200)
	})
	if got.State != store.WebhookPaused || got.KeyRevokedAt == nil || held != float64(1) && held != 1 {
		t.Fatalf("state %s, key_revoked_at %v, webhooks_held %v; want paused, set, 1", got.State, got.KeyRevokedAt, held)
	}
}

// TestRevokeHoldsAnEndpointTheKeyRekeyed: the same for a secret rotation by K1.
func TestRevokeHoldsAnEndpointTheKeyRekeyed(t *testing.T) {
	t.Parallel()
	got, held := repointedHook(t, func(fx *webhookFixture, hook, k1 string) {
		wantStatus(t, call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", k1, nil), 200)
	})
	if got.State != store.WebhookPaused || got.KeyRevokedAt == nil || held != float64(1) && held != 1 {
		t.Fatalf("state %s, key_revoked_at %v, webhooks_held %v; want paused, set, 1", got.State, got.KeyRevokedAt, held)
	}
}

// TestRevokeHoldsAnEndpointWhoseURLKeyAndSecretKeyDiffer: K_orig registers E, a leaked K0 re-points it, then K1 rotates
// its secret. Revoking K0 holds it (webhooks_held 1), as does revoking K1, and an unrelated key's revoke holds nothing.
func TestRevokeHoldsAnEndpointWhoseURLKeyAndSecretKeyDiffer(t *testing.T) {
	t.Parallel()
	for _, who := range []string{"k0", "k1", "other"} {
		fx := newWebhookFixture(t)
		admin := adminKey(t, fx.s)
		_, orig := newKey(t, fx.s, admin, fx.acc.ID)
		k0ID, k0 := newKey(t, fx.s, admin, fx.acc.ID)
		k1ID, k1 := newKey(t, fx.s, admin, fx.acc.ID)
		otherID, _ := newKey(t, fx.s, admin, fx.acc.ID)
		hook := hookBy(t, fx, orig)
		wantStatus(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, k0, map[string]any{"url": "https://attacker.example.com/in"}), 200)
		wantStatus(t, call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", k1, nil), 200)
		revokeKey(t, fx, map[string]string{"k0": k0ID, "k1": k1ID, "other": otherID}[who])
		got := fx.endpoint(t, hook)
		entries, _, err := fx.s.store.AuditLog(context.Background(), fx.acc.ID, "", true, store.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var held any
		for _, e := range entries {
			if e.Action == "key.revoke" {
				held = e.Details["webhooks_held"]
			}
		}
		if who == "other" {
			if got.State != store.WebhookActive || got.KeyRevokedAt != nil || (held != float64(0) && held != 0) {
				t.Errorf("unrelated revoke: state %s, key_revoked_at %v, webhooks_held %v", got.State, got.KeyRevokedAt, held)
			}
			continue
		}
		if got.State != store.WebhookPaused || got.KeyRevokedAt == nil || (held != float64(1) && held != 1) {
			t.Errorf("revoke of %s: state %s, key_revoked_at %v, webhooks_held %v; want paused, set, 1", who, got.State, got.KeyRevokedAt, held)
		}
	}
}
