// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

const (
	holdOwnURL   = "https://hooks.example.com/in"
	holdAttacker = "https://attacker.example.com/in"
)

func holdPatch(t *testing.T, fx *webhookFixture, hook, key string, body map[string]any) int {
	t.Helper()
	return call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, body).Code
}

func holdRotate(t *testing.T, fx *webhookFixture, hook, key string) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", key, nil), 200)
}

func holdMessageOf(t *testing.T, fx *webhookFixture, hook, key, state string) string {
	t.Helper()
	return wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"state": state}), 409, apierr.Conflict).Message
}

func wantHeld(t *testing.T, fx *webhookFixture, hook string, held bool) {
	t.Helper()
	if e := fx.endpoint(t, hook); (e.KeyRevokedAt != nil) != held {
		t.Fatalf("key_revoked_at = %v, want held %v", e.KeyRevokedAt, held)
	}
}

// TestHoldOwnerURLRepointedByRevokedKey: a key re-pointed the URL and was revoked, the secret is a good key's. A rotation
// does not release it; the URL saved again does, and state active then works.
func TestHoldOwnerURLRepointedByRevokedKey(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	_, good := newKey(t, fx.s, admin, fx.acc.ID)
	badID, bad := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, good)
	if c := holdPatch(t, fx, hook, bad, map[string]any{"url": holdAttacker}); c != 200 {
		t.Fatalf("repoint = %d", c)
	}
	revokeKey(t, fx, badID)
	wantHeld(t, fx, hook, true)

	holdRotate(t, fx, hook, good)
	wantHeld(t, fx, hook, true)
	if m := holdMessageOf(t, fx, hook, good, "active"); m != heldURLText {
		t.Errorf("message = %q", m)
	}
	if c := holdPatch(t, fx, hook, good, map[string]any{"url": holdAttacker}); c != 200 {
		t.Fatalf("same URL = %d", c)
	}
	if e := fx.endpoint(t, hook); e.KeyRevokedAt != nil || e.State != store.WebhookPaused || e.URLSetBy == badID {
		t.Fatalf("after the re-save: %s, %v, %q", e.State, e.KeyRevokedAt, e.URLSetBy)
	}
	if c := holdPatch(t, fx, hook, good, map[string]any{"state": "active"}); c != 200 {
		t.Fatalf("active = %d", c)
	}
}

// TestHoldOwnerSecretRotatedByRevokedKey: a key rotated the secret and was revoked, the URL is a good key's. A new URL
// does not release it; a rotation by the good key does.
func TestHoldOwnerSecretRotatedByRevokedKey(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	_, good := newKey(t, fx.s, admin, fx.acc.ID)
	badID, bad := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, good)
	holdRotate(t, fx, hook, bad)
	revokeKey(t, fx, badID)

	if c := holdPatch(t, fx, hook, good, map[string]any{"url": "https://hooks.example.com/new"}); c != 200 {
		t.Fatalf("new URL = %d", c)
	}
	wantHeld(t, fx, hook, true)
	if m := holdMessageOf(t, fx, hook, good, "active"); m != heldSecretText {
		t.Errorf("message = %q", m)
	}
	holdRotate(t, fx, hook, good)
	wantHeld(t, fx, hook, false)
	if c := holdPatch(t, fx, hook, good, map[string]any{"state": "active"}); c != 200 {
		t.Fatalf("active = %d", c)
	}
}

