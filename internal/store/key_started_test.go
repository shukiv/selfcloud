// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func keySession(t *testing.T, s *Store, userID, accountID, keyID string) []byte {
	t.Helper()
	hash := []byte("hash-" + id.New("ses"))
	now := Now()
	sess := &Session{IDHash: hash, UserID: userID, AccountID: accountID, CSRFToken: "c", CreatedAt: now,
		LastSeenAt: now, ExpiresAt: now.Add(time.Hour), KeyID: keyID}
	if err := s.Write(context.Background(), func(tx *Tx) error { return tx.InsertSession(context.Background(), sess) }); err != nil {
		t.Fatal(err)
	}
	return hash
}

func keyLink(t *testing.T, s *Store, userID, accountID, keyID string, used bool) {
	t.Helper()
	now := Now()
	l := &SignInLink{ID: id.New("sil"), AccountID: accountID, UserID: userID, TokenHash: []byte(id.New("tok")), Next: "/",
		ExpiresAt: now.Add(time.Minute), CreatedAt: now, KeyID: keyID}
	if used {
		l.UsedAt = &now
	}
	if err := s.Write(context.Background(), func(tx *Tx) error { return tx.InsertSignInLink(context.Background(), l) }); err != nil {
		t.Fatal(err)
	}
}

func countWhere(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.r.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDeleteKeySessionsTouchesOnlyThatKey: a key's sessions end; another key's, an old row with no key, and another
// account's session that names the same key ID stay.
func TestDeleteKeySessionsTouchesOnlyThatKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	a, b := newAccountRow(t, s, "A"), newAccountRow(t, s, "B")
	ann := newUserRow(t, s, a, "ann@example.com", "")
	bob := newUserRow(t, s, b, "bob@example.com", "")
	keySession(t, s, ann.ID, a, "key_a")
	keySession(t, s, ann.ID, a, "key_a")
	keySession(t, s, ann.ID, a, "key_b")
	keySession(t, s, ann.ID, a, "")
	keySession(t, s, bob.ID, b, "key_a")
	var n int
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		n, err = tx.DeleteKeySessions(ctx, a, "key_a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 2 || sessionCount(t, s, ann.ID) != 2 || sessionCount(t, s, bob.ID) != 1 {
		t.Fatalf("deleted %d, ann has %d, bob has %d; want 2, 2, 1", n, sessionCount(t, s, ann.ID), sessionCount(t, s, bob.ID))
	}
	if got := countWhere(t, s, "SELECT COUNT(*) FROM sessions WHERE user_id = ? AND key_id IS NULL", ann.ID); got != 1 {
		t.Fatalf("the NULL-key session count = %d, want 1", got)
	}
}

// TestDeleteKeyUnspentSignInLinksKeepsSpentAndOthers: only the key's unspent links go.
func TestDeleteKeyUnspentSignInLinksKeepsSpentAndOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	a, b := newAccountRow(t, s, "A"), newAccountRow(t, s, "B")
	ann := newUserRow(t, s, a, "ann@example.com", "")
	bob := newUserRow(t, s, b, "bob@example.com", "")
	keyLink(t, s, ann.ID, a, "key_a", false)
	keyLink(t, s, ann.ID, a, "key_a", true)
	keyLink(t, s, ann.ID, a, "key_b", false)
	keyLink(t, s, ann.ID, a, "", false)
	keyLink(t, s, bob.ID, b, "key_a", false)
	var n int
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		n, err = tx.DeleteKeyUnspentSignInLinks(ctx, a, "key_a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if left := countWhere(t, s, "SELECT COUNT(*) FROM sign_in_links"); n != 1 || left != 4 {
		t.Fatalf("deleted %d, %d left; want 1, 4", n, left)
	}
}

