// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// A move into another space keeps only the sharing that the mover could create there (decision 17).

// mvFixture is the anyone fixture with ann's My files looked up. ann is the mover; her place in the space differs per test.
type mvFixture struct {
	*anyoneFixture
	annPF string // ann's My files
}

func newMvFixture(t *testing.T) *mvFixture {
	t.Helper()
	fx := &mvFixture{anyoneFixture: newAnyoneFixture(t)}
	fx.annPF = fx.personalFolder(t, fx.annSess)
	return fx
}

// moveInto moves a node as a session into a parent of a folder.
func (fx *mvFixture) moveInto(t *testing.T, sess testSession, nodeID, folder, parent string) *httptest.ResponseRecorder {
	t.Helper()
	return callSession(t, fx.s, sess, "POST", "/api/v1/nodes/"+nodeID+"/move",
		map[string]any{"folder": folder, "parent": parent})
}

// removedOf reads sharing_removed from a move's answer, and wants the field to be there.
func removedOf(t *testing.T, rec *httptest.ResponseRecorder) int {
	t.Helper()
	wantStatus(t, rec, 200)
	got := decode[map[string]any](t, rec)
	v, ok := got["sharing_removed"].(float64)
	if !ok {
		t.Fatalf("the move answer has no sharing_removed: %v", got)
	}
	return int(v)
}

