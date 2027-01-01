// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// newTransferCapFixture is a sharing fixture with a copy.max_nodes of 20, a count fee of 5 and the given node budget
// for each caller. It also returns ann's and bob's My files.
func newTransferCapFixture(t *testing.T, budget int) (fx *sharingFixture, annPF, bobPF string) {
	t.Helper()
	fx = newSharingFixture(t)
	fx.s.cfg.Copy.MaxNodes = 20
	fx.s.limitClock = frozenLimitClock
	fx.s.moveFee = 5
	fx.s.limits[transferNodesLimiter] = newLimiterRate(budget, time.Hour)
	return fx, fx.personalFolder(t, fx.annSess), fx.personalFolder(t, fx.bobSess)
}

// annTree makes a folder of n nodes in all, itself included, in a folder as ann.
func (fx *sharingFixture) annTree(t *testing.T, fld, path string, n int) nodeJSON {
	t.Helper()
	dir := fx.sessionDir(t, fx.annSess, fld, path)
	for i := 1; i < n; i++ {
		fx.sessionFile(t, fx.annSess, fld, fmt.Sprintf("%s/f%d.txt", path, i), "x")
	}
	return dir
}

// annGives transfers an item to bob as ann.
func (fx *sharingFixture) annGives(t *testing.T, nodeID string) *httptest.ResponseRecorder {
	t.Helper()
	return callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+nodeID+"/transfer-ownership",
		map[string]any{"to": fx.bob.ID})
}

// keyGives transfers an item as the account key.
func (fx *sharingFixture) keyGives(t *testing.T, nodeID, to string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, fx.s, "POST", "/api/v1/nodes/"+nodeID+"/transfer-ownership", fx.key, map[string]any{"to": to})
}

// keyMoves moves an item into another folder as the account key.
func (fx *sharingFixture) keyMoves(t *testing.T, nodeID, fld string) {
	t.Helper()
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+nodeID+"/move", fx.key, map[string]any{"folder": fld}), 200)
}

// wantUnmoved checks that an item kept the owner, folder and parent it had.
func (fx *sharingFixture) wantUnmoved(t *testing.T, was nodeJSON, owner string) {
	t.Helper()
	got := fx.nodeOf(t, was.ID)
	if got.OwnerID != owner || got.FolderID != was.FolderID || got.ParentID != fx.rootOf(t, was.FolderID) {
		t.Errorf("after the refusal: owner %q folder %q parent %q, want %q, %q and the folder's root",
			got.OwnerID, got.FolderID, got.ParentID, owner, was.FolderID)
	}
}

// TestTransferAboveMaxNodesIsRefused: a transfer out of My files of max_nodes+1 nodes gets the move's size answer and
// moves nothing; one of exactly max_nodes passes.
func TestTransferAboveMaxNodesIsRefused(t *testing.T) {
	t.Parallel()
	fx, annPF, bobPF := newTransferCapFixture(t, 100)
	big := fx.annTree(t, annPF, "/big", 21)
	e := wantError(t, fx.annGives(t, big.ID), 413, apierr.TooLarge)
	if e.Message != "too many items to move to another space at once; move it in parts" {
		t.Errorf("message = %q", e.Message)
	}
	if e.Details["max_nodes"] != float64(20) || e.Details["nodes"] != float64(21) {
		t.Errorf("details = %v", e.Details)
	}
	fx.wantUnmoved(t, big, fx.ann.ID)

	fits := fx.annTree(t, annPF, "/fits", 20)
	wantStatus(t, fx.annGives(t, fits.ID), 200)
	if got := fx.nodeOf(t, fits.ID); got.OwnerID != fx.bob.ID || got.FolderID != bobPF {
		t.Errorf("transfer of max_nodes: owner %q folder %q, want bob's", got.OwnerID, got.FolderID)
	}
}

// TestTransferSpendsTheNodeBudget: a transfer gets its fee back and pays by node count, from the budget moves use. Once
// what is left cannot pay for the next one, a transfer and a move are both a 429 with Retry-After.
func TestTransferSpendsTheNodeBudget(t *testing.T) {
	t.Parallel()
	fx, annPF, _ := newTransferCapFixture(t, 15)
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "editor")
	a, b := fx.annTree(t, annPF, "/a", 5), fx.annTree(t, annPF, "/b", 6)
	wantStatus(t, fx.annGives(t, a.ID), 200)
	// 10 are left: the fee of 5 fits and the 6 nodes do not, so the fee is kept and 5 are left.
	rec := fx.annGives(t, b.ID)
	wantError(t, rec, 429, apierr.RateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	fx.wantUnmoved(t, b, fx.ann.ID)
	// A move of one file needs the fee and one node: 6 of the 5 left.
	one := fx.sessionFile(t, fx.annSess, annPF, "/one.txt", "1")
	rec = callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+one.ID+"/move",
		map[string]any{"folder": fx.fld.ID, "parent": fx.c.ID})
	wantError(t, rec, 429, apierr.RateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the move's 429 has no Retry-After")
	}
}