// TestHoldKeyWebhooksHoldsOnlyThatKeysEndpoints: an active endpoint is paused, a paused one stays, a disabled one keeps
// its reason; all three get key_revoked_at, and only the first two are counted. Another key's, another account's and an
// endpoint with no recorded key stay untouched.
func TestHoldKeyWebhooksHoldsOnlyThatKeysEndpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	a, b := newAccountRow(t, s, "A"), newAccountRow(t, s, "B")
	mk := func(acc, by, state, reason string) *WebhookEndpoint {
		e := newEndpointRow(t, s, acc, "https://hooks.example.com/in", "quota.warning")
		e.CreatedBy, e.State, e.DisabledReason = by, state, reason
		if err := s.Write(ctx, func(tx *Tx) error { return tx.UpdateWebhookEndpoint(ctx, e) }); err != nil {
			t.Fatal(err)
		}
		if _, err := s.w.ExecContext(ctx, "UPDATE webhook_endpoints SET created_by = ? WHERE id = ?", by, e.ID); err != nil {
			t.Fatal(err)
		}
		return e
	}
	active := mk(a, "key_a", WebhookActive, "")
	paused := mk(a, "key_a", WebhookPaused, "")
	disabled := mk(a, "key_a", WebhookDisabled, "failing")
	other := mk(a, "key_b", WebhookActive, "")
	elsewhere := mk(b, "key_a", WebhookActive, "")
	at := Now()
	var n int
	if err := s.Write(ctx, func(tx *Tx) error {
		var err error
		n, err = tx.HoldKeyWebhooks(ctx, a, "key_a", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("held %d, want 2", n)
	}
	want := map[*WebhookEndpoint][2]string{active: {WebhookPaused, ""}, paused: {WebhookPaused, ""}, disabled: {WebhookDisabled, "failing"}}
	for e, w := range want {
		got, err := s.WebhookEndpoint(ctx, a, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != w[0] || got.DisabledReason != w[1] || got.KeyRevokedAt == nil {
			t.Errorf("%s: state %s reason %q key_revoked_at %v", e.ID, got.State, got.DisabledReason, got.KeyRevokedAt)
		}
	}
	for acc, e := range map[string]*WebhookEndpoint{a: other, b: elsewhere} {
		got, err := s.WebhookEndpoint(ctx, acc, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != WebhookActive || got.KeyRevokedAt != nil {
			t.Errorf("%s was touched: state %s key_revoked_at %v", e.ID, got.State, got.KeyRevokedAt)
		}
	}
	// An endpoint written with a nil KeyRevokedAt keeps it nil through an update; one written with a time keeps that.
	got, _ := s.WebhookEndpoint(ctx, a, active.ID)
	first := *got.KeyRevokedAt
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.HoldKeyWebhooks(ctx, a, "key_a", at.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.WebhookEndpoint(ctx, a, active.ID); !again.KeyRevokedAt.Equal(first) {
		t.Errorf("a second hold moved key_revoked_at from %v to %v", first, again.KeyRevokedAt)
	}
}

// TestKeyDeviceHelpersTouchOnlyThatKey: the three helpers of migration 0077 act on rows of one account and one key. Another
// key's rows, rows with no key and another account's rows that name the same key ID stay.
func TestKeyDeviceHelpersTouchOnlyThatKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	a, b := newAccountRow(t, s, "A"), newAccountRow(t, s, "B")
	ann := newUserRow(t, s, a, "ann@example.com", "")
	bob := newUserRow(t, s, b, "bob@example.com", "")
	now := Now()
	err := s.Write(ctx, func(tx *Tx) error {
		for _, c := range []struct{ acc, usr, key string }{{a, ann.ID, "key_a"}, {a, ann.ID, "key_b"}, {a, ann.ID, ""}, {b, bob.ID, "key_a"}} {
			if err := tx.InsertCLIDevice(ctx, &CLIDevice{ID: id.New("dev"), AccountID: c.acc, UserID: c.usr, CreatedAt: now,
				ExpiresAt: now.Add(time.Hour), KeyID: c.key}); err != nil {
				return err
			}
			if err := tx.InsertCLIRequest(ctx, &CLIRequest{ID: id.New("clr"), DeviceCodeHash: []byte(id.New("d")),
				SelectorHash: []byte(id.New("s")), CodeHash: []byte(id.New("c")), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
				AccountID: c.acc, UserID: c.usr, KeyID: c.key}); err != nil {
				return err
			}
			if err := tx.InsertAppPassword(ctx, &AppPassword{ID: id.New("apw"), AccountID: c.acc, UserID: c.usr, Name: "m",
				Access: AppAccessRead, Prefix: "scp_", SecretHash: []byte(id.New("h")), CreatedAt: now, KeyID: c.key}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var devices, requests, apws int
	err = s.Write(ctx, func(tx *Tx) (err error) {
		if devices, err = tx.RevokeKeyCLIDevices(ctx, a, "key_a", now); err != nil {
			return err
		}
		if requests, err = tx.DeleteKeyCLIRequests(ctx, a, "key_a"); err != nil {
			return err
		}
		apws, err = tx.DeleteKeyAppPasswords(ctx, a, "key_a")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if devices != 1 || requests != 1 || apws != 1 {
		t.Fatalf("counts = %d, %d, %d; want 1, 1, 1", devices, requests, apws)
	}
	if n := countWhere(t, s, "SELECT COUNT(*) FROM cli_devices WHERE revoked_at IS NULL"); n != 3 {
		t.Errorf("live devices = %d, want 3", n)
	}
	if n := countWhere(t, s, "SELECT COUNT(*) FROM cli_device_requests"); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
	if n := countWhere(t, s, "SELECT COUNT(*) FROM app_passwords"); n != 3 {
		t.Errorf("app passwords = %d, want 3", n)
	}
}

// TestHoldKeyWebhooksCoversAnEndpointTheKeyRepointed: an endpoint made by key_old and re-pointed by key_new (url_set_by)
// is held by the revoke of either key, and a key that did neither holds nothing.
func TestHoldKeyWebhooksCoversAnEndpointTheKeyRepointed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hold := func(key string) (*Store, int) {
		s := openTest(t)
		a := newAccountRow(t, s, "A")
		e := newEndpointRow(t, s, a, "https://hooks.example.com/in", "quota.warning")
		e.CreatedBy, e.URLSetBy = "key_old", "key_new"
		if err := s.Write(ctx, func(tx *Tx) error { return tx.UpdateWebhookEndpoint(ctx, e) }); err != nil {
			t.Fatal(err)
		}
		if _, err := s.w.ExecContext(ctx, "UPDATE webhook_endpoints SET created_by = 'key_old' WHERE id = ?", e.ID); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := s.Write(ctx, func(tx *Tx) error {
			var err error
			n, err = tx.HoldKeyWebhooks(ctx, a, key, Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		got, err := s.WebhookEndpoint(ctx, a, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.URLSetBy != "key_new" {
			t.Errorf("url_set_by = %q, want key_new", got.URLSetBy)
		}
		if (n == 1) != (got.KeyRevokedAt != nil) {
			t.Errorf("held count %d but key_revoked_at %v", n, got.KeyRevokedAt)
		}
		return s, n
	}
	if _, n := hold("key_new"); n != 1 {
		t.Errorf("the key that re-pointed it held %d, want 1", n)
	}
	if _, n := hold("key_old"); n != 1 {
		t.Errorf("the key that made it held %d, want 1", n)
	}
	if _, n := hold("key_other"); n != 0 {
		t.Errorf("another key held %d, want 0", n)
	}
}

// TestHoldKeyWebhooksKeepsTheURLKeyAfterAnotherRotatesTheSecret: key_orig made the endpoint, key_k0 re-pointed it, then
// key_k1 rotated its secret. url_set_by and secret_set_by are separate, so the revoke of any of the three holds it
// (count 1) and an unrelated key holds nothing.
func TestHoldKeyWebhooksKeepsTheURLKeyAfterAnotherRotatesTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for key, want := range map[string]int{"key_orig": 1, "key_k0": 1, "key_k1": 1, "key_other": 0} {
		s := openTest(t)
		a := newAccountRow(t, s, "A")
		e := newEndpointRow(t, s, a, "https://hooks.example.com/in", "quota.warning")
		if _, err := s.w.ExecContext(ctx, "UPDATE webhook_endpoints SET created_by = 'key_orig' WHERE id = ?", e.ID); err != nil {
			t.Fatal(err)
		}
		e.URLSetBy, e.SecretSetBy = "key_k0", "key_k1"
		if err := s.Write(ctx, func(tx *Tx) error { return tx.UpdateWebhookEndpoint(ctx, e) }); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := s.Write(ctx, func(tx *Tx) error {
			var err error
			n, err = tx.HoldKeyWebhooks(ctx, a, key, Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		got, err := s.WebhookEndpoint(ctx, a, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.URLSetBy != "key_k0" || got.SecretSetBy != "key_k1" {
			t.Errorf("url_set_by %q, secret_set_by %q; want key_k0, key_k1", got.URLSetBy, got.SecretSetBy)
		}
		if n != want || (want == 1) != (got.KeyRevokedAt != nil) {
			t.Errorf("revoke of %s held %d (key_revoked_at %v), want %d", key, n, got.KeyRevokedAt, want)
		}
	}
}
