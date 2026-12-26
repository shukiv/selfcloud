// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
)

// extFix is an account with a key-set user, group and team space, an owner's session, and an installation admin's session.
type extFix struct {
	s        *Server
	acc      accountJSON
	key      string
	owner    userResponse
	ownerSes testSession
	victim   userResponse
	group    groupJSON
	team     folderJSON
	adminSes testSession
}

func newExtFix(t *testing.T) *extFix {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Admin.TenantAccess = true })
	admin := adminKey(t, s)
	_, adminSes := newAdminUser(t, s, admin, "root@example.com")
	acc, key := newAccount(t, s, admin, "Acme")
	base := "/api/v1/accounts/" + acc.ID
	owner, ownerSes := verifiedUser(t, s, key, acc.ID, "owner@example.com")
	wantStatus(t, call(t, s, "PATCH", userPath(acc.ID, owner.ID), key,
		map[string]any{"role": "owner", "external_id": "ref-owner"}), 200)
	victim, _ := verifiedUser(t, s, key, acc.ID, "victim@example.com")
	wantStatus(t, call(t, s, "PATCH", userPath(acc.ID, victim.ID), key, map[string]any{"external_id": "ref-victim"}), 200)
	grp := decode[groupJSON](t, call(t, s, "POST", base+"/groups", key, map[string]any{"name": "Crew", "external_id": "ref-grp"}))
	team := decode[folderJSON](t, call(t, s, "POST", base+"/folders", key, map[string]any{"name": "Team", "external_id": "ref-team"}))
	return &extFix{s: s, acc: acc, key: key, owner: owner, ownerSes: ownerSes, victim: victim, group: grp, team: team, adminSes: adminSes}
}

func (f *extFix) base() string { return "/api/v1/accounts/" + f.acc.ID }

func (f *extFix) refused(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	e := wantError(t, rec, 403, apierr.Forbidden)
	if e.Details["reason"] != reasonExternalIDCaller {
		t.Errorf("reason = %v, want %s", e.Details["reason"], reasonExternalIDCaller)
	}
}

// userExt, groupExt and teamExt re-read a row with the account key and return its external_id ("" when none).
func (f *extFix) userExt(t *testing.T, id string) string {
	t.Helper()
	return deref(decode[userJSON](t, call(t, f.s, "GET", userPath(f.acc.ID, id), f.key, nil)).ExternalID)
}

func (f *extFix) groupExt(t *testing.T) string {
	t.Helper()
	return deref(decode[groupJSON](t, call(t, f.s, "GET", f.base()+"/groups/"+f.group.ID, f.key, nil)).ExternalID)
}

func (f *extFix) teamExt(t *testing.T) string {
	t.Helper()
	return deref(decode[folderJSON](t, call(t, f.s, "GET", f.base()+"/folders/"+f.team.ID, f.key, nil)).ExternalID)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (f *extFix) userCount(t *testing.T) int {
	t.Helper()
	return len(decode[struct {
		Items []userJSON `json:"items"`
	}](t, call(t, f.s, "GET", f.base()+"/users", f.key, nil)).Items)
}

func TestOwnerCannotSetUserExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	before := f.userCount(t)
	for _, body := range []map[string]any{{"external_id": "x"}, {"external_id": ""}} {
		f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.victim.ID), body))
		if got := f.userExt(t, f.victim.ID); got != "ref-victim" {
			t.Errorf("victim external_id = %q after %v", got, body)
		}
	}
	f.refused(t, callSession(t, f.s, f.ownerSes, "POST", f.base()+"/users",
		map[string]any{"email": "new@example.com", "external_id": "ref-new", "verification": "email"}))
	if got := f.userCount(t); got != before {
		t.Errorf("a user was created: %d -> %d", before, got)
	}
}

func TestOwnerCannotSetGroupExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	for _, body := range []map[string]any{{"external_id": "x"}, {"external_id": ""}} {
		f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", f.base()+"/groups/"+f.group.ID, body))
		if got := f.groupExt(t); got != "ref-grp" {
			t.Errorf("group external_id = %q", got)
		}
	}
	f.refused(t, callSession(t, f.s, f.ownerSes, "POST", f.base()+"/groups", map[string]any{"name": "New", "external_id": "ref-g2"}))
	if n := len(decode[struct {
		Items []groupJSON `json:"items"`
	}](t, call(t, f.s, "GET", f.base()+"/groups", f.key, nil)).Items); n != 1 {
		t.Errorf("groups = %d, want 1", n)
	}
}

// TestOwnerCannotSetTeamSpaceExternalID: API clients look team spaces up by external_id, so an owner's session must not
// move or clear it (the folder update route), and must not create a team space with one.
func TestOwnerCannotSetTeamSpaceExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	for _, body := range []map[string]any{{"external_id": "x"}, {"external_id": ""}, {"external_id": "ref-team"}} {
		f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", f.base()+"/folders/"+f.team.ID, body))
		if got := f.teamExt(t); got != "ref-team" {
			t.Errorf("team space external_id = %q after %v", got, body)
		}
	}
	f.refused(t, callSession(t, f.s, f.ownerSes, "POST", f.base()+"/folders", map[string]any{"name": "New", "external_id": "ref-t2"}))
	rec := call(t, f.s, "GET", f.base()+"/folders?external_id=ref-t2", f.key, nil)
	if n := len(decode[struct {
		Items []folderJSON `json:"items"`
	}](t, rec).Items); n != 0 {
		t.Errorf("a team space was created: %d", n)
	}
}