// TestTransferInATeamSpaceIsNotCountedOrCharged: nothing moves in a team space, so a tree above max_nodes changes owner
// with no walk, on a budget that could not pay for one.
func TestTransferInATeamSpaceIsNotCountedOrCharged(t *testing.T) {
	t.Parallel()
	fx, annPF, _ := newTransferCapFixture(t, 6)
	walks := 0
	fx.s.beforeMoveCount = func() { walks++ }
	dir := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/big")
	for i := 0; i < 21; i++ {
		putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/big/f%d.txt", i), "x")
	}
	wantStatus(t, fx.keyGives(t, dir.ID, fx.ann.ID), 200)
	wantStatus(t, fx.keyGives(t, dir.ID, fx.bob.ID), 200)
	if got := fx.nodeOf(t, dir.ID); got.OwnerID != fx.bob.ID || got.FolderID != fx.fld.ID {
		t.Errorf("owner %q folder %q, want bob's in the team space", got.OwnerID, got.FolderID)
	}
	if walks != 0 {
		t.Errorf("team-space transfers made %d count walks, want 0", walks)
	}
	// The budget of 6 is whole: a transfer of one file (the fee and one node) passes.
	one := fx.sessionFile(t, fx.annSess, annPF, "/one.txt", "1")
	wantStatus(t, fx.keyGives(t, one.ID, fx.bob.ID), 200)
	if walks != 1 {
		t.Errorf("a My files transfer made %d count walks, want 1", walks)
	}
}

// TestTransferRefusalsComeBeforeTheCount: a caller who may not transfer the item, and a recipient who cannot receive
// it, get their own answers for a tree above max_nodes, with no walk and nothing spent.
func TestTransferRefusalsComeBeforeTheCount(t *testing.T) {
	t.Parallel()
	fx, annPF, _ := newTransferCapFixture(t, 6)
	walks := 0
	fx.s.beforeMoveCount = func() { walks++ }
	big := fx.annTree(t, annPF, "/big", 21)
	pending := fx.pendingUser(t, "pending@example.com")
	wantError(t, callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/nodes/"+big.ID+"/transfer-ownership",
		map[string]any{"to": fx.bob.ID}), 404, apierr.NotFound)
	fx.setPerm(t, big.ID, fx.bob.ID, "editor")
	wantError(t, callSession(t, fx.s, fx.bobSess, "POST", "/api/v1/nodes/"+big.ID+"/transfer-ownership",
		map[string]any{"to": fx.bob.ID}), 403, apierr.Forbidden)
	wantError(t, fx.keyGives(t, big.ID, pending.ID), 400, apierr.InvalidRequest)
	wantStatus(t, fx.keyGives(t, big.ID, fx.ann.ID), 200) // ann owns it already: nothing to do
	if walks != 0 {
		t.Errorf("%d count walks, want 0", walks)
	}
	one := fx.sessionFile(t, fx.annSess, annPF, "/one.txt", "1")
	wantStatus(t, fx.keyGives(t, one.ID, fx.bob.ID), 200)
}

// TestFailedTransferRefundsItsNodesAndKeepsTheFee: a transfer that the write refuses gives its node charge back and
// keeps the fee. From 15, the failed one leaves 10: the next needs exactly the fee and its 5 nodes.
func TestFailedTransferRefundsItsNodesAndKeepsTheFee(t *testing.T) {
	t.Parallel()
	fx, annPF, _ := newTransferCapFixture(t, 15)
	a, b, c := fx.annTree(t, annPF, "/a", 5), fx.annTree(t, annPF, "/b", 5), fx.annTree(t, annPF, "/c", 1)
	onceBefore(fx.s, func() {
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+a.ID, fx.key, nil), 204)
	})
	wantError(t, fx.annGives(t, a.ID), 404, apierr.NotFound)
	wantStatus(t, fx.annGives(t, b.ID), 200)
	// 5 are left, one short of a fee and one node: the failed transfer kept its fee.
	wantError(t, fx.annGives(t, c.ID), 429, apierr.RateLimited)
}

// TestTransferRacedByAMoveIsRefused: an item that changes folder between the count and the write was counted in another
// place, or not at all. The write refuses it as a conflict and leaves it where the other request put it.
func TestTransferRacedByAMoveIsRefused(t *testing.T) {
	t.Parallel()
	const msg = "the item moved while this transfer started; try again"
	for name, toTeam := range map[string]bool{"out of My files": true, "into My files": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx, annPF, bobPF := newTransferCapFixture(t, 100)
			from, into, owner := fx.fld.ID, bobPF, fx.bob.ID
			if toTeam {
				from, into, owner = annPF, fx.fld.ID, fx.ann.ID
			} else {
				fx.setPerm(t, fx.rootOf(t, fx.fld.ID), fx.ann.ID, "editor")
			}
			dir := fx.annTree(t, from, "/t", 3)
			to := fx.bob.ID
			if !toTeam {
				to = newMember(t, fx, "cat@example.com").user.ID
			}
			onceBefore(fx.s, func() { fx.keyMoves(t, dir.ID, into) })
			if e := wantError(t, fx.keyGives(t, dir.ID, to), 409, apierr.Conflict); e.Message != msg {
				t.Errorf("message = %q, want %q", e.Message, msg)
			}
			if got := fx.nodeOf(t, dir.ID); got.FolderID != into || got.OwnerID != owner {
				t.Errorf("owner %q folder %q, want %q and %q", got.OwnerID, got.FolderID, owner, into)
			}
		})
	}
}
