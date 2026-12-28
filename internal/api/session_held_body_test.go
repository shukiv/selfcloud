// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// A session-only write that mints a credential outliving the session re-reads the session in its write, because the
// body is read after authentication: a caller holding a stolen session can send the headers, wait for the password
// change or the key revoke that ends the session, and then send the body (decisions 125, 236 and 287).

// heldRequest starts a session POST whose body is a pipe and writes its first byte, which returns only once the
// handler is reading the body, so the request has passed authentication. The returned function sends the rest of the
// body, closes it and waits for the answer.
func heldRequest(t *testing.T, s *Server, sess testSession, path string) func(rest string) *httptest.ResponseRecorder {
	t.Helper()
	pr, pw := io.Pipe()
	req := httptest.NewRequest("POST", path, pr)
	req.AddCookie(sess.cookie)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("X-CSRF-Token", sess.csrf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(rec, req)
	}()
	if _, err := pw.Write([]byte("{")); err != nil {
		t.Fatal(err)
	}
	return func(rest string) *httptest.ResponseRecorder {
		t.Helper()
		if _, err := pw.Write([]byte(rest)); err != nil {
			t.Fatal(err)
		}
		pw.Close()
		<-done
		return rec
	}
}

type heldFix struct {
	s      *Server
	admin  string
	acc    accountJSON
	key    string
	userID string
	email  string
	sess   testSession // the member's password session
}

func newHeldFix(t *testing.T) *heldFix {
	t.Helper()
	s := davServer(t)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	u, sess := verifiedUser(t, s, key, acc.ID, "held@example.com")
	return &heldFix{s: s, admin: admin, acc: acc, key: key, userID: u.ID, email: u.Email, sess: sess}
}

// changeFromAnotherSession changes the member's password from a second session, which ends every other session.
func (fx *heldFix) changeFromAnotherSession(t *testing.T) {
	t.Helper()
	other := sessionFrom(t, fx.s, login(t, fx.s, fx.email, testPassword, ""))
	wantStatus(t, callSession(t, fx.s, other, "POST", "/api/v1/me/password",
		map[string]any{"current_password": testPassword, "new_password": "a new passphrase here"}), 204)
}

// keySession makes a session started by a fresh account key, and returns the key's ID too.
func (fx *heldFix) keySession(t *testing.T) (string, string, testSession) {
	t.Helper()
	keyID, key := newKey(t, fx.s, fx.admin, fx.acc.ID)
	return keyID, key, linkSession(t, fx.s, key, fx.acc.ID, fx.userID, nil)
}

func (fx *heldFix) revoke(t *testing.T, keyID string) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/keys/"+keyID, fx.admin, nil), 204)
}

func (fx *heldFix) devices(t *testing.T) int {
	t.Helper()
	d, err := fx.s.store.CLIDevicesOf(context.Background(), fx.acc.ID, fx.userID, fx.s.store.Clock())
	if err != nil {
		t.Fatal(err)
	}
	return len(d)
}

// cliHeld starts a sign-in, holds the approval of its code with sess, runs during, then sends the body. It returns
// the approval's answer and the poll after it.
func (fx *heldFix) cliHeld(t *testing.T, sess testSession, during func()) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	st := cliStart(t, fx.s)
	finish := heldRequest(t, fx.s, sess, "/api/v1/auth/cli/approve")
	during()
	rec := finish(`"user_code":"` + st.UserCode + `"}`)
	return rec, cliPoll(t, fx.s, st.DeviceCode)
}

func TestCLIApproveHeldAcrossPasswordChange(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	rec, poll := fx.cliHeld(t, fx.sess, func() { fx.changeFromAnotherSession(t) })
	wantError(t, rec, 401, apierr.Unauthenticated)
	if poll.Code == 200 || fx.devices(t) != 0 {
		t.Fatalf("a device token came of an approval the ended session sent: poll %d %s, %d devices", poll.Code, poll.Body, fx.devices(t))
	}
}

