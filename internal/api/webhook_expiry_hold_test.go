// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// expiryHook registers an endpoint on the receiver with key, and returns its ID.
func expiryHook(t *testing.T, wf *workerFixture, key string) string {
	t.Helper()
	rec := call(t, wf.s, "POST", wf.base(), key, map[string]any{"url": wf.url("/in"), "events": []string{"file.created"}})
	wantStatus(t, rec, 201)
	return decode[struct {
		ID string `json:"id"`
	}](t, rec).ID
}

// wantWaiting checks that the endpoint's only delivery is still pending with the attempts and the due time it had.
func wantWaiting(t *testing.T, wf *workerFixture, hook string, before []*store.WebhookDelivery) {
	t.Helper()
	after := wf.deliveriesOf(t, hook)
	if len(after) != 1 || len(before) != 1 {
		t.Fatalf("deliveries: %d before, %d after, want 1", len(before), len(after))
	}
	if after[0].State != "pending" || after[0].Attempts != before[0].Attempts || after[0].Attempts != 0 ||
		!after[0].NextAttemptAt.Equal(before[0].NextAttemptAt) {
		t.Fatalf("delivery = %s, attempts %d, next %v; was %d, %v", after[0].State, after[0].Attempts,
			after[0].NextAttemptAt, before[0].Attempts, before[0].NextAttemptAt)
	}
}

// wantHoldCause checks that the account has exactly one webhook.hold entry, for this endpoint, with counts and this
// cause only.
func wantHoldCause(t *testing.T, wf *workerFixture, hook, cause string) {
	t.Helper()
	entries := auditActionsOf(t, wf.s, wf.acc.ID, "webhook.hold")
	if len(entries) != 1 {
		t.Fatalf("%d webhook.hold entries, want 1", len(entries))
	}
	d := entries[0].Details
	if len(d) != 2 || d["webhooks_held"] != float64(1) || d["cause"] != cause ||
		entries[0].Target != hook || entries[0].ActorID != "webhooks" {
		t.Fatalf("audit = %v, target %q, actor %q; want %s, %s, webhooks", d, entries[0].Target, entries[0].ActorID, cause, hook)
	}
}

func wantRequests(t *testing.T, wf *workerFixture, n int) {
	t.Helper()
	if got := len(wf.rc.received()); got != n {
		t.Fatalf("receiver got %d requests, want %d", got, n)
	}
}

// TestExpiredURLOwnerHoldsAtDelivery: the key that last set the URL expires after the delivery was queued. The first
// delivery after finds the endpoint held, sends nothing and leaves the delivery as it was. The audit entry holds
// counts.
func TestExpiredURLOwnerHoldsAtDelivery(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	_, good := newKey(t, wf.s, admin, wf.acc.ID)
	badID, bad := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, good)
	if c := holdPatch(t, wf.webhookFixture, hook, bad, map[string]any{"url": wf.url("/other")}); c != 200 {
		t.Fatalf("repoint = %d", c)
	}
	wf.emit(t, "a")
	before := wf.deliveriesOf(t, hook)
	krwExpire(t, wf.s, badID)

	wf.drain(t)
	wantRequests(t, wf, 0)
	e := wf.endpoint(t, hook)
	if e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	wantWaiting(t, wf, hook, before)

	// A second round keeps the first key_revoked_at and writes no second entry.
	first := *e.KeyRevokedAt
	wf.drain(t)
	if again := wf.endpoint(t, hook); again.KeyRevokedAt == nil || !again.KeyRevokedAt.Equal(first) {
		t.Fatalf("key_revoked_at moved: %v -> %v", first, again.KeyRevokedAt)
	}
	wantHoldCause(t, wf, hook, "key_expired")
}

// TestExpiredSecretOwnerHoldsAtDelivery: the key that last rotated the secret expired.
func TestExpiredSecretOwnerHoldsAtDelivery(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	_, good := newKey(t, wf.s, admin, wf.acc.ID)
	badID, bad := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, good)
	holdRotate(t, wf.webhookFixture, hook, bad)
	wf.emit(t, "a")
	before := wf.deliveriesOf(t, hook)
	krwExpire(t, wf.s, badID)

	wf.drain(t)
	wantRequests(t, wf, 0)
	if e := wf.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	wantWaiting(t, wf, hook, before)
	wantHoldCause(t, wf, hook, "key_expired")
}

