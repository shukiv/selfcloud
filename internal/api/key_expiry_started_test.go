// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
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

// kexEnd is a way a key's hold on what it started can end, or fail to: an expiry, a revoke, a row with no key, a row
// whose key is another account's, and the key of a password session (none). refused says whether the editor or link
// made in the session must stop.
type kexEnd struct {
	name    string
	refused bool
	// apply changes the world; table is the table whose key_id column holds the key behind the thing made (sessions,
	// or cli_devices for a terminal's link).
	apply func(t *testing.T, s *Server, admin, accID, keyID, otherKey, table string)
}

var kexEnds = []kexEnd{
	{"expiry", true, func(t *testing.T, s *Server, _, _, keyID, _, _ string) { krwExpire(t, s, keyID) }},
	{"revoke", true, func(t *testing.T, s *Server, admin, accID, keyID, _, _ string) {
		wantStatus(t, call(t, s, "DELETE", "/api/v1/accounts/"+accID+"/keys/"+keyID, admin, nil), 204)
	}},
	{"no key recorded", false, func(t *testing.T, s *Server, _, _, keyID, _, table string) {
		krwExec(t, s, "UPDATE "+table+" SET key_id = NULL WHERE key_id = ?", keyID)
		krwExpire(t, s, keyID)
	}},
	{"key of another account", true, func(t *testing.T, s *Server, _, _, keyID, otherKey, table string) {
		krwExec(t, s, "UPDATE "+table+" SET key_id = ? WHERE key_id = ?", otherKey, keyID)
	}},
}

// kexOtherKey makes a second account and returns one of its keys.
func kexOtherKey(t *testing.T, s *Server, admin string) string {
	t.Helper()
	other, _ := newAccount(t, s, admin, "Other")
	id, _ := newKey(t, s, admin, other.ID)
	return id
}

// kexOffice opens an editor on the fixture's file for ann in a session a new key started, and returns the key's ID,
// the token and a lock held under it. The lock lets the later PutFile checks run.
func kexOffice(t *testing.T, fx *officeFixture, keyStarted bool) (keyID, tok string) {
	t.Helper()
	fx.grant(t, fx.doc.ID, fx.ann.ID, "editor")
	sess := fx.annSess
	if keyStarted {
		var key string
		keyID, key = newKey(t, fx.s, fx.admin, fx.acc.ID)
		sess = linkSession(t, fx.s, key, fx.acc.ID, fx.ann.ID, nil)
	}
	rec := fx.open(t, sess, fx.doc.ID, "edit")
	wantStatus(t, rec, 200)
	tok = decode[officeJSON](t, rec).Token
	fx.lockFor(t, tok, "kex-lock")
	return keyID, tok
}

func kexPut(t *testing.T, fx *officeFixture, tok string) *httptest.ResponseRecorder {
	t.Helper()
	return fx.wopiCall(t, "POST", nodeRoute(fx.doc.ID)+"/contents", tok, strings.NewReader("changed"),
		map[string]string{"X-WOPI-Override": "PUT", "X-WOPI-Lock": "kex-lock"})
}

// TestKexEditorEndsWhenItsKeyEnds: an editor opened in a key-started session answers CheckFileInfo, GetFile and PutFile
// until the key expires or is revoked, and is refused after; a row with no key is not checked, and a key of another
// account counts as ended.
func TestKexEditorEndsWhenItsKeyEnds(t *testing.T) {
	t.Parallel()
	for _, e := range kexEnds {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			fx := newOfficeFixture(t)
			keyID, tok := kexOffice(t, fx, true)
			other := kexOtherKey(t, fx.s, fx.admin)
			wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID), tok, nil, nil), 200)
			wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID)+"/contents", tok, nil, nil), 200)

			e.apply(t, fx.s, fx.admin, fx.acc.ID, keyID, other, "sessions")

			if e.refused {
				wantWOPIRefused(t, fx, tok)
				return
			}
			wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID), tok, nil, nil), 200)
			wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID)+"/contents", tok, nil, nil), 200)
			wantStatus(t, kexPut(t, fx, tok), 200)
		})
	}
}