func TestCLIApproveHeldAcrossKeyRevoke(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	keyID, _, sess := fx.keySession(t)
	rec, poll := fx.cliHeld(t, sess, func() { fx.revoke(t, keyID) })
	wantError(t, rec, 401, apierr.Unauthenticated)
	if poll.Code == 200 || fx.devices(t) != 0 {
		t.Fatalf("a device token came of an approval the revoked key's session sent: poll %d %s, %d devices", poll.Code, poll.Body, fx.devices(t))
	}
}

func TestAppPasswordCreateHeldAcrossPasswordChange(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	finish := heldRequest(t, fx.s, fx.sess, "/api/v1/me/app-passwords")
	fx.changeFromAnotherSession(t)
	wantError(t, finish(`"name":"mount"}`), 401, apierr.Unauthenticated)
	if n := apwHeld(t, fx.s, fx.acc.ID, fx.userID); n != 0 {
		t.Fatalf("an ended session made %d app passwords", n)
	}
}

func TestAppPasswordCreateHeldAcrossKeyRevoke(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	keyID, _, sess := fx.keySession(t)
	finish := heldRequest(t, fx.s, sess, "/api/v1/me/app-passwords")
	fx.revoke(t, keyID)
	wantError(t, finish(`"name":"mount"}`), 401, apierr.Unauthenticated)
	if n := apwHeld(t, fx.s, fx.acc.ID, fx.userID); n != 0 {
		t.Fatalf("a revoked key's session made %d app passwords", n)
	}
}

// A live session still approves and creates, and both credentials carry the session's key.
func TestHeldWritesWithALiveSessionCarryTheKey(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	keyID, _, sess := fx.keySession(t)
	rec, poll := fx.cliHeld(t, sess, func() {})
	wantStatus(t, rec, 200)
	wantStatus(t, poll, 200)
	devs, err := fx.s.store.CLIDevicesOf(context.Background(), fx.acc.ID, fx.userID, fx.s.store.Clock())
	if err != nil || len(devs) != 1 || devs[0].KeyID != keyID {
		t.Fatalf("devices %+v, err %v; want one with key %q", devs, err, keyID)
	}
	wantStatus(t, heldRequest(t, fx.s, sess, "/api/v1/me/app-passwords")(`"name":"mount"}`), 201)
	apws, err := fx.s.store.AppPasswords(context.Background(), fx.acc.ID, fx.userID)
	if err != nil || len(apws) != 1 || apws[0].KeyID != keyID {
		t.Fatalf("app passwords %+v, err %v; want one with key %q", apws, err, keyID)
	}
}

// A disable ends the user's sessions; this holds the body across it, so a session the disable missed would still
// be refused by the owner-state check in the write.
func TestAppPasswordCreateHeldAcrossUserDisable(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	finish := heldRequest(t, fx.s, fx.sess, "/api/v1/me/app-passwords")
	setUserStatus(t, fx.s, fx.key, fx.acc.ID, fx.userID, "disabled")
	wantError(t, finish(`"name":"mount"}`), 401, apierr.Unauthenticated)
	setUserStatus(t, fx.s, fx.key, fx.acc.ID, fx.userID, "active")
	if n := apwHeld(t, fx.s, fx.acc.ID, fx.userID); n != 0 {
		t.Fatalf("a disabled user's held request made %d app passwords", n)
	}
}

// A suspend ends no session, so the write reads the account's state again too.
func TestAppPasswordCreateHeldAcrossAccountSuspend(t *testing.T) {
	t.Parallel()
	fx := newHeldFix(t)
	finish := heldRequest(t, fx.s, fx.sess, "/api/v1/me/app-passwords")
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.acc.ID, fx.admin, map[string]any{"status": "suspended"}), 200)
	wantError(t, finish(`"name":"mount"}`), 403, apierr.AccountSuspended)
	if n := apwHeld(t, fx.s, fx.acc.ID, fx.userID); n != 0 {
		t.Fatalf("a suspended account's held request made %d app passwords", n)
	}
}