// permRows is every permission row on a node and below it, expired ones included.
func (fx *mvFixture) permRows(t *testing.T, nodeID string) []*store.Permission {
	t.Helper()
	ctx := context.Background()
	var rows []*store.Permission
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		var err error
		rows, err = tx.SubtreePermissions(ctx, fx.acc.ID, nodeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (fx *mvFixture) extRows(t *testing.T, nodeID string) []*store.ExternalPermission {
	t.Helper()
	rows, err := fx.s.store.ExternalPermissions(context.Background(), fx.acc.ID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// linkRows is the links on a node and its ancestors.
func (fx *mvFixture) linkRows(t *testing.T, nodeID string) []*store.ShareLinkView {
	t.Helper()
	rows, err := fx.s.store.ChainShareLinks(context.Background(), fx.acc.ID, nodeID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (fx *mvFixture) putPerm(t *testing.T, sess testSession, nodeID, subject, role string) {
	t.Helper()
	wantStatus(t, callSession(t, fx.s, sess, "PUT", "/api/v1/nodes/"+nodeID+"/permissions/"+subject,
		map[string]any{"role": role, "notify": false}), 200)
}

func (fx *mvFixture) hasRow(t *testing.T, nodeID, subject string) bool {
	t.Helper()
	for _, r := range fx.permRows(t, nodeID) {
		if r.NodeID == nodeID && r.SubjectID == subject {
			return true
		}
	}
	return false
}

func (fx *mvFixture) roleOn(t *testing.T, sess testSession, nodeID string) string {
	t.Helper()
	rec := fx.stat(t, sess, nodeID)
	wantStatus(t, rec, 200)
	return decode[nodeJSON](t, rec).Role
}

// TestMoveIntoSpaceDropsSelfGrantedManager is the C1 path: an editor grants herself manager on a folder in My files
// and moves it into the team space, by session or by device token. The row goes, so she is an editor there and cannot
// share what she moves under it.
func TestMoveIntoSpaceDropsSelfGrantedManager(t *testing.T) {
	t.Parallel()
	for _, managersOnly := range []bool{false, true} {
		for _, viaToken := range []bool{false, true} {
			name := "editors_can_share_off"
			if managersOnly {
				name = "sharing_managers_only"
			}
			if viaToken {
				name += "/token"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				fx := newMvFixture(t)
				root := fx.rootOf(t, fx.fld.ID)
				fx.settings(t, fx.fld.ID, map[string]any{"allow_links": true, "sharing_managers_only": managersOnly})
				fx.grant(t, root, fx.ann.ID, "editor")
				if managersOnly {
					fx.flag(t, root, map[string]any{"editors_can_share": true})
				}
				x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
				fx.putPerm(t, fx.annSess, x.ID, fx.ann.ID, "manager")
				if got := fx.roleOn(t, fx.annSess, x.ID); got != "manager" {
					t.Fatalf("setup: ann is %q on x, want manager", got)
				}
				mine := fx.sessionFile(t, fx.annSess, fx.fld.ID, "/mine.txt", "m")
				move := func(id, parent string) *httptest.ResponseRecorder {
					if viaToken {
						_, tok := approvedToken(t, fx.s, fx.annSess)
						return call(t, fx.s, "POST", "/api/v1/nodes/"+id+"/move", tok,
							map[string]any{"folder": fx.fld.ID, "parent": parent})
					}
					return fx.moveInto(t, fx.annSess, id, fx.fld.ID, parent)
				}

				if n := removedOf(t, move(x.ID, root)); n != 1 {
					t.Errorf("sharing_removed = %d, want 1", n)
				}
				if fx.hasRow(t, x.ID, fx.ann.ID) {
					t.Error("the self-granted manager row survived the move")
				}
				if got := fx.roleOn(t, fx.annSess, x.ID); got != "editor" {
					t.Errorf("ann's role on x = %q, want editor", got)
				}
				wantError(t, callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+x.ID+"/share-links",
					map[string]any{"audience": "anyone"}), 403, apierr.Forbidden)
				// An item moved under x gives her no more than editor either.
				wantStatus(t, move(mine.ID, x.ID), 200)
				wantError(t, callSession(t, fx.s, fx.annSess, "PUT", "/api/v1/nodes/"+mine.ID+"/permissions/"+fx.bob.ID,
					map[string]any{"role": "viewer", "notify": false}), 403, apierr.Forbidden)
			})
		}
	}
}

// TestMoveIntoMembersOnlyDropsOutsider: a user who is not a member of a members-only space loses the row a folder
// carried into it, and cannot read the folder; a member keeps theirs.
func TestMoveIntoMembersOnlyDropsOutsider(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.settings(t, fx.fld.ID, map[string]any{"members_only": true})
	fx.grant(t, root, fx.ann.ID, "manager")
	carol, carolSess := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "carol@example.com")
	fx.grant(t, root, carol.ID, "viewer")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	fx.putPerm(t, fx.annSess, x.ID, fx.bob.ID, "viewer")
	fx.putPerm(t, fx.annSess, x.ID, carol.ID, "viewer")
	wantStatus(t, fx.stat(t, fx.bobSess, x.ID), 200)

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 1 {
		t.Errorf("sharing_removed = %d, want 1", n)
	}
	if fx.hasRow(t, x.ID, fx.bob.ID) {
		t.Error("the outsider's row survived")
	}
	wantError(t, fx.stat(t, fx.bobSess, x.ID), 404, apierr.NotFound)
	if !fx.hasRow(t, x.ID, carol.ID) {
		t.Error("the member's row was removed")
	}
	wantStatus(t, fx.stat(t, carolSess, x.ID), 200)
}

// TestMoveIntoSpaceDropsAnyoneLink: an anyone link made on a folder in My files does not follow a non-manager into the
// team space, and its URL stops opening.
func TestMoveIntoSpaceDropsAnyoneLink(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.grant(t, root, fx.ann.ID, "editor")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	link, secret := fx.makeAnyone(t, x.ID, nil)
	if _, rec := fx.tryAnyone(t, secret, ""); rec.Code != 200 {
		t.Fatalf("setup: the link answers %d", rec.Code)
	}

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 1 {
		t.Errorf("sharing_removed = %d, want 1", n)
	}
	if rows := fx.linkRows(t, x.ID); len(rows) != 0 {
		t.Errorf("links after the move: %+v", rows)
	}
	_, rec := fx.tryAnyone(t, secret, "")
	wantError(t, rec, 404, apierr.NotFound)
	if _, err := fx.s.store.ShareLink(context.Background(), fx.acc.ID, link.ID); err == nil {
		t.Error("the link row is still stored")
	}
}

// TestMoveIntoSpaceDropsExternalGrant: an external grant goes when the mover cannot share in the destination.
func TestMoveIntoSpaceDropsExternalGrant(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	fx.grant(t, root, fx.ann.ID, "editor")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	wantStatus(t, extGrantCall(t, fx.s, fx.key, x.ID, map[string]any{"email": "guest@other.example"}), 200)

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 1 {
		t.Errorf("sharing_removed = %d, want 1", n)
	}
	if rows := fx.extRows(t, x.ID); len(rows) != 0 {
		t.Errorf("external grants after the move: %+v", rows)
	}
}

// TestMoveKeepsWhatTheMoverCouldCreate: a manager of the space moves a folder whose rows, external grants and links
// are all valid there. Nothing is removed.
func TestMoveKeepsWhatTheMoverCouldCreate(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	fx.settings(t, fx.fld.ID, map[string]any{"allow_links": true})
	fx.grant(t, root, fx.ann.ID, "manager")
	fx.grant(t, root, fx.bob.ID, "viewer")
	grp := fx.group(t, "crew")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	sub := fx.sessionDir(t, fx.annSess, fx.annPF, "/x/sub")
	fx.putPerm(t, fx.annSess, x.ID, fx.bob.ID, "manager")
	fx.putPerm(t, fx.annSess, sub.ID, grp, "editor")
	wantStatus(t, extGrantCall(t, fx.s, fx.key, x.ID, map[string]any{"email": "guest@other.example"}), 200)
	fx.makeLink(t, x.ID, "viewer")
	fx.makeAnyone(t, sub.ID, nil)
	fx.makeAnyone(t, x.ID, map[string]any{"upload_only": true, "expires_at": time.Now().Add(48 * time.Hour).Format(time.RFC3339)})

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 0 {
		t.Errorf("sharing_removed = %d, want 0", n)
	}
	if !fx.hasRow(t, x.ID, fx.bob.ID) || !fx.hasRow(t, sub.ID, grp) || len(fx.extRows(t, x.ID)) != 1 ||
		len(fx.linkRows(t, x.ID)) != 2 || len(fx.linkRows(t, sub.ID)) != 3 {
		t.Errorf("rows %v, external %d, links on x %d, on sub %d: something was removed",
			fx.permRows(t, x.ID), len(fx.extRows(t, x.ID)), len(fx.linkRows(t, x.ID)), len(fx.linkRows(t, sub.ID)))
	}
}

// TestMoveInsideOneSpaceKeepsEverything: an editor reorganises a subtree that holds a manager's manager row. The
// rules are the same at both ends, so no check runs and the row stays.
func TestMoveInsideOneSpaceKeepsEverything(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.grant(t, root, fx.ann.ID, "editor")
	fx.grant(t, fx.b.ID, fx.bob.ID, "manager")

	if n := removedOf(t, callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+fx.b.ID+"/move",
		map[string]any{"folder": fx.fld.ID, "parent": fx.c.ID})); n != 0 {
		t.Errorf("sharing_removed = %d, want 0", n)
	}
	if !fx.hasRow(t, fx.b.ID, fx.bob.ID) {
		t.Error("the manager row was removed by a move inside the space")
	}
}

// TestMoveOutOfSpaceKeepsWhatMyFilesAllows: the editor of a space moves a folder into her My files, where she owns
// everything, so every row and link the folder held can be made there.
func TestMoveOutOfSpaceKeepsWhatMyFilesAllows(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.grant(t, root, fx.ann.ID, "editor")
	x := fx.sessionDir(t, fx.annSess, fx.fld.ID, "/x")
	sub := fx.sessionDir(t, fx.annSess, fx.fld.ID, "/x/sub")
	fx.grant(t, x.ID, fx.bob.ID, "manager")
	fx.makeAnyone(t, x.ID, nil)
	fx.makeLink(t, sub.ID, "viewer")
	annRoot := fx.rootOf(t, fx.annPF)

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.annPF, annRoot)); n != 0 {
		t.Errorf("sharing_removed = %d, want 0", n)
	}
	if !fx.hasRow(t, x.ID, fx.bob.ID) || len(fx.linkRows(t, sub.ID)) != 2 {
		t.Error("something was removed on the way into My files")
	}
}