// TestUsableOwnersDeliver: both owners are live keys, so the delivery is sent and the endpoint is untouched.
func TestUsableOwnersDeliver(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	_, a := newKey(t, wf.s, admin, wf.acc.ID)
	_, b := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, a)
	holdRotate(t, wf.webhookFixture, hook, b)
	wf.emit(t, "a")
	wf.drain(t)
	wantRequests(t, wf, 1)
	if e := wf.endpoint(t, hook); e.State != store.WebhookActive || e.KeyRevokedAt != nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	if n := len(auditActionsOf(t, wf.s, wf.acc.ID, "webhook.hold")); n != 0 {
		t.Fatalf("%d webhook.hold entries, want 0", n)
	}
}

// TestRevokedOwnerStillHolds: a revoke holds at once, as before, and the delivery waits.
func TestRevokedOwnerStillHolds(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	badID, bad := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, bad)
	wf.emit(t, "a")
	before := wf.deliveriesOf(t, hook)
	revokeKey(t, wf.webhookFixture, badID)
	wantHeld(t, wf.webhookFixture, hook, true)
	wf.drain(t)
	wantRequests(t, wf, 0)
	wantWaiting(t, wf, hook, before)
	if n := len(auditActionsOf(t, wf.s, wf.acc.ID, "webhook.hold")); n != 0 {
		t.Fatalf("%d webhook.hold entries after a revoke, want 0", n)
	}
}

// TestRowWithoutOwnersFallsBackToCreator: a row made before migration 0078 has no url_set_by and secret_set_by, so the
// creator owns both.
func TestRowWithoutOwnersFallsBackToCreator(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	badID, bad := newKey(t, wf.s, adminKey(t, wf.s), wf.acc.ID)
	hook := expiryHook(t, wf, bad)
	ctx := context.Background()
	if err := wf.s.store.Write(ctx, func(tx *store.Tx) error {
		e, err := tx.WebhookEndpoint(ctx, wf.acc.ID, hook)
		if err != nil {
			return err
		}
		e.URLSetBy, e.SecretSetBy = "", ""
		return tx.UpdateWebhookEndpoint(ctx, e)
	}); err != nil {
		t.Fatal(err)
	}
	wf.emit(t, "a")
	krwExpire(t, wf.s, badID)
	wf.drain(t)
	wantRequests(t, wf, 0)
	wantHeld(t, wf.webhookFixture, hook, true)
	wantHoldCause(t, wf, hook, "key_expired")
}

// TestKeyReadFaultIsNotAHold: when the owners cannot be read the claim fails, nothing is sent and the endpoint is not
// held; the next round succeeds.
func TestKeyReadFaultIsNotAHold(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	_, good := newKey(t, wf.s, adminKey(t, wf.s), wf.acc.ID)
	hook := expiryHook(t, wf, good)
	wf.emit(t, "a")
	var faults atomic.Int32
	wf.s.store.SetWebhookOwnerCheck(func(ctx context.Context, tx *store.Tx, e *store.WebhookEndpoint, at time.Time) (string, error) {
		if faults.Add(1) == 1 {
			return "", errors.New("key read fault")
		}
		return webhookOwnersUsable(ctx, tx, e, at)
	})
	if n := wf.w.round(context.Background()); n != 0 {
		t.Fatalf("a failed claim started %d lanes", n)
	}
	wf.w.wg.Wait()
	wantRequests(t, wf, 0)
	if e := wf.endpoint(t, hook); e.State != store.WebhookActive || e.KeyRevokedAt != nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	wf.drain(t)
	wantRequests(t, wf, 1)
}

