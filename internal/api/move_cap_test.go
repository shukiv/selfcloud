// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
)

// capFixture is an account with two spaces, f and g, and a Copy.MaxNodes of 20.
type capFixture struct {
	s    *Server
	key  string
	acc  string
	f, g string
}

func newCapFixture(t *testing.T) *capFixture {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Copy.MaxNodes = 20 })
	s.limitClock = frozenLimitClock
	s.moveFee = 5 // production uses moveCountFee (5000); a small fee keeps the budgets in these tests small
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	return &capFixture{s: s, key: key, acc: acc.ID, f: newFolder(t, s, key, acc.ID, "Docs").ID,
		g: newFolder(t, s, key, acc.ID, "Other").ID}
}

// tree makes a folder named name in space f holding n nodes in all, itself included.
func (c *capFixture) tree(t *testing.T, name string, n int) nodeJSON {
	t.Helper()
	dir := mkdirs(t, c.s, c.key, c.f, "/"+name)
	for i := 1; i < n; i++ {
		putNode(t, c.s, c.key, c.f, fmt.Sprintf("/%s/f%d.txt", name, i), "x")
	}
	return dir
}

func (c *capFixture) move(t *testing.T, id, space string) int {
	t.Helper()
	return c.status(t, "POST", "/api/v1/nodes/"+id+"/move", map[string]any{"folder": space})
}

func (c *capFixture) status(t *testing.T, method, path string, body any) int {
	t.Helper()
	return call(t, c.s, method, path, c.key, body).Code
}

func (c *capFixture) head(t *testing.T) int64 {
	t.Helper()
	h, err := c.s.store.NodeChangesHead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (c *capFixture) budget(n int) {
	c.s.limits[transferNodesLimiter] = newLimiterRate(n, time.Hour)
}

func (c *capFixture) folderOf(t *testing.T, id string) string {
	t.Helper()
	return decode[nodeJSON](t, call(t, c.s, "GET", "/api/v1/nodes/"+id, c.key, nil)).FolderID
}

// TestCrossSpaceMoveAboveMaxNodesIsRefused: a move into another space of max_nodes+1 nodes is refused with the cap
// answer, nothing moves, no journal row is written, and the refusal spends only the count fee (5) of the node budget.
func TestCrossSpaceMoveAboveMaxNodesIsRefused(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(30)
	dir := c.tree(t, "t", 21)
	head := c.head(t)
	e := wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g}), 413, apierr.TooLarge)
	if e.Message != "too many items to move to another space at once; move it in parts" {
		t.Errorf("message = %q", e.Message)
	}
	if e.Details["max_nodes"] != float64(20) || e.Details["nodes"] != float64(21) {
		t.Errorf("details = %v", e.Details)
	}
	if got := c.folderOf(t, dir.ID); got != c.f {
		t.Errorf("the refused move left the folder at %s, want %s", got, c.f)
	}
	if h := c.head(t); h != head {
		t.Errorf("journal head %d -> %d: the refused move wrote rows", head, h)
	}
	// The refusal kept only its fee of 5: 25 of the 30 are left, so a move of 20 (the fee and 20 nodes) passes.
	ok := c.tree(t, "u", 20)
	if st := c.move(t, ok.ID, c.g); st != 200 {
		t.Errorf("a move of 20 after a capped refusal = %d, want 200", st)
	}
}

// TestCrossSpaceMoveAtMaxNodesMovesAndKeepsUsage: exactly max_nodes nodes move, and usage moves as it did before.
func TestCrossSpaceMoveAtMaxNodesMovesAndKeepsUsage(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	dir := c.tree(t, "t", 20)
	ctx := context.Background()
	fb, err := c.s.store.FolderUsage(ctx, c.acc, c.f)
	if err != nil {
		t.Fatal(err)
	}
	gb, _ := c.s.store.FolderUsage(ctx, c.acc, c.g)
	accBefore := usageOf(t, c.s, c.key, c.acc)
	if fb.Files != 19 || fb.Bytes != 19 {
		t.Fatalf("setup: source usage %+v, want 19 files and 19 bytes", fb)
	}
	if st := c.move(t, dir.ID, c.g); st != 200 {
		t.Fatalf("move of exactly max_nodes = %d, want 200", st)
	}
	fa, _ := c.s.store.FolderUsage(ctx, c.acc, c.f)
	ga, _ := c.s.store.FolderUsage(ctx, c.acc, c.g)
	if fa.Files != 0 || fa.Bytes != 0 || ga.Files != gb.Files+19 || ga.Bytes != gb.Bytes+19 {
		t.Errorf("usage after: source %+v, destination %+v (before %+v)", fa, ga, gb)
	}
	if got := usageOf(t, c.s, c.key, c.acc); got != accBefore {
		t.Errorf("a move changed the account's usage: %+v -> %+v", accBefore, got)
	}
	for _, space := range []string{c.f, c.g} {
		st, err := c.s.store.QuotaStateOf(ctx, c.acc, space)
		if err != nil {
			t.Fatal(err)
		}
		want := int64(0)
		if space == c.g {
			want = 19
		}
		if st.Folder.Bytes != want || st.Account.Bytes != accBefore.UsedBytes {
			t.Errorf("quota state of %s: folder %+v, account %+v", space, st.Folder, st.Account)
		}
	}
}

