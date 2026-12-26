// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

// These tests hold every hash slot, so none of them runs in parallel with another test that hashes.

func TestSlotWaitIsBounded(t *testing.T) {
	release := HoldSlots()
	defer release()
	ctx := WithSlotWait(context.Background(), 100*time.Millisecond)
	start := time.Now()
	_, err := HashPassword(ctx, "a long enough password")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("HashPassword with all slots held = %v, want ErrBusy", err)
	}
	if d := time.Since(start); d < 90*time.Millisecond || d > 3*time.Second {
		t.Errorf("waited %v, want about 100ms", d)
	}
	if _, err := VerifyPassword(ctx, "$argon2id$v=19$m=8,t=1,p=1$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA", "x"); !errors.Is(err, ErrBusy) {
		t.Errorf("VerifyPassword with all slots held = %v, want ErrBusy", err)
	}
	release()
	if n := FreeSlots(); n != cap(hashSlots) {
		t.Fatalf("%d slots free after release, want %d", n, cap(hashSlots))
	}
}

func TestSlotWaitTakesASlotThatFrees(t *testing.T) {
	release := HoldSlots()
	defer release()
	time.AfterFunc(50*time.Millisecond, release)
	if _, err := HashPassword(WithSlotWait(context.Background(), 5*time.Second), "a long enough password"); err != nil {
		t.Fatalf("HashPassword = %v, want it to take the freed slot", err)
	}
	if n := FreeSlots(); n != cap(hashSlots) {
		t.Fatalf("%d slots free after the hash, want %d", n, cap(hashSlots))
	}
}

func TestPlainWaitHasNoLimitOfItsOwn(t *testing.T) {
	release := HoldSlots()
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := HashPassword(ctx, "a long enough password"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a plain wait ended with %v, want the context's own deadline", err)
	}
}