// TestMoveByDeviceTokenKeepsWhatASessionKeeps: the keep-check judges a device token as the person it acts for, so a
// manager of the space keeps the same items from a session and from a token, though the token carries at most editor.
func TestMoveByDeviceTokenKeepsWhatASessionKeeps(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.grant(t, root, fx.ann.ID, "manager")
	fx.grant(t, root, fx.bob.ID, "viewer")
	_, tok := approvedToken(t, fx.s, fx.annSess)
	build := func(path string) nodeJSON {
		x := fx.sessionDir(t, fx.annSess, fx.annPF, path)
		fx.putPerm(t, fx.annSess, x.ID, fx.bob.ID, "manager")
		fx.makeAnyone(t, x.ID, nil)
		return x
	}
	bySession, byToken := build("/s"), build("/t")

	if n := removedOf(t, fx.moveInto(t, fx.annSess, bySession.ID, fx.fld.ID, root)); n != 0 {
		t.Errorf("session: sharing_removed = %d, want 0", n)
	}
	rec := call(t, fx.s, "POST", "/api/v1/nodes/"+byToken.ID+"/move", tok, map[string]any{"folder": fx.fld.ID, "parent": root})
	if n := removedOf(t, rec); n != 0 {
		t.Errorf("token: sharing_removed = %d, want 0", n)
	}
	for _, x := range []nodeJSON{bySession, byToken} {
		if !fx.hasRow(t, x.ID, fx.bob.ID) || len(fx.linkRows(t, x.ID)) != 1 {
			t.Errorf("%s lost an item", x.Name)
		}
	}
}