// TestOwnerCannotTakeOverAReference: the owner cannot move its key-set reference to another user.
func TestOwnerCannotTakeOverAReference(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.owner.ID), map[string]any{"external_id": ""}))
	f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.victim.ID), map[string]any{"external_id": "ref-owner"}))
	got := decode[struct {
		Items []userJSON `json:"items"`
	}](t, call(t, f.s, "GET", f.base()+"/users?external_id=ref-owner", f.key, nil)).Items
	if len(got) != 1 || got[0].ID != f.owner.ID {
		t.Errorf("lookup by the owner's reference = %+v, want the owner", got)
	}
}

// TestOwnerCannotClearOrResendOwnExternalID: clearing and re-sending the current value are refused too.
func TestOwnerCannotClearOrResendOwnExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	for _, v := range []string{"", "ref-owner"} {
		f.refused(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.owner.ID), map[string]any{"external_id": v}))
		if got := f.userExt(t, f.owner.ID); got != "ref-owner" {
			t.Errorf("owner external_id = %q after %q", got, v)
		}
	}
}

// TestOwnerEmailAnswerUnchanged: the shared helper keeps the email answer.
func TestOwnerEmailAnswerUnchanged(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	e := wantError(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.victim.ID),
		map[string]any{"email": "taken@example.com", "verification": "none"}), 403, apierr.Forbidden)
	if e.Details["reason"] != reasonEmailCaller || e.Message != "only an account key or an installation admin may change a user's email" {
		t.Errorf("email refusal = %q %v", e.Message, e.Details["reason"])
	}
}

func TestKeyAndAdminSessionSetExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	wantStatus(t, call(t, f.s, "PATCH", userPath(f.acc.ID, f.victim.ID), f.key, map[string]any{"external_id": "k1"}), 200)
	wantStatus(t, call(t, f.s, "PATCH", f.base()+"/groups/"+f.group.ID, f.key, map[string]any{"external_id": "k2"}), 200)
	wantStatus(t, call(t, f.s, "PATCH", f.base()+"/folders/"+f.team.ID, f.key, map[string]any{"external_id": "k3"}), 200)
	wantStatus(t, call(t, f.s, "POST", f.base()+"/users", f.key, map[string]any{"email": "a@example.com", "external_id": "k4", "verification": "link"}), 201)
	wantStatus(t, call(t, f.s, "POST", f.base()+"/groups", f.key, map[string]any{"name": "G2", "external_id": "k5"}), 201)
	wantStatus(t, call(t, f.s, "POST", f.base()+"/folders", f.key, map[string]any{"name": "T2", "external_id": "k6"}), 201)
	if f.userExt(t, f.victim.ID) != "k1" || f.groupExt(t) != "k2" || f.teamExt(t) != "k3" {
		t.Error("key updates not applied")
	}
	a := f.adminSes
	wantStatus(t, callSession(t, f.s, a, "PATCH", userPath(f.acc.ID, f.victim.ID), map[string]any{"external_id": "a1"}), 200)
	wantStatus(t, callSession(t, f.s, a, "PATCH", f.base()+"/groups/"+f.group.ID, map[string]any{"external_id": "a2"}), 200)
	wantStatus(t, callSession(t, f.s, a, "PATCH", f.base()+"/folders/"+f.team.ID, map[string]any{"external_id": "a3"}), 200)
	wantStatus(t, callSession(t, f.s, a, "POST", f.base()+"/groups", map[string]any{"name": "G3", "external_id": "a4"}), 201)
	wantStatus(t, callSession(t, f.s, a, "POST", f.base()+"/folders", map[string]any{"name": "T3", "external_id": "a5"}), 201)
	wantStatus(t, callSession(t, f.s, a, "POST", f.base()+"/users", map[string]any{"email": "b@example.com", "external_id": "a6", "verification": "email"}), 201)
	if f.userExt(t, f.victim.ID) != "a1" || f.groupExt(t) != "a2" || f.teamExt(t) != "a3" {
		t.Error("admin session updates not applied")
	}
}

func TestOwnerSessionUpdatesWithoutExternalID(t *testing.T) {
	t.Parallel()
	f := newExtFix(t)
	wantStatus(t, callSession(t, f.s, f.ownerSes, "PATCH", userPath(f.acc.ID, f.victim.ID), map[string]any{"display_name": "Vic"}), 200)
	wantStatus(t, callSession(t, f.s, f.ownerSes, "PATCH", f.base()+"/groups/"+f.group.ID, map[string]any{"name": "Crew2"}), 200)
	wantStatus(t, callSession(t, f.s, f.ownerSes, "PATCH", f.base()+"/folders/"+f.team.ID, map[string]any{"name": "Team2"}), 200)
	if f.userExt(t, f.victim.ID) != "ref-victim" || f.groupExt(t) != "ref-grp" || f.teamExt(t) != "ref-team" {
		t.Error("external_id changed")
	}
}

// TestDelegatedTokenCannotSetExternalID: the check refuses a token principal, even an installation admin's.
func TestDelegatedTokenCannotSetExternalID(t *testing.T) {
	t.Parallel()
	for _, p := range []*auth.Principal{
		{Kind: auth.KindUser, ID: "usr_a", UserID: "usr_a", Role: auth.RoleAdmin, Token: &auth.TokenScope{}},
		{Kind: auth.KindAccountKey, ID: "key_a", Token: &auth.TokenScope{}},
	} {
		r := httptest.NewRequest("PATCH", "/x", nil)
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, &reqInfo{principal: p}))
		if err := checkExternalIDCaller(r); err == nil {
			t.Errorf("token principal %+v passed", p)
		}
	}
}
