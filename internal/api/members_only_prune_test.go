// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// membersOnlyFixture is the sharing fixture with its team space set to members only. Below the root sit /a/b and
// /a/c; carl and dana are two more members.
type membersOnlyFixture struct {
	*sharingFixture
	root       string
	carl, dana member
}

func newMembersOnlyFixture(t *testing.T) *membersOnlyFixture {
	t.Helper()
	fx := &membersOnlyFixture{sharingFixture: newSharingFixture(t)}
	fx.root = fx.rootOf(t, fx.fld.ID)
	fx.carl = newMember(t, fx.sharingFixture, "carl@example.com")
	fx.dana = newMember(t, fx.sharingFixture, "dana@example.com")
	return fx
}

// below gives a subject a row below the root, bypassing the API's members-only check.
func (fx *membersOnlyFixture) below(t *testing.T, nodeID, kind, subj string) {
	t.Helper()
	fx.insertPermission(t, &store.Permission{NodeID: nodeID, AccountID: fx.acc.ID, SubjectKind: kind, SubjectID: subj,
		Role: store.RoleViewer, CreatedAt: time.Now(), CreatedBy: "test"})
}

func (fx *membersOnlyFixture) has(t *testing.T, nodeID, kind, subj string) bool {
	t.Helper()
	for _, p := range fx.rowsOn(t, nodeID) {
		if p.SubjectKind == kind && p.SubjectID == subj {
			return true
		}
	}
	return false
}

func (fx *membersOnlyFixture) shared(t *testing.T, sess testSession) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, n := range decode[listResponse[nodeJSON]](t, callSession(t, fx.s, sess, "GET", "/api/v1/shared", nil)).Items {
		out[n.ID] = true
	}
	return out
}

// pruned reports whether the audit log holds a members_only removal of the subject's row on the node.
func (fx *membersOnlyFixture) pruned(t *testing.T, nodeID, subj string) bool {
	t.Helper()
	for _, e := range fx.auditSeenBy(t, "") {
		if e.Action == "node.sharing_removed" && e.Target == nodeID && e.Details["reason"] == "members_only" &&
			e.Details["subject_id"] == subj && e.Details["kind"] == "permission" {
			return true
		}
	}
	return false
}

// gone checks a person no longer reaches the node, no longer has the row, and does not see it in Shared with me.
func (fx *membersOnlyFixture) gone(t *testing.T, m member, nodeID, kind string) {
	t.Helper()
	if fx.has(t, nodeID, kind, m.user.ID) {
		t.Errorf("the row of %s below the root is still there", m.user.ID)
	}
	wantStatus(t, fx.stat(t, m.sess, nodeID), 404)
	if fx.shared(t, m.sess)[nodeID] {
		t.Errorf("%s still lists the node in Shared with me", m.user.ID)
	}
	if !fx.pruned(t, nodeID, m.user.ID) {
		t.Errorf("no members_only audit entry for %s", m.user.ID)
	}
}

func (fx *membersOnlyFixture) kept(t *testing.T, m member, nodeID string) {
	t.Helper()
	if !fx.has(t, nodeID, store.SubjectUser, m.user.ID) {
		t.Errorf("the row of %s below the root was removed", m.user.ID)
	}
	wantStatus(t, fx.stat(t, m.sess, nodeID), 200)
}

func TestMembersOnlyPruneGrantRemoved(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	fx.grant(t, fx.root, fx.bob.ID, "viewer")
	fx.grant(t, fx.root, fx.carl.user.ID, "viewer")
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	fx.grant(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.grant(t, fx.b.ID, fx.carl.user.ID, "viewer")
	wantStatus(t, fx.stat(t, fx.bobSess, fx.b.ID), 200)

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+fx.fld.ID+"/grants/"+fx.bob.ID, fx.key, nil), 204)
	fx.gone(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID, store.SubjectUser)
	fx.kept(t, fx.carl, fx.b.ID)
}

func TestMembersOnlyPruneRootPermissionRemoved(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	g := fx.group(t, "staff")
	other := fx.group(t, "other")
	fx.grant(t, fx.root, fx.bob.ID, "viewer")
	fx.grant(t, fx.root, g, "viewer")
	fx.grant(t, fx.root, other, "viewer")
	fx.inGroup(t, g, fx.carl.user.ID, true)
	fx.inGroup(t, g, fx.dana.user.ID, true)
	fx.inGroup(t, other, fx.dana.user.ID, true)
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	for _, u := range []string{fx.bob.ID, fx.carl.user.ID, fx.dana.user.ID} {
		fx.grant(t, fx.b.ID, u, "viewer")
	}
	fx.grant(t, fx.c.ID, g, "viewer")

	// A user's own root row.
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.root+"/permissions/"+fx.bob.ID, fx.key, nil), 204)
	fx.gone(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID, store.SubjectUser)

	// A group's root row: its own row below goes, and so do the rows of members who have no other way in. Dana is
	// still in the other group.
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.root+"/permissions/"+g, fx.key, nil), 204)
	if fx.has(t, fx.c.ID, store.SubjectGroup, g) || !fx.pruned(t, fx.c.ID, g) {
		t.Error("a group that lost its root row kept its row below it")
	}
	fx.gone(t, fx.carl, fx.b.ID, store.SubjectUser)
	fx.kept(t, fx.dana, fx.b.ID)
}