// TestHoldOwnerSameURLOnDisabledIsAReSave: the same URL does not leave disabled and keeps the failure count, with or
// without a state.
func TestHoldOwnerSameURLOnDisabledIsAReSave(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	_, key := newKey(t, fx.s, adminKey(t, fx.s), fx.acc.ID)
	hook := hookBy(t, fx, key)
	disableEndpoint(t, fx, hook, "failing")
	if c := holdPatch(t, fx, hook, key, map[string]any{"url": holdOwnURL}); c != 200 {
		t.Fatalf("re-save = %d", c)
	}
	if e := fx.endpoint(t, hook); e.State != store.WebhookDisabled || e.ConsecutiveFailures != 7 {
		t.Fatalf("after the re-save: %s, %d failures", e.State, e.ConsecutiveFailures)
	}
	wantError(t, call(t, fx.s, "PATCH", fx.base()+"/"+hook, key, map[string]any{"url": holdOwnURL, "state": "active"}), 409, apierr.Conflict)
	if e := fx.endpoint(t, hook); e.State != store.WebhookDisabled {
		t.Fatalf("state = %s", e.State)
	}
}

// TestHoldOwnerExpiredKeyCountsAsLeft: an expired URL owner keeps the hold through a rotation; the same URL saved by a
// usable key clears it.
func TestHoldOwnerExpiredKeyCountsAsLeft(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	oldID, old := newKey(t, fx.s, admin, fx.acc.ID)
	_, good := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, old)
	krwExpire(t, fx.s, oldID)
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.HoldKeyWebhooks(ctx, fx.acc.ID, oldID, store.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	holdRotate(t, fx, hook, good)
	wantHeld(t, fx, hook, true)
	if c := holdPatch(t, fx, hook, good, map[string]any{"url": holdOwnURL}); c != 200 {
		t.Fatalf("re-save = %d", c)
	}
	wantHeld(t, fx, hook, false)
}

// TestHoldOwnerRotationAcrossRevokeKeepsTheHold: the URL owner is revoked between a rotation's authentication and its
// write; the rotation by a good key leaves the hold set.
func TestHoldOwnerRotationAcrossRevokeKeepsTheHold(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	admin := adminKey(t, fx.s)
	_, creator := newKey(t, fx.s, admin, fx.acc.ID)
	urlID, urlKey := newKey(t, fx.s, admin, fx.acc.ID)
	_, rotator := newKey(t, fx.s, admin, fx.acc.ID)
	hook := hookBy(t, fx, creator)
	if c := holdPatch(t, fx, hook, urlKey, map[string]any{"url": holdAttacker}); c != 200 {
		t.Fatalf("repoint = %d", c)
	}
	fx.s.beforeWrite = func() {
		fx.s.beforeWrite = nil
		revokeKey(t, fx, urlID)
	}
	wantStatus(t, call(t, fx.s, "POST", fx.base()+"/"+hook+"/secret", rotator, nil), 200)
	wantHeld(t, fx, hook, true)
}

// TestHoldOwnerUnknownKeyCountsAsLeft: an owner ID with no key row is not usable.
func TestHoldOwnerUnknownKeyCountsAsLeft(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	_, good := newKey(t, fx.s, adminKey(t, fx.s), fx.acc.ID)
	hook := hookBy(t, fx, good)
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		e, err := tx.WebhookEndpoint(ctx, fx.acc.ID, hook)
		if err != nil {
			return err
		}
		now := store.Now()
		e.URLSetBy, e.KeyRevokedAt, e.State = "no-such-key", &now, store.WebhookPaused
		return tx.UpdateWebhookEndpoint(ctx, e)
	}); err != nil {
		t.Fatal(err)
	}
	holdRotate(t, fx, hook, good)
	wantHeld(t, fx, hook, true)
	if m := holdMessageOf(t, fx, hook, good, "active"); m != heldURLText {
		t.Errorf("message = %q", m)
	}
}

// TestHoldOwnerSameURLFromOwnerSessionIsForbidden: only the account key writes webhooks.
func TestHoldOwnerSameURLFromOwnerSessionIsForbidden(t *testing.T) {
	t.Parallel()
	fx := newWebhookFixture(t)
	hook := hookBy(t, fx, fx.key)
	wantError(t, callSession(t, fx.s, fx.owner, "PATCH", fx.base()+"/"+hook, map[string]any{"url": holdOwnURL}), 403, apierr.Forbidden)
}
