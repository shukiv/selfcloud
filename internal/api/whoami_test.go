// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/mail"
)

// whoamiSession makes a user with a display name and the role, verifies it and returns it and its session.
func whoamiSession(t *testing.T, s *Server, key, accID, email, display, role string) (userResponse, testSession) {
	t.Helper()
	body := map[string]any{"email": email, "display_name": display, "verification": "link"}
	if role != "" {
		body["role"] = role
	}
	rec := call(t, s, "POST", "/api/v1/accounts/"+accID+"/users", key, body)
	wantStatus(t, rec, 201)
	created := decode[userResponse](t, rec)
	rec = call(t, s, "POST", "/api/v1/auth/verify", "",
		map[string]any{"token": created.Verification.Token, "password": testPassword})
	wantStatus(t, rec, 200)
	return created, sessionFrom(t, s, rec)
}

func TestWhoamiNamesASessionUser(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	owner, ownerSess := whoamiSession(t, s, key, acc.ID, "owner@example.com", "Owner Name", "owner")
	member, memberSess := whoamiSession(t, s, key, acc.ID, "member@example.com", "Member Name", "")

	for _, tc := range []struct {
		name string
		user userResponse
		sess testSession
		role string
	}{
		{"owner", owner, ownerSess, "owner"},
		{"member", member, memberSess, "member"},
	} {
		rec := callSession(t, s, tc.sess, "GET", "/api/v1/whoami", nil)
		wantStatus(t, rec, 200)
		got := decode[whoamiResponse](t, rec)
		if got.Kind != "user" || got.User == nil || got.User.ID != tc.user.ID ||
			got.User.Name != tc.user.DisplayName || got.User.Role != tc.role {
			t.Errorf("%s: whoami = %+v", tc.name, got)
		}
		if got.Account == nil || got.Account.ID != acc.ID || got.Account.Name != "Acme" ||
			got.Key != nil || got.Scoped {
			t.Errorf("%s: account, key or scope = %+v", tc.name, got)
		}
		body := rec.Body.String()
		if strings.Contains(body, `"email"`) || strings.Contains(body, `"csrf"`) {
			t.Errorf("%s: the answer names an email or a CSRF token: %s", tc.name, body)
		}
	}
}

func TestWhoamiDeviceTokenIsItsUser(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	_, tok := approvedToken(t, fx.s, fx.memSess)
	rec := call(t, fx.s, "GET", "/api/v1/whoami", tok, nil)
	wantStatus(t, rec, 200)
	got := decode[whoamiResponse](t, rec)
	if got.Kind != "user" || got.User == nil || got.User.ID != fx.member.ID ||
		got.User.Role != fx.member.Role || !got.Scoped {
		t.Errorf("device whoami = %+v", got)
	}
	if got.Account == nil || got.Account.ID != fx.acc.ID || got.Key != nil {
		t.Errorf("device account or key = %+v", got)
	}
}

func TestWhoamiDelegatedTokenIsScoped(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	tok := mintFor(t, fx.s, fx.accKey, fx.acc.ID, map[string]any{"all": true, "user": fx.member.ID})
	rec := call(t, fx.s, "GET", "/api/v1/whoami", tok, nil)
	wantStatus(t, rec, 200)
	got := decode[whoamiResponse](t, rec)
	if got.Kind != "user" || got.User == nil || got.User.ID != fx.member.ID || !got.Scoped {
		t.Errorf("delegated whoami = %+v", got)
	}
	if got.Account == nil || got.Account.ID != fx.acc.ID || got.Key != nil {
		t.Errorf("delegated account or key = %+v", got)
	}
}

func TestWhoamiKeys(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")

	rec := call(t, s, "GET", "/api/v1/whoami", key, nil)
	wantStatus(t, rec, 200)
	account := decode[whoamiResponse](t, rec)
	if account.Kind != "account_key" || account.User != nil || account.Account == nil ||
		account.Account.ID != acc.ID || account.Account.Name != "Acme" ||
		account.Key == nil || account.Key.Name != "test" || account.Scoped {
		t.Errorf("account key whoami = %+v", account)
	}

	rec = call(t, s, "GET", "/api/v1/whoami", admin, nil)
	wantStatus(t, rec, 200)
	install := decode[whoamiResponse](t, rec)
	if install.Kind != "admin_key" || install.User != nil || install.Account != nil ||
		install.Key == nil || install.Key.Name != "test" || install.Scoped {
		t.Errorf("admin key whoami = %+v", install)
	}
}

func TestWhoamiImpersonationAnswersAsTheMember(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, true)
	wantStatus(t, callSession(t, fx.s, fx.adminSess, "PATCH", "/api/v1/me",
		map[string]any{"display_name": "Admin Name"}), 200)
	imp, _ := fx.signedInAsMember(t)
	rec := callSession(t, fx.s, imp, "GET", "/api/v1/whoami", nil)
	wantStatus(t, rec, 200)
	got := decode[whoamiResponse](t, rec)
	if got.Kind != "user" || got.User == nil || got.User.ID != fx.member.ID {
		t.Errorf("impersonation whoami = %+v", got)
	}
	body := rec.Body.String()
	if strings.Contains(body, fx.adminUser.ID) || strings.Contains(body, "Admin Name") ||
		strings.Contains(withoutIDs(body), "impersonat") {
		t.Errorf("the answer names the admin or the impersonation: %s", body)
	}
}

func TestWhoamiIsOpenToAMustChangeUser(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	setMustChange(t, fx.s, fx.acc.ID, fx.member.ID, true)
	wantStatus(t, callSession(t, fx.s, fx.memSess, "GET", "/api/v1/whoami", nil), 200)
}

func TestWhoamiRefusesVisitors(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, accessSecret := fx.makeAnyone(t, fx.deep.ID, nil)
	access, rec := fx.tryAnyone(t, accessSecret, "")
	wantStatus(t, rec, 200)
	_, dropSecret := fx.makeDrop(t, fx.b.ID, nil)
	drop := fx.visitDrop(t, dropSecret, "")

	for name, tok := range map[string]string{"access": access, "drop": drop} {
		if rec := call(t, fx.s, "GET", "/api/v1/whoami", tok, nil); rec.Code != 403 {
			t.Errorf("%s visitor answered %d, want 403: %s", name, rec.Code, rec.Body)
		}
	}
	wantStatus(t, call(t, fx.s, "GET", "/api/v1/whoami", "", nil), 401)
}

func TestWhoamiFailsClosedForAnUnmappedKind(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	for _, kind := range []auth.Kind{auth.KindSystem, auth.Kind("future_kind")} {
		r := httptest.NewRequest("GET", "/api/v1/whoami", nil)
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, &reqInfo{
			principal: &auth.Principal{Kind: kind},
		}))
		rec := httptest.NewRecorder()
		if err := s.handleWhoami(rec, r); err == nil {
			t.Fatalf("%s: the handler answered a kind it does not map", kind)
		} else if e := apierr.From(err); e.Code != apierr.Forbidden {
			t.Fatalf("%s: code %s, want forbidden", kind, e.Code)
		} else {
			s.writeError(rec, r, err)
		}
		wantStatus(t, rec, 403)
		body := rec.Body.String()
		for _, field := range []string{`"user"`, `"account"`, `"key"`} {
			if strings.Contains(body, field) {
				t.Errorf("%s: the refusal holds %s: %s", kind, field, body)
			}
		}
	}
}