// TestDeviceTokenStillRefusedOnCreateRoutes: the token rule of the move changes no create route. A device token is
// refused on a permission set, an external grant and an anyone link as before.
func TestDeviceTokenStillRefusedOnCreateRoutes(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	_, tok := approvedToken(t, fx.s, fx.annSess)

	wantError(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+x.ID+"/permissions/"+fx.bob.ID, tok,
		map[string]any{"role": "viewer", "notify": false}), 403, apierr.Forbidden)
	wantError(t, extGrantCall(t, fx.s, tok, x.ID, map[string]any{"email": "guest@other.example"}), 403, apierr.Forbidden)
	rec := call(t, fx.s, "POST", "/api/v1/nodes/"+x.ID+"/share-links", tok, map[string]any{"audience": "anyone"})
	if rec.Code < 400 {
		t.Errorf("a device token made an anyone link: %d", rec.Code)
	}
	if len(fx.permRows(t, x.ID)) != 0 || len(fx.extRows(t, x.ID)) != 0 || len(fx.linkRows(t, x.ID)) != 0 {
		t.Error("a device token left sharing behind")
	}
}

// TestOwnershipTransferAndUserDeleteKeepSharing: both hand a folder over into My files, which has no space rules to
// bypass, so the rows and links stay.
func TestOwnershipTransferAndUserDeleteKeepSharing(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	carol, _ := verifiedUser(t, fx.s, fx.key, fx.acc.ID, "carol@example.com")
	docs := fx.sessionDir(t, fx.annSess, fx.annPF, "/docs")
	fx.putPerm(t, fx.annSess, docs.ID, carol.ID, "manager")
	fx.makeAnyone(t, docs.ID, nil)

	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+docs.ID+"/transfer-ownership",
		map[string]any{"to": fx.bob.ID}), 200)
	if !fx.hasRow(t, docs.ID, carol.ID) || len(fx.linkRows(t, docs.ID)) != 1 {
		t.Fatal("the transfer removed sharing")
	}

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.bob.ID+"?transfer_to="+carol.ID,
		fx.key, nil), 204)
	if !fx.hasRow(t, docs.ID, carol.ID) || len(fx.linkRows(t, docs.ID)) != 1 {
		t.Error("deleting the user with transfer_to removed sharing")
	}
}