// TestSameSpaceMoveIsNotCappedOrCharged: a move inside one space of three times max_nodes goes through, and spends none
// of the node budget even once it is gone.
func TestSameSpaceMoveIsNotCappedOrCharged(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(6) // the count fee of one cross-space move and one node
	dir := c.tree(t, "t", 60)
	dest := mkdirs(t, c.s, c.key, c.f, "/dest")
	if st := c.status(t, "POST", "/api/v1/nodes/"+dir.ID+"/move", map[string]any{"parent": dest.ID}); st != 200 {
		t.Errorf("same-space move of 60 nodes = %d, want 200", st)
	}
	// The budget of 6 is untouched: one cross-space move of a single file still passes.
	one := putNode(t, c.s, c.key, c.f, "/one.txt", "1")
	if st := c.move(t, one.ID, c.g); st != 200 {
		t.Errorf("cross-space move after same-space moves = %d, want 200", st)
	}
}

// TestTransferNodeBudget: cross-space moves and sync copies are charged by node count; the one that passes the budget is
// 429 with Retry-After and changes nothing.
func TestTransferNodeBudget(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(13)
	a, b, d := c.tree(t, "a", 5), c.tree(t, "b", 5), c.tree(t, "d", 5)
	if st := c.move(t, a.ID, c.g); st != 200 { // 5 of 13
		t.Fatalf("first move = %d", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+b.ID+"/copy", map[string]any{"name": "b2"}); st != 201 { // 10 of 13
		t.Fatalf("sync copy = %d, want 201", st)
	}
	head := c.head(t)
	rec := call(t, c.s, "POST", "/api/v1/nodes/"+d.ID+"/move", c.key, map[string]any{"folder": c.g})
	wantError(t, rec, 429, apierr.RateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	if got := c.folderOf(t, d.ID); got != c.f {
		t.Errorf("the refused move left the folder at %s", got)
	}
	if h := c.head(t); h != head {
		t.Errorf("journal head %d -> %d: the refused move wrote rows", head, h)
	}
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+d.ID+"/copy", c.key, map[string]any{"name": "d2"}), 429, apierr.RateLimited)
	// A refused charge spent nothing: 3 are left, so a sync copy of 2 nodes still passes (a copy pays no count fee).
	two := c.tree(t, "two", 2)
	if st := c.status(t, "POST", "/api/v1/nodes/"+two.ID+"/copy", map[string]any{"name": "two2"}); st != 201 {
		t.Errorf("a copy within what is left = %d, want 201", st)
	}
	// Same-space moves are not charged, whatever is left.
	if st := c.status(t, "POST", "/api/v1/nodes/"+d.ID+"/move", map[string]any{"name": "renamed"}); st != 200 {
		t.Errorf("same-space move with the budget spent = %d, want 200", st)
	}
}

