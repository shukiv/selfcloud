// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// These tests count hashes and hold every hash slot of the process, so none is parallel: Go runs the serial tests of
// a package before it resumes the parallel ones.

// floodFix is a server with one pending user whose verification link the test holds.
type floodFix struct {
	s    *Server
	acc  string
	user userResponse
	tok  string // the user's live verification token
}

func newFloodFix(t *testing.T) *floodFix {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{})
	acc, key := newAccount(t, s, adminKey(t, s), "Acme")
	rec := call(t, s, "POST", "/api/v1/accounts/"+acc.ID+"/users", key,
		map[string]any{"email": "ann@example.com", "verification": "link"})
	wantStatus(t, rec, 201)
	created := decode[userResponse](t, rec)
	return &floodFix{s: s, acc: acc.ID, user: created, tok: created.Verification.Token}
}

// addToken stores a verification of purpose for the user, used or expired as asked, and returns its secret.
func (fx *floodFix) addToken(t *testing.T, purpose string, used bool, expiresIn time.Duration) string {
	t.Helper()
	secret, hash := auth.NewToken()
	now := store.Now()
	v := &store.Verification{ID: id.New("ver"), UserID: fx.user.ID, Purpose: purpose, TokenHash: hash,
		ExpiresAt: now.Add(expiresIn), CreatedAt: now}
	if used {
		v.UsedAt = &now
	}
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error { return tx.InsertVerification(ctx, v) }); err != nil {
		t.Fatal(err)
	}
	return secret
}

func (fx *floodFix) verify(t *testing.T, token string) (code int, body string) {
	t.Helper()
	rec := call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": token, "password": testPassword})
	return rec.Code, rec.Body.String()
}

func (fx *floodFix) reset(t *testing.T, token string) (code int, body string) {
	t.Helper()
	rec := call(t, fx.s, "POST", "/api/v1/auth/password/reset", "", map[string]any{"token": token, "password": testPassword})
	return rec.Code, rec.Body.String()
}

func TestVerifyAndResetHashNothingForADeadToken(t *testing.T) {
	fx := newFloodFix(t)
	random, _ := auth.NewToken()
	for _, c := range []struct {
		name string
		do   func(*testing.T, string) (int, string)
		purp string
	}{{"verify", fx.verify, store.PurposeVerify}, {"reset", fx.reset, store.PurposeReset}} {
		tokens := map[string]string{
			"random":        random,
			"used":          fx.addToken(t, c.purp, true, time.Hour),
			"expired":       fx.addToken(t, c.purp, false, -time.Hour),
			"other purpose": fx.addToken(t, store.PurposeEmailChange, false, time.Hour),
		}
		for name, tok := range tokens {
			before := auth.HashCount()
			code, body := c.do(t, tok)
			if code != http.StatusBadRequest || !strings.Contains(body, errBadLink.Message) ||
				!strings.Contains(body, string(apierr.InvalidRequest)) {
				t.Errorf("%s with a %s token: %d %s, want the bad-link answer", c.name, name, code, body)
			}
			if n := auth.HashCount() - before; n != 0 {
				t.Errorf("%s with a %s token hashed %d times, want 0", c.name, name, n)
			}
		}
	}
}

func TestVerifyAndResetHashOnceForALiveToken(t *testing.T) {
	fx := newFloodFix(t)
	before := auth.HashCount()
	code, body := fx.verify(t, fx.tok)
	if code != 200 {
		t.Fatalf("verify: %d %s", code, body)
	}
	if n := auth.HashCount() - before; n != 1 {
		t.Errorf("verify hashed %d times, want 1", n)
	}
	tok := fx.addToken(t, store.PurposeReset, false, time.Hour)
	before = auth.HashCount()
	if code, body = fx.reset(t, tok); code != 200 {
		t.Fatalf("reset: %d %s", code, body)
	}
	if n := auth.HashCount() - before; n != 1 {
		t.Errorf("reset hashed %d times, want 1", n)
	}
}

// wantBusy checks the 503 an anonymous call gets when no slot frees, and that it came back within the cap.
func wantBusy(t *testing.T, what string, start time.Time, code int, h http.Header, body string) {
	t.Helper()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("%s took %v, want the 3 s cap", what, d)
	}
	if code != http.StatusServiceUnavailable || !strings.Contains(body, string(apierr.Unavailable)) {
		t.Errorf("%s: %d %s, want 503 unavailable", what, code, body)
	}
	if h.Get("Retry-After") == "" {
		t.Errorf("%s: no Retry-After", what)
	}
}

