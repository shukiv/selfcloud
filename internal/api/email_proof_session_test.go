// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/mail"
)

// proofFix is the attack of the mailed proof's blind click: account B's key makes user S with the victim's address and
// signs in as S, account V grants a node to that address, and S asks for the proof mail the victim receives.
type proofFix struct {
	s            *Server
	rec          *mail.Recorder
	keyB, keyV   string
	accB, accV   accountJSON
	sID          string
	sSess        testSession
	otherB       testSession // another user of account B
	otherV       testSession // a user of account V
	node         string
	token        string
	victimAddr   string
	displayName  string
	accountName  string
	proofMessage mail.Message
}

func newProofFix(t *testing.T) *proofFix {
	t.Helper()
	fx := &proofFix{rec: &mail.Recorder{}, victimAddr: "victim@example.test", accountName: "Attacker Co"}
	fx.s = newAuthServer(t, fx.rec)
	admin := adminKey(t, fx.s)
	fx.accB, fx.keyB = newAccount(t, fx.s, admin, fx.accountName)
	fx.accV, fx.keyV = newAccount(t, fx.s, admin, "Victim Co")
	enableExternal(t, fx.s, fx.keyB, fx.accB.ID)
	enableExternal(t, fx.s, fx.keyV, fx.accV.ID)
	fld := newFolder(t, fx.s, fx.keyV, fx.accV.ID, "Team")
	fx.node = putNode(t, fx.s, fx.keyV, fld.ID, "/secret.txt", "secret").ID
	wantStatus(t, extGrantCall(t, fx.s, fx.keyV, fx.node, map[string]any{"email": fx.victimAddr, "role": "viewer"}), 200)
	// The key's user has the victim's address with no verification, and signs in by a sign-in link.
	r := call(t, fx.s, "POST", "/api/v1/accounts/"+fx.accB.ID+"/users", fx.keyB,
		map[string]any{"email": fx.victimAddr, "verification": "none"})
	wantStatus(t, r, 201)
	fx.sID = decode[userResponse](t, r).ID
	_, tok := signInLinkOf(t, fx.s, fx.keyB, fx.accB.ID, fx.sID, nil)
	fx.sSess = sessionFrom(t, fx.s, redeem(t, fx.s, tok))
	_, fx.otherB = verifiedUser(t, fx.s, fx.keyB, fx.accB.ID, "other-b@example.test")
	_, fx.otherV = verifiedUser(t, fx.s, fx.keyV, fx.accV.ID, "other-v@example.test")
	fx.token = proveByMail(t, fx.s, fx.sSess, fx.rec)
	fx.proofMessage = fx.rec.Messages()[len(fx.rec.Messages())-1]
	return fx
}

// assertNotProved checks that S is not proved, still reads nothing from V, and the token still works for S.
func (fx *proofFix) assertNotProved(t *testing.T) {
	t.Helper()
	if me := meProof(t, fx.s, fx.sSess); me.EmailProved {
		t.Fatal("the key's user is proved")
	}
	list := decode[extSharedList](t, callSession(t, fx.s, fx.sSess, "GET", "/api/v1/shared/external", nil))
	if len(list.Items) != 0 {
		t.Fatalf("the key's user lists %+v", list.Items)
	}
	wantError(t, callSession(t, fx.s, fx.sSess, "GET", "/api/v1/nodes/"+fx.node, nil), 404, apierr.NotFound)
}

// A: another account's key, signed in as a user with the victim's address, cannot get the victim's link used by anyone
// but that user. A click with no session, in another user's session or by a key or a device token proves nothing and
// leaves the token for the right user.
func TestEmailProofBlindClickProvesNothing(t *testing.T) {
	t.Parallel()
	fx := newProofFix(t)
	body := map[string]any{"token": fx.token}
	// No session: the route's own unauthenticated answer.
	wantError(t, call(t, fx.s, "POST", "/api/v1/auth/email-proof", "", body), 401, apierr.Unauthenticated)
	// Another user of the same account, and a user of the victim's account: the new refusal.
	for name, sess := range map[string]testSession{"same account": fx.otherB, "victim account": fx.otherV} {
		e := wantError(t, redeemProof(t, fx.s, sess, fx.token), 403, apierr.Forbidden)
		if e.Message != "sign in as the user who asked for this link, then open it again" {
			t.Errorf("%s: message %q", name, e.Message)
		}
	}
	// A key and a device token never reach the route.
	if r := call(t, fx.s, "POST", "/api/v1/auth/email-proof", fx.keyB, body); r.Code < 400 {
		t.Fatalf("an account key redeemed: %d", r.Code)
	}
	_, dev := approvedToken(t, fx.s, fx.otherB)
	if r := call(t, fx.s, "POST", "/api/v1/auth/email-proof", dev, body); r.Code < 400 {
		t.Fatalf("a device token redeemed: %d", r.Code)
	}
	fx.assertNotProved(t)
	// None of that burnt the token: S's own session still redeems it (B).
	wantStatus(t, redeemProof(t, fx.s, fx.sSess, fx.token), http.StatusNoContent)
}

