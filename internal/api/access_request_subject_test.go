// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// TestApprovalObeysTheTeamSpaceSubjectRule: in a team space only a member holds a permission. A request filed by a
// member who became an owner is refused at approval with the answer a direct grant gets, stays pending, and writes
// no permission. A member's request in the same space is approved as before.
func TestApprovalObeysTheTeamSpaceSubjectRule(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	ask := "/api/v1/nodes/" + fx.deep.ID + "/access-requests"
	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", ask, map[string]any{"role": "viewer"}), 202)
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.ann.ID, fx.key,
		map[string]any{"role": "owner"}), 200)
	reqs := requestsOn(t, fx, fx.deep.ID)
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	wantError(t, call(t, fx.s, "POST", "/api/v1/access-requests/"+reqs[0].ID+"/approve", fx.key, nil),
		400, apierr.InvalidRequest)
	if got := requestsOn(t, fx, fx.deep.ID); len(got) != 1 || got[0].Status != store.RequestPending {
		t.Errorf("requests after the refusal = %+v, want the one still pending", got)
	}
	if rows := fx.rowsOn(t, fx.deep.ID); len(rows) != 0 {
		t.Errorf("permissions written = %d, want 0", len(rows))
	}

	wantStatus(t, callSession(t, fx.s, fx.bobSess, "POST", ask, map[string]any{"role": "viewer"}), 202)
	var bobReq string
	for _, r := range requestsOn(t, fx, fx.deep.ID) {
		if r.UserID == fx.bob.ID {
			bobReq = r.ID
		}
	}
	if bobReq == "" {
		t.Fatal("bob's request is not listed")
	}
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/access-requests/"+bobReq+"/approve", fx.key, nil), 200)
	if rows := fx.rowsOn(t, fx.deep.ID); len(rows) != 1 || rows[0].SubjectID != fx.bob.ID {
		t.Errorf("permissions after the member's approval = %+v, want one for bob", rows)
	}
}