// TestKexEditorBeforeExpiryCanSave: a save by an editor of a key-started session works while the key is live.
func TestKexEditorBeforeExpiryCanSave(t *testing.T) {
	t.Parallel()
	fx := newOfficeFixture(t)
	_, tok := kexOffice(t, fx, true)
	wantStatus(t, kexPut(t, fx, tok), 200)
}

// TestKexEditorOfAPasswordSessionIsUnaffected: an editor opened in a password session has no key to expire.
func TestKexEditorOfAPasswordSessionIsUnaffected(t *testing.T) {
	t.Parallel()
	fx := newOfficeFixture(t)
	_, tok := kexOffice(t, fx, false)
	krwExec(t, fx.s, "UPDATE api_keys SET expires_at = ?", time.Now().Add(-time.Minute).UnixMilli())
	wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID), tok, nil, nil), 200)
	wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID)+"/contents", tok, nil, nil), 200)
	wantStatus(t, kexPut(t, fx, tok), 200)
}

// TestKexEditorKeyReadFailureIsNotARefusal: when the key cannot be read the editor's call is a server error, neither
// the refusal of an ended session nor a pass.
func TestKexEditorKeyReadFailureIsNotARefusal(t *testing.T) {
	t.Parallel()
	fx := newOfficeFixture(t)
	_, tok := kexOffice(t, fx, true)
	krwExec(t, fx.s, "ALTER TABLE api_keys RENAME TO api_keys_off")
	wantStatus(t, fx.wopiCall(t, "GET", nodeRoute(fx.doc.ID), tok, nil, nil), 500)
	wantStatus(t, kexPut(t, fx, tok), 500)
}

// kexLinkNode makes a file the fixture's member may read and returns its ID.
func kexLinkNode(t *testing.T, k *krwFixture) string {
	t.Helper()
	s := k.fx.s
	fld := newFolder(t, s, k.fx.key, k.fx.acc.ID, "Team")
	n := putNode(t, s, k.fx.key, fld.ID, "/a.txt", "hello")
	wantStatus(t, call(t, s, "PUT", "/api/v1/nodes/"+n.ID+"/permissions/"+k.usr, k.fx.key,
		map[string]any{"role": "viewer"}), 200)
	return n.ID
}

// kexLinkPath makes a signed link as the session sess.
func kexLinkPath(t *testing.T, k *krwFixture, node string, sess testSession) string {
	t.Helper()
	rec := callSession(t, k.fx.s, sess, "POST", "/api/v1/nodes/"+node+"/links", nil)
	wantStatus(t, rec, 201)
	return urlPath(t, decode[linkJSON](t, rec).URL)
}