func TestAnonymousHashCallsAnswerBusyWhenSlotsAreHeld(t *testing.T) {
	fx := newFloodFix(t)
	// A user who can sign in, made before the slots are held.
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": fx.tok, "password": testPassword}), 200)
	resetTok := fx.addToken(t, store.PurposeReset, false, time.Hour)

	lf := newAnyoneFixture(t)
	_, secret := lf.makeAnyone(t, lf.b.ID, map[string]any{"password": "correct horse battery"})

	release := auth.HoldSlots()
	defer release()
	try := func(what string, s *Server, path string, body map[string]any) {
		t.Helper()
		start := time.Now()
		rec := call(t, s, "POST", path, "", body)
		wantBusy(t, what, start, rec.Code, rec.Header(), rec.Body.String())
	}
	try("login", fx.s, "/api/v1/auth/login", map[string]any{"email": "ann@example.com", "password": testPassword})
	try("login of an unknown address", fx.s, "/api/v1/auth/login", map[string]any{"email": "nobody@example.com", "password": testPassword})
	try("reset", fx.s, "/api/v1/auth/password/reset", map[string]any{"token": resetTok, "password": testPassword})
	try("link password", lf.s, "/api/v1/share/open", map[string]any{"secret": secret, "password": "correct horse battery"})

	release()
	if n := auth.FreeSlots(); n != 4 {
		t.Fatalf("%d slots free after release, want 4", n)
	}
	// The busy answers changed nothing: the reset link still works and the new password signs in.
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/auth/password/reset", "", map[string]any{"token": resetTok, "password": "another password 1"}), 200)
	wantStatus(t, login(t, fx.s, "ann@example.com", "another password 1", ""), 200)
	_, rec := lf.tryAnyone(t, secret, "correct horse battery")
	wantStatus(t, rec, 200)
	if n := auth.FreeSlots(); n != 4 {
		t.Fatalf("%d slots free at the end, want 4", n)
	}
}

func TestVerifyWithLiveTokenAnswersBusyAndKeepsTheToken(t *testing.T) {
	fx := newFloodFix(t)
	release := auth.HoldSlots()
	defer release()
	start := time.Now()
	rec := call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": fx.tok, "password": testPassword})
	wantBusy(t, "verify", start, rec.Code, rec.Header(), rec.Body.String())
	release()
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": fx.tok, "password": testPassword}), 200)
}

// TestTokenUsedAfterThePreReadFailsInTheWrite: the token is live when the handler reads it and used by the time it
// writes, because the hash waited for a slot. The write refuses it and sets nothing.
func TestTokenUsedAfterThePreReadFailsInTheWrite(t *testing.T) {
	fx := newFloodFix(t)
	release := auth.HoldSlots()
	defer release()
	done := make(chan int, 1)
	go func() {
		done <- call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": fx.tok, "password": testPassword}).Code
	}()
	time.Sleep(300 * time.Millisecond) // the handler has read the live token and waits for a slot
	ctx := context.Background()
	err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		v, err := tx.VerificationByHash(ctx, auth.HashToken(fx.tok))
		if err != nil {
			return err
		}
		return tx.UseVerification(ctx, v.ID, store.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if code := <-done; code != http.StatusBadRequest {
		t.Fatalf("verify of a token used meanwhile: %d, want 400", code)
	}
	wantError(t, login(t, fx.s, "ann@example.com", testPassword, ""), 401, apierr.Unauthenticated)
	u, err := fx.s.store.User(ctx, fx.acc, fx.user.ID)
	if err != nil || u.PasswordHash != "" || u.Status != store.UserPending {
		t.Fatalf("user after the refused verify = %+v, %v; want pending with no password", u, err)
	}
}

// TestSignedInPasswordChangeWaitsForASlot: a signed-in caller has no cap on its wait, so a busy server slows it
// and does not answer unavailable.
func TestSignedInPasswordChangeWaitsForASlot(t *testing.T) {
	fx := newFloodFix(t)
	rec := call(t, fx.s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": fx.tok, "password": testPassword})
	wantStatus(t, rec, 200)
	sess := sessionFrom(t, fx.s, rec)
	release := auth.HoldSlots()
	defer release()
	time.AfterFunc(4*time.Second, release) // later than the anonymous cap
	start := time.Now()
	rec = callSession(t, fx.s, sess, "POST", "/api/v1/me/password",
		map[string]any{"current_password": testPassword, "new_password": "a new passphrase here"})
	wantStatus(t, rec, 204)
	if d := time.Since(start); d < 3*time.Second {
		t.Errorf("the change finished in %v, before the slots were released", d)
	}
}