// TestClearedHoldSendsTheQueuedDelivery: after the hold, a live key saves the URL again and rotates the secret, the
// endpoint is set active, and the delivery that waited is sent.
func TestClearedHoldSendsTheQueuedDelivery(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	badID, bad := newKey(t, wf.s, admin, wf.acc.ID)
	_, good := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, bad)
	wf.emit(t, "a")
	krwExpire(t, wf.s, badID)
	wf.drain(t)
	wantRequests(t, wf, 0)
	wantHeld(t, wf.webhookFixture, hook, true)

	if c := holdPatch(t, wf.webhookFixture, hook, good, map[string]any{"url": wf.url("/in")}); c != 200 {
		t.Fatalf("re-save = %d", c)
	}
	holdRotate(t, wf.webhookFixture, hook, good)
	wantHeld(t, wf.webhookFixture, hook, false)
	if c := holdPatch(t, wf.webhookFixture, hook, good, map[string]any{"state": "active"}); c != 200 {
		t.Fatalf("active = %d", c)
	}
	wf.drain(t)
	wantRequests(t, wf, 1)
	if d := wf.deliveriesOf(t, hook); len(d) != 1 || d[0].State != "delivered" {
		t.Fatalf("deliveries = %v", d)
	}
}

// TestOldRevokedOwnerIsHeldAtDelivery: a key revoked before revokes held webhooks left its endpoint active with no
// key_revoked_at. The first due delivery holds it, with the cause key_revoked.
func TestOldRevokedOwnerIsHeldAtDelivery(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	badID, bad := newKey(t, wf.s, adminKey(t, wf.s), wf.acc.ID)
	hook := expiryHook(t, wf, bad)
	wf.emit(t, "a")
	before := wf.deliveriesOf(t, hook)
	krwExec(t, wf.s, "UPDATE api_keys SET revoked_at = ? WHERE id = ?", time.Now().Add(-time.Minute).UnixMilli(), badID)
	wantHeld(t, wf.webhookFixture, hook, false)

	wf.drain(t)
	wantRequests(t, wf, 0)
	if e := wf.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	wantWaiting(t, wf, hook, before)
	wantHoldCause(t, wf, hook, "key_revoked")
}

// TestHoldClearedWhileAnOwnerStayedRevokedIsHeldAgain: the old clearing rules could leave an endpoint active with a
// revoked owner. The next due delivery holds it again.
func TestHoldClearedWhileAnOwnerStayedRevokedIsHeldAgain(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	badID, bad := newKey(t, wf.s, adminKey(t, wf.s), wf.acc.ID)
	hook := expiryHook(t, wf, bad)
	wf.emit(t, "a")
	revokeKey(t, wf.webhookFixture, badID)
	wantHeld(t, wf.webhookFixture, hook, true)
	krwExec(t, wf.s, "UPDATE webhook_endpoints SET key_revoked_at = NULL, state = 'active' WHERE id = ?", hook)

	wf.drain(t)
	wantRequests(t, wf, 0)
	if e := wf.endpoint(t, hook); e.State != store.WebhookPaused || e.KeyRevokedAt == nil {
		t.Fatalf("state %s, key_revoked_at %v", e.State, e.KeyRevokedAt)
	}
	wantHoldCause(t, wf, hook, "key_revoked")
}

// TestRevokedOwnerOutranksExpiredOwner: one owner is revoked and the other has expired; the cause is key_revoked.
func TestRevokedOwnerOutranksExpiredOwner(t *testing.T) {
	t.Parallel()
	wf := newWorkerFixture(t)
	admin := adminKey(t, wf.s)
	_, good := newKey(t, wf.s, admin, wf.acc.ID)
	revID, rev := newKey(t, wf.s, admin, wf.acc.ID)
	expID, exp := newKey(t, wf.s, admin, wf.acc.ID)
	hook := expiryHook(t, wf, good)
	if c := holdPatch(t, wf.webhookFixture, hook, rev, map[string]any{"url": wf.url("/other")}); c != 200 {
		t.Fatalf("repoint = %d", c)
	}
	holdRotate(t, wf.webhookFixture, hook, exp)
	wf.emit(t, "a")
	krwExec(t, wf.s, "UPDATE api_keys SET revoked_at = ? WHERE id = ?", time.Now().Add(-time.Minute).UnixMilli(), revID)
	krwExpire(t, wf.s, expID)

	wf.drain(t)
	wantRequests(t, wf, 0)
	wantHoldCause(t, wf, hook, "key_revoked")
}
