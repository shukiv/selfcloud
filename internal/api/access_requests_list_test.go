// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// referencePendingList is the listing as it was before the batched role read: the oldest pending requests of the
// account, each decided by nodeSharingAccess and mayShare. The test compares the handler with it.
func referencePendingList(ctx context.Context, s *Server, p *auth.Principal, limit int) ([]string, error) {
	scan, _, err := s.store.PendingAccessRequests(ctx, p.AccountID, store.Page{Limit: maxPendingScan})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ar := range scan {
		if len(out) == limit {
			break
		}
		n, role, err := nodeSharingAccess(ctx, s.store, p, ar.NodeID)
		if apierr.From(err).Code == apierr.NotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		ok, err := mayShare(ctx, s.store, n, role)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, ar.ID)
		}
	}
	return out, nil
}

// TestPendingListEqualsTheWalkForEveryPrincipal: the listing with its batched role read returns what the walk of every
// row returned, in the same order, for each kind of caller and at several page sizes.
func TestPendingListEqualsTheWalkForEveryPrincipal(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	ctx := context.Background()

	// Two team spaces. In the first, editors may share below /a only. In the second, sharing is for managers.
	fld2 := newFolder(t, fx.s, fx.key, fx.acc.ID, "Locked")
	root1, root2 := fx.rootOf(t, fx.fld.ID), fx.rootOf(t, fld2.ID)
	fx.flag(t, fx.a.ID, map[string]any{"editors_can_share": true})
	fx.settings(t, fld2.ID, map[string]any{"sharing_managers_only": true})
	fx.flag(t, root2, map[string]any{"editors_can_share": true})

	deep, sib := fx.deep.ID, fx.sib.ID
	top := putNode(t, fx.s, fx.key, fx.fld.ID, "/top.txt", "t").ID
	locked := putNode(t, fx.s, fx.key, fld2.ID, "/f.txt", "l").ID
	gone := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/gone.txt", "g").ID

	// The principals: an owner, an editor by a direct grant, an editor through a group, a manager by inheritance,
	// a viewer, the owner of a personal folder, a manager of the second space, and the account key.
	ownerRec := call(t, fx.s, "POST", "/api/v1/accounts/"+fx.acc.ID+"/users", fx.key,
		map[string]any{"email": "owner@example.com", "verification": "link", "role": "owner"})
	wantStatus(t, ownerRec, 201)
	ownerRec = call(t, fx.s, "POST", "/api/v1/auth/verify", "",
		map[string]any{"token": decode[userResponse](t, ownerRec).Verification.Token, "password": testPassword})
	wantStatus(t, ownerRec, 200)
	ownerSess := sessionFrom(t, fx.s, ownerRec)
	owner := decode[meResponse](t, callSession(t, fx.s, ownerSess, "GET", "/api/v1/me", nil))

	direct := newMember(t, fx, "direct@example.com")
	viaGroup := newMember(t, fx, "group@example.com")
	inherit := newMember(t, fx, "inherit@example.com")
	viewer := newMember(t, fx, "viewer@example.com")
	spaceMgr := newMember(t, fx, "space@example.com")
	fx.grant(t, fx.a.ID, direct.user.ID, "editor")
	fx.grant(t, root2, direct.user.ID, "editor")
	grp := fx.group(t, "editors")
	fx.inGroup(t, grp, viaGroup.user.ID, true)
	fx.grant(t, root1, grp, "editor")
	fx.grant(t, root2, grp, "editor")
	fx.grant(t, fx.a.ID, inherit.user.ID, "manager")
	fx.grant(t, root1, viewer.user.ID, "viewer")
	fx.grant(t, root2, spaceMgr.user.ID, "manager")
	pf := fx.personalFolder(t, fx.annSess)
	mine := putNode(t, fx.s, fx.key, pf, "/mine.txt", "m").ID

	// Pending requests from three people on nodes in all those places, and one on a node that is then trashed.
	for _, email := range []string{"carol@example.com", "dave@example.com", "erin@example.com"} {
		asker := newMember(t, fx, email)
		for _, node := range []string{deep, sib, top, locked, mine, gone} {
			wantStatus(t, callSession(t, fx.s, asker.sess, "POST", "/api/v1/nodes/"+node+"/access-requests",
				map[string]any{"role": "editor"}), 202)
		}
	}
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+gone, fx.key, nil), 204)

	type caller struct {
		name string
		p    *auth.Principal
		sess testSession
		key  string
	}
	user := func(name string, id string, role string, sess testSession) caller {
		return caller{name: name, sess: sess, p: &auth.Principal{Kind: auth.KindUser, ID: id, UserID: id,
			AccountID: fx.acc.ID, Role: role}}
	}
	callers := []caller{
		user("owner", owner.User.ID, auth.RoleOwner, ownerSess),
		user("direct editor", direct.user.ID, "member", direct.sess),
		user("group editor", viaGroup.user.ID, "member", viaGroup.sess),
		user("inherited manager", inherit.user.ID, "member", inherit.sess),
		user("viewer", viewer.user.ID, "member", viewer.sess),
		user("personal folder owner", fx.ann.ID, "member", fx.annSess),
		user("space manager", spaceMgr.user.ID, "member", spaceMgr.sess),
		{name: "account key", key: fx.key, p: &auth.Principal{Kind: auth.KindAccountKey, ID: "key", AccountID: fx.acc.ID}},
	}
	seen := map[string]int{}
	for _, c := range callers {
		for _, limit := range []int{1, 2, 3, 5, 100} {
			want, err := referencePendingList(ctx, fx.s, c.p, limit)
			if err != nil {
				t.Fatalf("%s: reference: %v", c.name, err)
			}
			path := fmt.Sprintf("/api/v1/access-requests?limit=%d", limit)
			rec := callSession(t, fx.s, c.sess, "GET", path, nil)
			if c.key != "" {
				rec = call(t, fx.s, "GET", path, c.key, nil)
			}
			wantStatus(t, rec, 200)
			var got []string
			for _, it := range decode[listResponse[accessRequestJSON]](t, rec).Items {
				got = append(got, it.ID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, limit %d: listing = %v, walk = %v", c.name, limit, got, want)
			}
			if limit == 100 {
				seen[c.name] = len(got)
			}
		}
	}
	// The fixture must be telling: the callers differ in what they decide.
	if seen["owner"] == 0 || seen["viewer"] != 0 || seen["direct editor"] == 0 ||
		seen["direct editor"] >= seen["owner"] || seen["account key"] < seen["owner"] {
		t.Errorf("counts decided per caller = %v: the fixture does not exercise the cases", seen)
	}
}

