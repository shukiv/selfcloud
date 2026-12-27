// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// TestDisabledNeverVerifiedUserComesBackAsPending: a user who never verified and was disabled returns to pending,
// not to a 409 dead end, so the owner can send the verification as for any pending user.
func TestDisabledNeverVerifiedUserComesBackAsPending(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	base := "/api/v1/accounts/" + acc.ID + "/users"
	created := decode[userResponse](t, call(t, s, "POST", base, key,
		map[string]any{"email": "ann@example.com", "verification": "link"}))
	one := base + "/" + created.ID

	// Pending (never disabled) still cannot be activated without verifying.
	wantError(t, call(t, s, "PATCH", one, key, map[string]any{"status": "active"}), 409, apierr.Conflict)

	wantStatus(t, call(t, s, "PATCH", one, key, map[string]any{"status": "disabled"}), 200)
	// A disabled user gets no verification until it is brought back.
	wantError(t, call(t, s, "POST", one+"/verification", key, map[string]any{"method": "link"}), 409, apierr.Conflict)

	got := decode[userResponse](t, wantStatusRec(t, call(t, s, "PATCH", one, key, map[string]any{"status": "active"}), 200))
	if got.Status != store.UserPending || got.VerifiedAt != nil {
		t.Fatalf("after enable = status %q verified %v, want pending and never verified", got.Status, got.VerifiedAt)
	}
	// No sessions exist and the user cannot sign in before verifying.
	if rec := login(t, s, "ann@example.com", testPassword, ""); rec.Code == 200 {
		t.Fatalf("a pending user signed in")
	}

	// The invite link issued before the disable no longer works.
	wantError(t, call(t, s, "POST", "/api/v1/auth/verify", "",
		map[string]any{"token": created.Verification.Token, "password": testPassword}), 400, apierr.InvalidRequest)

	r := call(t, s, "POST", one+"/verification", key, map[string]any{"method": "link"})
	wantStatus(t, r, 200)
	token := decode[userResponse](t, r).Verification.Token
	if token == "" {
		t.Fatal("no verification link after the user came back")
	}
	wantStatus(t, call(t, s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": token, "password": testPassword}), 200)
	after := decode[userResponse](t, call(t, s, "GET", one, key, nil))
	if after.Status != store.UserActive || after.VerifiedAt == nil {
		t.Fatalf("after verify = %+v, want active", after)
	}
}

// TestDisabledVerifiedUserComesBackActive: a user who verified before keeps the old path back to active.
func TestDisabledVerifiedUserComesBackActive(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	base := "/api/v1/accounts/" + acc.ID + "/users"
	ann, sess := verifiedUser(t, s, key, acc.ID, "ann@example.com")
	one := base + "/" + ann.ID
	wantStatus(t, call(t, s, "PATCH", one, key, map[string]any{"status": "disabled"}), 200)
	wantError(t, callSession(t, s, sess, "GET", "/api/v1/me", nil), 401, apierr.Unauthenticated)
	got := decode[userResponse](t, wantStatusRec(t, call(t, s, "PATCH", one, key, map[string]any{"status": "active"}), 200))
	if got.Status != store.UserActive {
		t.Fatalf("status = %q, want active", got.Status)
	}
	wantStatus(t, login(t, s, "ann@example.com", testPassword, ""), 200)
}

// disableAndEnable disables a user and enables it again, as the owner does.
func disableAndEnable(t *testing.T, s *Server, key, accID, usrID string) {
	t.Helper()
	p := userPath(accID, usrID)
	wantStatus(t, call(t, s, "PATCH", p, key, map[string]any{"status": "disabled"}), 200)
	wantStatus(t, call(t, s, "PATCH", p, key, map[string]any{"status": "active"}), 200)
}

// TestDisableVoidsAResetLink: a reset link issued before a disable does not work after the owner enables the user again.
func TestDisableVoidsAResetLink(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	usr, _ := verifiedUser(t, s, key, acc.ID, "reset@example.com")
	tok := decode[verificationJSON](t, call(t, s, "POST", userPath(acc.ID, usr.ID)+"/password-reset", key,
		map[string]any{"method": "link"})).Token
	if tok == "" {
		t.Fatal("no reset token")
	}
	disableAndEnable(t, s, key, acc.ID, usr.ID)
	wantError(t, call(t, s, "POST", "/api/v1/auth/password/reset", "",
		map[string]any{"token": tok, "password": "another correct horse"}), 400, apierr.InvalidRequest)
}

// TestDisableVoidsAPendingEmailChange: a pending email change dies with the disable: its link changes no address after
// the re-enable.
func TestDisableVoidsAPendingEmailChange(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	usr, _ := verifiedUser(t, s, key, acc.ID, "old@example.com")
	pending := decode[userAnswer](t, call(t, s, "PATCH", userPath(acc.ID, usr.ID), key,
		map[string]any{"email": "new@example.com", "verification": "link"}))
	if pending.Verification == nil || pending.Verification.Token == "" {
		t.Fatal("no email-change token")
	}
	disableAndEnable(t, s, key, acc.ID, usr.ID)
	wantError(t, call(t, s, "POST", "/api/v1/auth/email-change/confirm", "",
		map[string]any{"token": pending.Verification.Token}), 400, apierr.InvalidRequest)
	if got := emailOf(t, s, key, acc.ID, usr.ID); got.Email != "old@example.com" {
		t.Errorf("address after the dead link = %q, want the old one", got.Email)
	}
}
