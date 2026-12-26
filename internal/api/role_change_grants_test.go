// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

type roleGrantFixture struct {
	s          *Server
	admin, key string
	accID      string
	ann        userResponse
	annSess    testSession
	roots      []string
}

// newRoleGrantFixture makes ann an owner (with a session), a second owner, and two team spaces.
func newRoleGrantFixture(t *testing.T) *roleGrantFixture {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	ann, sess := verifiedUser(t, s, key, acc.ID, "ann@example.com")
	makeOwner(t, s, key, acc.ID, "boss@example.com")
	wantStatus(t, call(t, s, "PATCH", "/api/v1/accounts/"+acc.ID+"/users/"+ann.ID, key, map[string]any{"role": "owner"}), 200)
	fx := &roleGrantFixture{s: s, admin: admin, key: key, accID: acc.ID, ann: ann, annSess: sess}
	for _, name := range []string{"Reports", "Plans"} {
		fx.roots = append(fx.roots, newFolder(t, s, key, acc.ID, name).RootNodeID)
	}
	return fx
}

func (fx *roleGrantFixture) userPath() string {
	return "/api/v1/accounts/" + fx.accID + "/users/" + fx.ann.ID
}

// insertRows writes manager rows for ann on every team-space root straight into the store, as rows that
// exist from before the route refused an owner.
func (fx *roleGrantFixture) insertRows(t *testing.T) {
	t.Helper()
	err := fx.s.store.Write(t.Context(), func(tx *store.Tx) error {
		for _, root := range fx.roots {
			if err := tx.SetPermission(t.Context(), &store.Permission{NodeID: root, AccountID: fx.accID,
				SubjectKind: store.SubjectUser, SubjectID: fx.ann.ID, Role: store.RoleManager,
				CreatedAt: time.Now(), CreatedBy: fx.ann.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// rows is how many permission rows ann holds on the team-space roots.
func (fx *roleGrantFixture) rows(t *testing.T) int {
	t.Helper()
	n := 0
	for _, root := range fx.roots {
		list := decode[listResponse[permissionJSON]](t, call(t, fx.s, "GET", "/api/v1/nodes/"+root+"/permissions", fx.key, nil))
		for _, p := range list.Items {
			if p.SubjectID == fx.ann.ID {
				n++
			}
		}
	}
	return n
}

func (fx *roleGrantFixture) removeAudits(t *testing.T) int {
	t.Helper()
	n := 0
	entries := decode[listResponse[auditJSON]](t, call(t, fx.s, "GET", "/api/v1/accounts/"+fx.accID+"/audit", fx.admin, nil))
	for _, e := range entries.Items {
		if e.Action == "grant.remove" && e.Target == fx.ann.ID && e.Details["reason"] == "role" {
			n++
		}
	}
	return n
}

func TestDemotedOwnerLosesTeamRows(t *testing.T) {
	t.Parallel()
	fx := newRoleGrantFixture(t)
	fx.insertRows(t)
	if got := fx.rows(t); got != 2 {
		t.Fatalf("rows before = %d, want 2", got)
	}
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"role": "member"}), 200)
	if got := fx.rows(t); got != 0 {
		t.Errorf("rows after demotion = %d, want 0", got)
	}
	for _, root := range fx.roots {
		if rec := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+root+"/permissions", nil); rec.Code == 200 {
			t.Errorf("a demoted owner still lists the sharing of %s", root)
		}
	}
	if fx.removeAudits(t) == 0 {
		t.Error("no grant.remove audit with reason role")
	}
}

func TestOwnerCannotHoldTeamPermission(t *testing.T) {
	t.Parallel()
	fx := newRoleGrantFixture(t)
	rec := call(t, fx.s, "PUT", "/api/v1/nodes/"+fx.roots[0]+"/permissions/"+fx.ann.ID, fx.key, map[string]any{"role": "manager"})
	e := wantError(t, rec, 400, apierr.InvalidRequest)
	if e.Message == "" {
		t.Error("empty message")
	}
	if got := fx.rows(t); got != 0 {
		t.Errorf("rows written = %d, want 0", got)
	}
}

func TestOwnerMayBeSubjectInMemberPersonalFolder(t *testing.T) {
	t.Parallel()
	fx := newRoleGrantFixture(t)
	bob, bobSess := verifiedUser(t, fx.s, fx.key, fx.accID, "bob@example.com")
	_ = bob
	me := decode[meResponse](t, callSession(t, fx.s, bobSess, "GET", "/api/v1/me", nil))
	dir := decode[nodeJSON](t, callSession(t, fx.s, bobSess, "POST", "/api/v1/folders/"+*me.PersonalFolderID+"/directories",
		map[string]any{"path": "Shared", "parents": true}))
	wantStatus(t, callSession(t, fx.s, bobSess, "PUT", "/api/v1/nodes/"+dir.ID+"/permissions/"+fx.ann.ID,
		map[string]any{"role": "viewer"}), 200)
}

func TestPromotedMemberLosesTeamRows(t *testing.T) {
	t.Parallel()
	fx := newRoleGrantFixture(t)
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"role": "member"}), 200)
	for _, root := range fx.roots {
		wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+root+"/permissions/"+fx.ann.ID, fx.key, map[string]any{"role": "editor"}), 200)
	}
	if got := fx.rows(t); got != 2 {
		t.Fatalf("rows = %d, want 2", got)
	}
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"role": "owner"}), 200)
	if got := fx.rows(t); got != 0 {
		t.Errorf("rows after promotion = %d, want 0", got)
	}
}

func TestSameRoleOrNoRoleKeepsRows(t *testing.T) {
	t.Parallel()
	fx := newRoleGrantFixture(t)
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"role": "member"}), 200)
	for _, root := range fx.roots {
		wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+root+"/permissions/"+fx.ann.ID, fx.key, map[string]any{"role": "editor"}), 200)
	}
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"role": "member"}), 200)
	wantStatus(t, call(t, fx.s, "PATCH", fx.userPath(), fx.key, map[string]any{"display_name": "Ann"}), 200)
	if got := fx.rows(t); got != 2 {
		t.Errorf("rows = %d, want 2", got)
	}
	if got := fx.removeAudits(t); got != 0 {
		t.Errorf("grant.remove audits = %d, want 0", got)
	}
}