// B: the user who asked redeems the same token; a second redeem is the bad-link answer. The mail names the account's
// display name and the address.
func TestEmailProofOwnSessionRedeemsAndMailNamesAccount(t *testing.T) {
	t.Parallel()
	fx := newProofFix(t)
	if !strings.Contains(fx.proofMessage.Body, fx.accountName) || !strings.Contains(fx.proofMessage.Body, fx.victimAddr) {
		t.Fatalf("the proof mail does not name the account and the address: %q", fx.proofMessage.Body)
	}
	wantStatus(t, redeemProof(t, fx.s, fx.sSess, fx.token), http.StatusNoContent)
	if me := meProof(t, fx.s, fx.sSess); !me.EmailProved {
		t.Fatal("the user's own redeem did not prove the address")
	}
	wantError(t, redeemProof(t, fx.s, fx.sSess, fx.token), 400, apierr.InvalidRequest)
}

// C: a reset mailed to the key's user names the account, and redeeming it proves nothing.
func TestEmailProofResetVariantDoesNotProve(t *testing.T) {
	t.Parallel()
	fx := newProofFix(t)
	before := len(fx.rec.Messages())
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/auth/password/forgot", "",
		map[string]any{"email": fx.victimAddr, "account": fx.accB.ID}), 202)
	fx.s.bg.Wait()
	msgs := fx.rec.Messages()
	if len(msgs) != before+1 {
		t.Fatalf("the reset sent %d mails", len(msgs)-before)
	}
	if !strings.Contains(msgs[before].Body, fx.accountName) {
		t.Errorf("the reset mail does not name the account: %q", msgs[before].Body)
	}
	r := call(t, fx.s, "POST", "/api/v1/auth/password/reset", "",
		map[string]any{"token": tokenFromMail(t, msgs[before]), "password": testPassword})
	wantStatus(t, r, 200)
	fx.sSess = sessionFrom(t, fx.s, r)
	fx.assertNotProved(t)
}

// D: the key changes its user's address to the victim's with method email; confirming changes the address and proves
// nothing. The mail names the account.
func TestEmailProofEmailChangeVariantDoesNotProve(t *testing.T) {
	t.Parallel()
	fx := newProofFix(t)
	other, _ := verifiedUser(t, fx.s, fx.keyB, fx.accB.ID, "mover@example.test")
	r := call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.accB.ID+"/users/"+other.ID, fx.keyB,
		map[string]any{"email": "second-victim@example.test", "verification": "email"})
	wantStatus(t, r, 200)
	var msg mail.Message
	for _, m := range fx.rec.Messages() {
		if m.To == "second-victim@example.test" {
			msg = m
		}
	}
	if msg.Body == "" {
		t.Fatal("no confirmation mail went to the new address")
	}
	if !strings.Contains(msg.Body, fx.accountName) {
		t.Errorf("the email-change mail does not name the account: %q", msg.Body)
	}
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/auth/email-change/confirm", "", map[string]any{"token": tokenFromMail(t, msg)}), 200)
	sess := sessionFrom(t, fx.s, login(t, fx.s, "second-victim@example.test", testPassword, fx.accB.ID))
	if me := meProof(t, fx.s, sess); me.EmailProved {
		t.Fatal("the confirmed address is proved")
	}
}

// E: verify-by-mail at creation still proves, and its mail names the account and says what joining means.
func TestEmailProofVerifyByMailNamesAccountAndProves(t *testing.T) {
	t.Parallel()
	rec := &mail.Recorder{}
	s := newAuthServer(t, rec)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme Corp")
	wantStatus(t, call(t, s, "POST", "/api/v1/accounts/"+acc.ID+"/users", key,
		map[string]any{"email": "ann@example.com", "verification": "email"}), 201)
	msg := rec.Messages()[0]
	if !strings.Contains(msg.Body, "Acme Corp") {
		t.Errorf("the verify mail does not name the account: %q", msg.Body)
	}
	r := call(t, s, "POST", "/api/v1/auth/verify", "", map[string]any{"token": tokenFromMail(t, msg), "password": testPassword})
	wantStatus(t, r, 200)
	if me := meProof(t, s, sessionFrom(t, s, r)); !me.EmailProved {
		t.Fatal("a mailed verification did not prove the address")
	}
}