// askCapFixture is a sharing fixture whose ask limiter is wide, so a test can ask more than the hourly limit.
func askCapFixture(t *testing.T) *sharingFixture {
	t.Helper()
	fx := newSharingFixture(t)
	fx.s.limits["access.request"] = newLimiterRate(100000, time.Hour)
	return fx
}

func (fx *sharingFixture) askEditor(t *testing.T, sess testSession, node string) {
	t.Helper()
	rec := callSession(t, fx.s, sess, "POST", "/api/v1/nodes/"+node+"/access-requests", map[string]any{"role": "editor"})
	wantStatus(t, rec, 202)
	if rec.Body.Len() != 0 {
		t.Fatalf("202 body = %q, want empty", rec.Body)
	}
}

func (fx *sharingFixture) pendingOf(t *testing.T, user string) int {
	t.Helper()
	var n int
	err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		var err error
		n, err = tx.CountPendingAccessRequests(context.Background(), fx.acc.ID, user)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (fx *sharingFixture) requestAudits(t *testing.T) int {
	t.Helper()
	all, _, err := fx.s.store.AuditLog(context.Background(), fx.acc.ID, "", true, store.Page{Limit: 100000})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range all {
		if e.Action == "access.request" {
			n++
		}
	}
	return n
}

// TestPendingRequestsPerRequesterAreCapped: a person holds at most maxPendingPerRequester pending requests in an
// account. A new ask beyond that answers 202 and records nothing, not even an audit entry. A repeat on a node already
// pending collapses as before. Deciding one frees a place, and another person is not affected.
func TestPendingRequestsPerRequesterAreCapped(t *testing.T) {
	t.Parallel()
	fx := askCapFixture(t)
	nodes := make([]string, maxPendingPerRequester+2)
	for i := range nodes {
		nodes[i] = putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/cap%03d.txt", i), "x").ID
	}
	for _, n := range nodes[:maxPendingPerRequester] {
		fx.askEditor(t, fx.annSess, n)
	}
	if got := fx.pendingOf(t, fx.ann.ID); got != maxPendingPerRequester {
		t.Fatalf("pending after %d asks = %d", maxPendingPerRequester, got)
	}
	audits := fx.requestAudits(t)

	fx.askEditor(t, fx.annSess, nodes[maxPendingPerRequester]) // the 101st, on a new node
	if got := fx.pendingOf(t, fx.ann.ID); got != maxPendingPerRequester {
		t.Errorf("pending after the ask beyond the cap = %d, want %d", got, maxPendingPerRequester)
	}
	if got := fx.requestAudits(t); got != audits {
		t.Errorf("audit entries = %d, want %d: a refused ask is not audited", got, audits)
	}

	fx.askEditor(t, fx.annSess, nodes[0]) // a repeat collapses, cap or not
	if got := fx.pendingOf(t, fx.ann.ID); got != maxPendingPerRequester {
		t.Errorf("pending after a repeat = %d, want %d", got, maxPendingPerRequester)
	}

	// Another person is not affected.
	fx.askEditor(t, fx.bobSess, nodes[maxPendingPerRequester])
	if got := fx.pendingOf(t, fx.bob.ID); got != 1 {
		t.Errorf("bob's pending = %d, want 1", got)
	}

	// After one of ann's is decided, a new ask records again.
	reqID := firstRequestOn(t, fx, nodes[0])
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/access-requests/"+reqID+"/deny", fx.key, nil), 200)
	if got := fx.pendingOf(t, fx.ann.ID); got != maxPendingPerRequester-1 {
		t.Fatalf("pending after a decision = %d, want %d", got, maxPendingPerRequester-1)
	}
	fx.askEditor(t, fx.annSess, nodes[maxPendingPerRequester+1])
	if got := fx.pendingOf(t, fx.ann.ID); got != maxPendingPerRequester {
		t.Errorf("pending after a new ask = %d, want %d", got, maxPendingPerRequester)
	}
}