// TestFailedMoveRefundsItsNodes: a cross-space move that the write refuses gives its node charge back (and keeps the fee).
func TestFailedMoveRefundsItsNodes(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(15) // the kept fee of 5, then the fee and 5 nodes again
	a := c.tree(t, "a", 5)
	mkdirs(t, c.s, c.key, c.g, "/a") // a name clash in the destination
	if st := c.move(t, a.ID, c.g); st != 409 {
		t.Fatalf("clashing move = %d, want 409", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+a.ID+"/move", map[string]any{"folder": c.g, "name": "a2"}); st != 200 {
		t.Errorf("move after the refused one = %d, want 200 (the failed move must refund its 5 nodes)", st)
	}
}

// TestMoveCapCountsTrashedNodes: 13 live nodes plus 10 trashed ones is over max_nodes (20) in all: a move rewrites and
// journals the trashed ones too, so it is refused.
func TestMoveCapCountsTrashedNodes(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	dir := c.tree(t, "t", 13)
	for i := 0; i < 10; i++ {
		f := putNode(t, c.s, c.key, c.f, fmt.Sprintf("/t/g%d.txt", i), "x")
		wantStatus(t, call(t, c.s, "DELETE", "/api/v1/nodes/"+f.ID, c.key, nil), 204)
	}
	if n, err := c.s.store.SubtreeSize(context.Background(), c.acc, dir.ID, 100); err != nil || n != 13 {
		t.Fatalf("setup: live size %d, %v; want 13", n, err)
	}
	head := c.head(t)
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g}), 413, apierr.TooLarge)
	if h := c.head(t); h != head {
		t.Errorf("journal head %d -> %d", head, h)
	}
}

// TestMoveRacedIntoAnotherSpaceIsRefused: the item is moved into another space between a move's start and its write, so
// the request (to the item's old space) was neither counted nor charged. The write refuses it as a conflict and moves
// nothing.
func TestMoveRacedIntoAnotherSpaceIsRefused(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	dir := c.tree(t, "t", 5)
	var head int64
	c.s.beforeWrite = func() {
		c.s.beforeWrite = nil // the hook runs once
		if st := c.move(t, dir.ID, c.g); st != 200 {
			t.Errorf("the racing move = %d, want 200", st)
		}
		head = c.head(t)
	}
	t.Cleanup(func() { c.s.beforeWrite = nil })
	// folder = the old space: not a folder change as the request starts, one inside the write.
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.f}), 409, apierr.Conflict)
	if got := c.folderOf(t, dir.ID); got != c.g {
		t.Errorf("the tree is in %s, want it left in %s", got, c.g)
	}
	if h := c.head(t); h != head {
		t.Errorf("journal head %d -> %d after the refused move", head, h)
	}
}

// TestRefusedMovesSpendTheBudget: a move refused for its size keeps the count fee, so a caller cannot loop them for
// free; once the budget is spent the move is a 429 and nothing moved.
func TestRefusedMovesSpendTheBudget(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(12) // two fees of 5 leave 2: not enough for a third
	dir := c.tree(t, "t", 21)
	head := c.head(t)
	for i := 0; i < 2; i++ {
		wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g}), 413, apierr.TooLarge)
	}
	rec := call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g})
	wantError(t, rec, 429, apierr.RateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	if got := c.folderOf(t, dir.ID); got != c.f {
		t.Errorf("the tree is in %s, want it left in %s", got, c.f)
	}
	if h := c.head(t); h != head {
		t.Errorf("journal head %d -> %d", head, h)
	}
}

// TestSpentBudgetRefusesBeforeCounting: with the budget spent, a move of a tree over max_nodes is a 429, not a 413. The
// size answer exists only after the walk, so the 429 shows the walk did not run.
func TestSpentBudgetRefusesBeforeCounting(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(5)
	dir := c.tree(t, "t", 21)
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g}), 413, apierr.TooLarge) // spends the fee
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
}

// TestSameSpaceMoveIgnoresASpentBudget: with the node budget spent (a 429 seen), a rename and a move by parent inside
// one space still pass, and they leave the budget spent: a later cross-space move is still a 429.
func TestSameSpaceMoveIgnoresASpentBudget(t *testing.T) {
	t.Parallel()
	c := newCapFixture(t)
	c.budget(5)
	big := c.tree(t, "big", 21)
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+big.ID+"/move", c.key, map[string]any{"folder": c.g}), 413, apierr.TooLarge) // spends the fee
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+big.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
	a := c.tree(t, "a", 3)
	dest := mkdirs(t, c.s, c.key, c.f, "/dest")
	if st := c.status(t, "POST", "/api/v1/nodes/"+a.ID+"/move", map[string]any{"name": "a2"}); st != 200 {
		t.Errorf("rename with the budget spent = %d, want 200", st)
	}
	if st := c.status(t, "POST", "/api/v1/nodes/"+a.ID+"/move", map[string]any{"parent": dest.ID}); st != 200 {
		t.Errorf("move by parent with the budget spent = %d, want 200", st)
	}
	wantError(t, call(t, c.s, "POST", "/api/v1/nodes/"+a.ID+"/move", c.key, map[string]any{"folder": c.g}), 429, apierr.RateLimited)
}