// TestMoveSharingRemovedIsAudited: one entry per removed item, with its kind, subject or link, role and the reason
// of the check it failed.
func TestMoveSharingRemovedIsAudited(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	fx.settings(t, fx.fld.ID, map[string]any{"allow_links": true, "members_only": true})
	fx.grant(t, root, fx.ann.ID, "manager")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	sub := fx.sessionDir(t, fx.annSess, fx.annPF, "/x/sub")
	fx.putPerm(t, fx.annSess, x.ID, fx.bob.ID, "viewer") // not a member of the space
	wantStatus(t, extGrantCall(t, fx.s, fx.key, x.ID, map[string]any{"email": "guest@other.example"}), 200)
	org, _ := fx.makeLink(t, sub.ID, "viewer")
	anyone, _ := fx.makeAnyone(t, x.ID, nil)

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 4 {
		t.Fatalf("sharing_removed = %d, want 4", n)
	}
	want := map[string]string{ // key -> reason
		"permission:" + fx.bob.ID:      "members_only",
		"external:guest@other.example": "members_only",
		"link:" + org.ID:               "link_policy",
		"link:" + anyone.ID:            "link_policy",
	}
	got := map[string]string{}
	for _, e := range fx.auditSeenBy(t, fx.ann.ID) {
		if e.Action != "node.sharing_removed" || (e.Target != x.ID && e.Target != sub.ID) {
			continue
		}
		kind, _ := e.Details["kind"].(string)
		reason, _ := e.Details["reason"].(string)
		switch kind {
		case "permission":
			if e.Details["subject_kind"] != "user" || e.Details["role"] != "viewer" {
				t.Errorf("permission entry = %v", e.Details)
			}
			got[kind+":"+e.Details["subject_id"].(string)] = reason
		case "external":
			if e.Details["role"] != "viewer" {
				t.Errorf("external entry = %v", e.Details)
			}
			got[kind+":"+e.Details["email"].(string)] = reason
		case "link":
			got[kind+":"+e.Details["link_id"].(string)] = reason
		}
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("audit %s: reason %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("audit entries = %v, want %d", got, len(want))
	}
}

// TestMoveSharingRemovedReasons covers the other reasons: public_links and external_sharing for a manager when the
// switches are off at the time of the move, and role for an editor who may share.
func TestMoveSharingRemovedReasons(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	fx.settings(t, fx.fld.ID, map[string]any{"allow_links": true})
	fx.grant(t, root, fx.ann.ID, "manager")
	fx.grant(t, root, fx.bob.ID, "viewer")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	anyone, _ := fx.makeAnyone(t, x.ID, nil)
	wantStatus(t, extGrantCall(t, fx.s, fx.key, x.ID, map[string]any{"email": "guest@other.example"}), 200)
	setPolicy(t, fx.s, fx.key, fx.acc.ID, false)
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.acc.ID+"/sharing-policy", fx.key,
		map[string]any{"external_sharing": false}), 200)

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 2 {
		t.Fatalf("sharing_removed = %d, want 2", n)
	}
	reasons := map[string]string{}
	for _, e := range fx.auditSeenBy(t, fx.ann.ID) {
		if e.Action == "node.sharing_removed" {
			id, _ := e.Details["link_id"].(string)
			if id == "" {
				id, _ = e.Details["email"].(string)
			}
			reasons[id], _ = e.Details["reason"].(string)
		}
	}
	if reasons[anyone.ID] != "public_links" || reasons["guest@other.example"] != "external_sharing" {
		t.Errorf("reasons = %v", reasons)
	}

	// An editor who may share is below manager: a manager row and an anyone link are above her role.
	y := fx.sessionDir(t, fx.annSess, fx.annPF, "/y")
	setPolicy(t, fx.s, fx.key, fx.acc.ID, true)
	fx.putPerm(t, fx.annSess, y.ID, fx.bob.ID, "manager")
	fx.makeAnyone(t, y.ID, nil)
	fx.grant(t, root, fx.ann.ID, "editor")
	fx.flag(t, root, map[string]any{"editors_can_share": true})
	if n := removedOf(t, fx.moveInto(t, fx.annSess, y.ID, fx.fld.ID, root)); n != 2 {
		t.Fatalf("editor: sharing_removed = %d, want 2", n)
	}
	roleReasons := 0
	for _, e := range fx.auditSeenBy(t, fx.ann.ID) {
		if e.Action == "node.sharing_removed" && e.Target == y.ID && e.Details["reason"] == "role" {
			roleReasons++
		}
	}
	if roleReasons != 2 {
		t.Errorf("role reasons = %d, want 2", roleReasons)
	}
}

// TestCopyCarriesNoSharing: a copy takes no permission rows, external grants or links (decision 17).
func TestCopyCarriesNoSharing(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	enableExternal(t, fx.s, fx.key, fx.acc.ID)
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	inner := fx.sessionDir(t, fx.annSess, fx.annPF, "/x/inner")
	fx.putPerm(t, fx.annSess, x.ID, fx.bob.ID, "viewer")
	wantStatus(t, extGrantCall(t, fx.s, fx.key, inner.ID, map[string]any{"email": "guest@other.example"}), 200)
	fx.makeAnyone(t, x.ID, nil)

	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+x.ID+"/copy", map[string]any{"name": "x2"})
	wantStatus(t, rec, 201)
	cp := decode[nodeJSON](t, rec)
	kids := decode[listResponse[nodeJSON]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+cp.ID+"/children", nil))
	if len(kids.Items) != 1 {
		t.Fatalf("copied children = %d, want 1", len(kids.Items))
	}
	for _, id := range []string{cp.ID, kids.Items[0].ID} {
		if len(fx.permRows(t, id)) != 0 || len(fx.extRows(t, id)) != 0 || len(fx.linkRows(t, id)) != 0 {
			t.Errorf("the copy %s carries sharing", id)
		}
	}
}