func TestMembersOnlyPruneLeftGroup(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	g := fx.group(t, "staff")
	g2 := fx.group(t, "second")
	fx.grant(t, fx.root, g, "viewer")
	fx.grant(t, fx.root, g2, "viewer")
	fx.grant(t, fx.root, fx.dana.user.ID, "viewer")
	fx.inGroup(t, g, fx.bob.ID, true)
	fx.inGroup(t, g, fx.carl.user.ID, true)
	fx.inGroup(t, g2, fx.carl.user.ID, true)
	fx.inGroup(t, g, fx.dana.user.ID, true)
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	for _, u := range []string{fx.bob.ID, fx.carl.user.ID, fx.dana.user.ID} {
		fx.grant(t, fx.b.ID, u, "viewer")
	}

	for _, u := range []string{fx.bob.ID, fx.carl.user.ID, fx.dana.user.ID} {
		fx.inGroup(t, g, u, false)
	}
	fx.gone(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID, store.SubjectUser)
	fx.kept(t, fx.carl, fx.b.ID) // still in the second group
	fx.kept(t, fx.dana, fx.b.ID) // holds a root row of its own
}

func TestMembersOnlyPruneGroupDeleted(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	g := fx.group(t, "staff")
	fx.grant(t, fx.root, g, "viewer")
	fx.grant(t, fx.root, fx.dana.user.ID, "viewer")
	fx.inGroup(t, g, fx.bob.ID, true)
	fx.inGroup(t, g, fx.dana.user.ID, true)
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	fx.grant(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.grant(t, fx.b.ID, fx.dana.user.ID, "viewer")
	fx.grant(t, fx.c.ID, g, "viewer")

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/groups/"+g, fx.key, nil), 204)
	fx.gone(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID, store.SubjectUser)
	fx.kept(t, fx.dana, fx.b.ID)
	if fx.has(t, fx.c.ID, store.SubjectGroup, g) {
		t.Error("the deleted group kept a row")
	}
}

func TestMembersOnlySwitchedOnPrunes(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	g := fx.group(t, "outsiders")
	fx.grant(t, fx.root, fx.dana.user.ID, "viewer")
	fx.grant(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.grant(t, fx.b.ID, fx.dana.user.ID, "viewer")
	fx.grant(t, fx.c.ID, g, "viewer")
	wantStatus(t, fx.stat(t, fx.bobSess, fx.b.ID), 200)

	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	fx.gone(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID, store.SubjectUser)
	fx.kept(t, fx.dana, fx.b.ID)
	if fx.has(t, fx.c.ID, store.SubjectGroup, g) {
		t.Error("a group with no root row kept its row below it")
	}
}

// TestMembersOnlyPruneLeavesOpenSpaces: a space without members_only is untouched by the same changes, and so is a
// second members-only space the changed membership does not concern.
func TestMembersOnlyPruneLeavesOpenSpaces(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	g := fx.group(t, "staff")
	fx.grant(t, fx.root, g, "viewer")
	fx.inGroup(t, g, fx.bob.ID, true)
	fx.grant(t, fx.b.ID, fx.bob.ID, "viewer") // members_only is off: the row is allowed

	fx.inGroup(t, g, fx.bob.ID, false)
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.root+"/permissions/"+g, fx.key, nil), 204)
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/groups/"+g, fx.key, nil), 204)
	fx.kept(t, member{user: fx.bob, sess: fx.bobSess}, fx.b.ID)
	for _, e := range fx.auditSeenBy(t, "") {
		if e.Action == "node.sharing_removed" {
			t.Errorf("an open space lost a row: %+v", e)
		}
	}
}

// TestMembersOnlyPruneIsAtomic: the prune is in the same write as the change, so a read after it never sees the root
// gone and the rows below there.
func TestMembersOnlyPruneIsAtomic(t *testing.T) {
	t.Parallel()
	fx := newMembersOnlyFixture(t)
	fx.grant(t, fx.root, fx.bob.ID, "viewer")
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	fx.grant(t, fx.b.ID, fx.bob.ID, "viewer")
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.root+"/permissions/"+fx.bob.ID, fx.key, nil), 204)
	rows, err := fx.s.store.MembersOnlyViolations(context.Background(), store.MembersOnlyScope{AccountID: fx.acc.ID}, time.Now(), 0)
	if err != nil || len(rows) != 0 {
		t.Errorf("violations after the change = %d, %v; want none", len(rows), err)
	}
}
