// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
)

// moveIfMatch posts a cross-space move with an If-Match header.
func (c *capFixture) moveIfMatch(t *testing.T, nodeID, space, etag string) *httptest.ResponseRecorder {
	t.Helper()
	req := jsonRequest(t, "POST", "/api/v1/nodes/"+nodeID+"/move", map[string]any{"folder": space})
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("If-Match", etag)
	rec := httptest.NewRecorder()
	c.s.Handler().ServeHTTP(rec, req)
	return rec
}

// TestMoveToMissingSpaceIsRefusedBeforeTheWalk: a tree over max_nodes moved to a space that does not exist answers
// not_found, not the size answer (which only a walk can give), and spends none of the budget: the budget of 6 (the fee
// of 5 and one node) still lets a one-file move through after ten such tries.
func TestMoveToMissingSpaceIsRefusedBeforeTheWalk(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(6)
	dir := c.tree(t, "t", 21)
	for i := 0; i < 10; i++ {
		wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": id.New("fld")}), 404, apierr.NotFound)
	}
	one := putNode(t, c.s, c.key, c.f, "/one.txt", "1")
	if st := c.move(t, one.ID, c.g); st != 200 {
		t.Errorf("a one-file move after ten refused tries = %d, want 200 (they must spend nothing)", st)
	}
}

// TestMoveToForbiddenSpaceIsRefusedBeforeTheWalk: a member with only read on the destination space gets 403 for a tree over max_nodes (the size answer only a walk gives)
// and the try spends nothing: the fee is charged only after the destination is checked.
func TestMoveToForbiddenSpaceIsRefusedBeforeTheWalk(t *testing.T) {
	t.Parallel()
	m := newMemberFixture(t)
	m.s.limitClock = frozenLimitClock
	m.s.moveFee = 5
	m.s.limits[transferNodesLimiter] = newLimiterRate(6, time.Hour)
	h := newFolder(t, m.s, m.key, m.acc.ID, "Third")
	m.grant(t, h.ID, "write")
	m.s.cfg.Copy.MaxNodes = 2
	dir := mkdirs(t, m.s, m.key, m.f.ID, "/t")
	for i := 0; i < 3; i++ {
		putNode(t, m.s, m.key, m.f.ID, "/t/"+string(rune('a'+i))+".txt", "x")
	}
	for i := 0; i < 10; i++ {
		wantError(t, callSession(t, m.s, m.sess, "POST", "/api/v1/nodes/"+dir.ID+"/move", map[string]any{"folder": m.g.ID}), 403, apierr.Forbidden)
	}
	if st := callSession(t, m.s, m.sess, "POST", "/api/v1/nodes/"+m.fileF.ID+"/move", map[string]any{"folder": h.ID}).Code; st != 200 {
		t.Errorf("a one-file move after ten refused tries = %d, want 200 (they must spend nothing)", st)
	}
}

// TestFailedMovesKeepTheFee: a move that fails in the write, on a name clash or a stale If-Match, keeps the count fee

func TestFailedMovesKeepTheFee(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(20)
	a, b := c.tree(t, "a", 5), c.tree(t, "b", 5)
	mkdirs(t, c.s, c.key, c.g, "/a") // a name clash in the destination
	if st := c.move(t, a.ID, c.g); st != 409 {
		t.Fatalf("clashing move = %d, want 409", st)
	}
	wantError(t, c.moveIfMatch(t, b.ID, c.g, `"stale"`), 412, apierr.PreconditionFailed)
	// 20 - 5 - 5 = 10 are left: b's move needs the fee and 5 nodes, and nets 5.
	if st := c.move(t, b.ID, c.g); st != 200 {
		t.Fatalf("move after two failures = %d, want 200", st)
	}
	// 5 are left, a sync copy of 5 nodes takes them all (no fee), so a failed move kept exactly its fee.
	d := c.tree(t, "d", 5)
	if st := c.status(t, "POST", "/api/v1/nodes/"+d.ID+"/copy", map[string]any{"name": "d2"}); st != 201 {
		t.Fatalf("copy of 5 nodes with 5 left = %d, want 201", st)
	}
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+d.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
}

// TestFailedMovesExhaustTheBudget: with a budget for two fees, the third failed try is a 429 from the limiter.
func TestFailedMovesExhaustTheBudget(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(12)
	a := c.tree(t, "a", 1)
	mkdirs(t, c.s, c.key, c.g, "/a")
	for i := 0; i < 2; i++ {
		if st := c.move(t, a.ID, c.g); st != 409 {
			t.Fatalf("try %d = %d, want 409", i+1, st)
		}
	}
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+a.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
}