// TestMoveRemovedLinkIsSeenLikeALinkDelete: the entry of a link a move removes is seen by whoever sees a link.delete
// row of that link: the maker of a link in My files, and the account's audit; another member does not see it.
func TestMoveRemovedLinkIsSeenLikeALinkDelete(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.grant(t, root, fx.ann.ID, "editor") // below the right to make an anyone link there
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+x.ID+"/share-links",
		map[string]any{"audience": "anyone"})
	wantStatus(t, rec, 201)
	link := decode[shareLinkCreated](t, rec).Link

	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 1 {
		t.Fatalf("sharing_removed = %d, want 1", n)
	}
	if !auditHas(fx.auditSeenBy(t, fx.ann.ID), "node.sharing_removed", x.ID) {
		t.Error("the maker of the removed link does not see the entry")
	}
	if auditHas(fx.auditSeenBy(t, fx.bob.ID), "node.sharing_removed", x.ID) {
		t.Error("a member sees the removal of a link in another member's My files")
	}
	all, _, err := fx.s.store.AuditLog(context.Background(), fx.acc.ID, "", true, store.Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var got *store.AuditEntry
	for _, e := range all {
		if e.Action == "node.sharing_removed" && e.Target == x.ID {
			got = e
		}
	}
	if got == nil {
		t.Fatal("the account's audit has no entry for the removed link")
	}
	if got.Details["kind"] != "link" || got.Details["link_id"] != link.ID {
		t.Errorf("entry details = %v, want the link %s", got.Details, link.ID)
	}
}

// TestMoveSharingRemovedShowsInTheNodesActivity: the mover, a manager of the moved node, and the account key read
// node.sharing_removed in its activity, by kind=access and with no kind, with the kind of what was removed and nothing
// that names it. The entry is about the mover's My files, so it stays private to her: a viewer in the space, and a
// manager other than her, do not read it.
func TestMoveSharingRemovedShowsInTheNodesActivity(t *testing.T) {
	t.Parallel()
	fx := newMvFixture(t)
	root := fx.rootOf(t, fx.fld.ID)
	fx.settings(t, fx.fld.ID, map[string]any{"allow_links": false})
	fx.grant(t, root, fx.ann.ID, "manager")
	fx.grant(t, root, fx.bob.ID, "viewer")
	x := fx.sessionDir(t, fx.annSess, fx.annPF, "/x")
	link, _ := fx.makeAnyone(t, x.ID, nil)
	if n := removedOf(t, fx.moveInto(t, fx.annSess, x.ID, fx.fld.ID, root)); n != 1 {
		t.Fatalf("sharing_removed = %d, want 1", n)
	}

	read := func(do func(method, path string, body any) *httptest.ResponseRecorder, query string) []activityJSON {
		rec := do("GET", "/api/v1/nodes/"+x.ID+"/activity"+query, nil)
		wantStatus(t, rec, 200)
		if body := rec.Body.String(); strings.Contains(body, link.ID) {
			t.Errorf("the activity names the removed link: %s", body)
		}
		return decode[listResponse[activityJSON]](t, rec).Items
	}
	count := func(items []activityJSON) (n int) {
		for _, it := range items {
			if it.Action == "node.sharing_removed" {
				n++
				if it.Kind != "access" || it.Details["kind"] != "link" || len(it.Details) != 1 {
					t.Errorf("entry = %+v", it)
				}
			}
		}
		return n
	}
	asSession := func(sess testSession) func(string, string, any) *httptest.ResponseRecorder {
		return func(m, p string, b any) *httptest.ResponseRecorder { return callSession(t, fx.s, sess, m, p, b) }
	}
	asKey := func(m, p string, b any) *httptest.ResponseRecorder { return call(t, fx.s, m, p, fx.key, b) }
	for _, q := range []string{"?kind=access", ""} {
		for name, do := range map[string]func(string, string, any) *httptest.ResponseRecorder{
			"mover": asSession(fx.annSess), "key": asKey,
		} {
			if n := count(read(do, q)); n != 1 {
				t.Errorf("%s, query %q: %d entries, want 1", name, q, n)
			}
		}
		if n := count(read(asSession(fx.bobSess), q)); n != 0 {
			t.Errorf("viewer, query %q: %d entries, want 0", q, n)
		}
	}
}