// kexDeviceLinkPath signs a link whose maker is the terminal approved in sess (the `d:` maker). No route makes one,
// since a terminal's token is refused where a link is made (decision 125), so it is signed as the server would.
func kexDeviceLinkPath(t *testing.T, k *krwFixture, node string, sess testSession) string {
	t.Helper()
	s := k.fx.s
	approvedToken(t, s, sess)
	db, err := sql.Open("sqlite", s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var dev string
	if err := db.QueryRow("SELECT id FROM cli_devices WHERE account_id = ?", k.fx.acc.ID).Scan(&dev); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	body, err := json.Marshal(linkTokenMaker{AccountID: k.fx.acc.ID, UserID: k.usr, All: true, Audience: auth.CLIAudience,
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli(), Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	tok := s.links.sign(linkClaims{nod: node, acc: k.fx.acc.ID, disp: dispAttachment, exp: now.Add(time.Hour).Unix(),
		by: "d:" + base64.RawURLEncoding.EncodeToString(body), uid: k.usr}, contentTagOf(t, s, k.fx.acc.ID, node))
	return linkPrefix + tok
}

func kexLinkWant(t *testing.T, k *krwFixture, path string, ok bool) {
	t.Helper()
	rec := rawCall(t, k.fx.s, "GET", path, "", "", nil)
	if ok {
		wantStatus(t, rec, 200)
		return
	}
	wantError(t, rec, 410, apierr.LinkExpired)
}

// TestKexSignedLinkEndsWhenItsKeyEnds: a signed link made in a key-started session (the `s:` maker) or by a terminal
// approved in one (the `d:` maker) downloads until the key expires or is revoked, and answers link-expired after; a
// row with no key is not checked, and a key of another account counts as ended.
func TestKexSignedLinkEndsWhenItsKeyEnds(t *testing.T) {
	t.Parallel()
	for _, maker := range []string{"session", "terminal"} {
		for _, e := range kexEnds {
			t.Run(maker+"/"+e.name, func(t *testing.T) {
				t.Parallel()
				k, keySess, _ := kexSetup(t)
				s := k.fx.s
				node := kexLinkNode(t, k)
				other := kexOtherKey(t, s, adminKey(t, s))
				table, path := "sessions", ""
				if maker == "terminal" {
					table, path = "cli_devices", kexDeviceLinkPath(t, k, node, keySess)
				} else {
					path = kexLinkPath(t, k, node, keySess)
				}
				kexLinkWant(t, k, path, true)

				e.apply(t, s, adminKey(t, s), k.fx.acc.ID, k.keyID, other, table)

				kexLinkWant(t, k, path, !e.refused)
			})
		}
	}
}

// TestKexSignedLinkOfAPasswordSessionIsUnaffected: a link made in a password session, or by its terminal, has no key to
// expire.
func TestKexSignedLinkOfAPasswordSessionIsUnaffected(t *testing.T) {
	t.Parallel()
	k, _, pwSess := kexSetup(t)
	node := kexLinkNode(t, k)
	viaSession := kexLinkPath(t, k, node, pwSess)
	viaTerminal := kexDeviceLinkPath(t, k, node, pwSess)
	krwExpire(t, k.fx.s, k.keyID)
	kexLinkWant(t, k, viaSession, true)
	kexLinkWant(t, k, viaTerminal, true)
}

// TestKexSignedLinkKeyReadFailureIsNotARefusal: when the key cannot be read, following a link made in a key-started
// session is a server error, neither link-expired nor a pass.
func TestKexSignedLinkKeyReadFailureIsNotARefusal(t *testing.T) {
	t.Parallel()
	k, keySess, _ := kexSetup(t)
	node := kexLinkNode(t, k)
	path := kexLinkPath(t, k, node, keySess)
	krwExec(t, k.fx.s, "ALTER TABLE api_keys RENAME TO api_keys_off")
	wantStatus(t, rawCall(t, k.fx.s, "GET", path, "", "", nil), 500)
}

// TestKexExternalLinkEndsWhenItsKeyEnds: an external reader's signed link (the `x:` maker) made in a session their
// account's key started stops once that key expires or is revoked.
func TestKexExternalLinkEndsWhenItsKeyEnds(t *testing.T) {
	t.Parallel()
	for _, e := range kexEnds {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			fx := newExtReadFix(t, nil)
			keyB, secret := newKey(t, fx.s, fx.admin, fx.accB.ID)
			sess := linkSession(t, fx.s, secret, fx.accB.ID, fx.b1.ID, nil)
			created := callSession(t, fx.s, sess, "POST", "/api/v1/nodes/"+fx.f.ID+"/links", nil)
			wantStatus(t, created, 201)
			path := strings.TrimPrefix(decode[linkJSON](t, created).URL, fx.s.cfg.PublicURL)
			wantStatus(t, rawCall(t, fx.s, "GET", path, "", "", nil), 200)

			e.apply(t, fx.s, fx.admin, fx.accB.ID, keyB, kexOtherKey(t, fx.s, fx.admin), "sessions")

			rec := rawCall(t, fx.s, "GET", path, "", "", nil)
			if !e.refused {
				wantStatus(t, rec, 200)
				return
			}
			wantError(t, rec, 410, apierr.LinkExpired)
		})
	}
}