// TestGoodCrossSpaceMoveNetsOnlyItsNodes: a move that succeeds gets the fee back: after a move of 5 nodes from a budget of
// 10, a sync copy of 5 nodes (no fee) takes what is left.
func TestGoodCrossSpaceMoveNetsOnlyItsNodes(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(10)
	a, b := c.tree(t, "a", 5), c.tree(t, "b", 5)
	if st := c.move(t, a.ID, c.g); st != 200 {
		t.Fatalf("move = %d, want 200", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+b.ID+"/copy", map[string]any{"name": "b2"}); st != 201 {
		t.Errorf("copy of 5 nodes with 5 left = %d, want 201 (the fee must have come back)", st)
	}
}

// refusedMoveSetup gives a budget of 20 with 10 spent on a copy, so the 5 fee of an 8-node move fits but the items do
// not (5 + 8 > 10 left).
func refusedMoveSetup(t *testing.T) (*capFixture, nodeJSON) {
	t.Helper()
	c := newCapFixture(t)
	c.budget(20)
	spent, big := c.tree(t, "spent", 10), c.tree(t, "big", 8)
	if st := c.status(t, "POST", "/api/v1/nodes/"+spent.ID+"/copy", map[string]any{"name": "spent2"}); st != 201 {
		t.Fatalf("copy of 10 nodes = %d, want 201", st)
	}
	return c, big
}

// TestLimiterRefusedMoveCanPassAtRetryAfter: a move whose items the limiter refuses answers 429 with Retry-After, and the
// same move succeeds once the clock has advanced by that time: the fee is not kept.
func TestLimiterRefusedMoveCanPassAtRetryAfter(t *testing.T) {
	t.Parallel()
	c, big := refusedMoveSetup(t)
	now := frozenLimitInstant
	c.s.limitClock = func() time.Time { return now }
	rec := call(t, c.s, "POST", "/api/v1/nodes/"+big.ID+"/move", c.key, map[string]any{"folder": c.g})
	wantError(t, rec, 429, apierr.RateLimited)
	secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || secs <= 0 {
		t.Fatalf("Retry-After = %q, want a positive number of seconds", rec.Header().Get("Retry-After"))
	}
	now = now.Add(time.Duration(secs) * time.Second)
	if st := c.move(t, big.ID, c.g); st != 200 {
		t.Errorf("move at Retry-After = %d, want 200", st)
	}
}

// TestLimiterRefusedMoveKeepsTheFee: the refused move keeps its fee of 5, so a copy of the old remainder (10 items) is
// refused and one of the remainder less the fee (5 items) passes.
func TestLimiterRefusedMoveKeepsTheFee(t *testing.T) {
	t.Parallel()
	c, big := refusedMoveSetup(t)
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+big.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
	ten, five := c.tree(t, "ten", 10), c.tree(t, "five", 5)
	if st := c.status(t, "POST", "/api/v1/nodes/"+ten.ID+"/copy", map[string]any{"name": "ten2"}); st != 429 {
		t.Errorf("copy of 10 nodes after the refused move = %d, want 429 (the fee must be kept)", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+five.ID+"/copy", map[string]any{"name": "five2"}); st != 201 {
		t.Errorf("copy of 5 nodes after the refused move = %d, want 201", st)
	}
}

// TestRefusedMoveRetryIsRefusedBeforeTheWalk: an immediate second try of a move the item limit refused is refused at the
// fee step, before any walk, so a tight loop of such moves is not free. Budget 20 with 11 spent leaves 9: the first try
// pays the fee of 5 and is refused for its 8 items, and the 4 left cannot pay a second fee.
func TestRefusedMoveRetryIsRefusedBeforeTheWalk(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(20)
	spent, big := c.tree(t, "spent", 11), c.tree(t, "big", 8)
	if st := c.status(t, "POST", "/api/v1/nodes/"+spent.ID+"/copy", map[string]any{"name": "spent2"}); st != 201 {
		t.Fatalf("copy of 11 nodes = %d, want 201", st)
	}
	c.s.limitClock = frozenLimitClock
	walks := 0
	c.s.beforeMoveCount = func() { walks++ }
	for i := 0; i < 2; i++ {
		wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+big.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
	}
	if walks != 1 {
		t.Errorf("walks for 2 tries = %d, want 1", walks)
	}
}

// TestTransferBudgetFitsTheLargestMoveAndItsFee: with copy.max_nodes above 95,000 the burst still covers a move of
// max_nodes items plus its count fee, so such a move can pass on a fresh budget. (Building that subtree is too slow for a
// test, so the limiter setup is checked.)
func TestTransferBudgetFitsTheLargestMoveAndItsFee(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Copy.MaxNodes = 96000 })
	if got, want := s.limits[transferNodesLimiter].burst, 96000+moveCountFee; got < want {
		t.Errorf("transfer budget burst = %d, want at least %d (max_nodes + fee)", got, want)
	}
}

// TestCancelledCountWalkKeepsTheFee: a caller that disconnects during the count walk of a cross-space move is refused
// by the walk with a cancelled context and keeps the fee, so repeated walks are not free. Budget 10, fee 5: the cancelled
// try leaves 5, and a following 6-item copy is refused while a 5-item one passes. (The store has no fault seam, so the
// server-side walk error that gives the fee back is not tested.)
func TestCancelledCountWalkKeepsTheFee(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(10)
	a := c.tree(t, "a", 3)
	six, five := c.tree(t, "six", 6), c.tree(t, "five", 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.s.beforeMoveCount = cancel
	req := jsonRequest(t, "POST", "/api/v1/nodes/"+a.ID+"/move", map[string]any{"folder": c.g}).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+c.key)
	c.s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	c.s.beforeMoveCount = nil
	if st := c.status(t, "POST", "/api/v1/nodes/"+six.ID+"/copy", map[string]any{"name": "six2"}); st != 429 {
		t.Errorf("copy of 6 nodes with 5 left = %d, want 429 (the cancelled walk must keep its fee)", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+five.ID+"/copy", map[string]any{"name": "five2"}); st != 201 {
		t.Errorf("copy of 5 nodes with 5 left = %d, want 201", st)
	}
}
