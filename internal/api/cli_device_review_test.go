// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// listDeviceIDs reads the ids of the devices the person in sess sees on Signed-in devices.
func listDeviceIDs(t *testing.T, s *Server, sess testSession) []string {
	t.Helper()
	var list struct {
		Devices []struct {
			ID string `json:"id"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(callSession(t, s, sess, "GET", "/api/v1/auth/cli/devices", nil).Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(list.Devices))
	for _, d := range list.Devices {
		ids = append(ids, d.ID)
	}
	return ids
}

// A person may end only their own device. Another user's device in the same account, and a device of another account,
// both answer 404, the same as an unknown id, so the answer does not show that the device exists. The owner's
// own device keeps working afterwards.
func TestDeviceRevokeOfAnotherUsersDeviceIsNotFound(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	_, tok := approvedToken(t, s, fx.memSess)
	ids := listDeviceIDs(t, s, fx.memSess)
	if len(ids) != 1 {
		t.Fatalf("devices = %v, want one", ids)
	}
	_, bossSess := verifiedUser(t, s, fx.accKey, fx.acc.ID, "boss@example.com")
	wantError(t, callSession(t, s, bossSess, "DELETE", "/api/v1/auth/cli/devices/"+ids[0], nil), 404, apierr.NotFound)
	wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 200)
}

func TestDeviceRevokeOfAnotherAccountsDeviceIsNotFound(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	_, tok := approvedToken(t, s, fx.memSess)
	ids := listDeviceIDs(t, s, fx.memSess)
	if len(ids) != 1 {
		t.Fatalf("devices = %v, want one", ids)
	}
	beta, betaKey := newAccount(t, s, fx.admin, "Beta")
	_, betaSess := verifiedUser(t, s, betaKey, beta.ID, "ann@example.com")
	wantError(t, callSession(t, s, betaSess, "DELETE", "/api/v1/auth/cli/devices/"+ids[0], nil), 404, apierr.NotFound)
	wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 200)
}

// The request's end is fixed at 600 s from its start. A poll before the end does not move it: a sign-in approved at 650 s
// is refused as expired, and its poll gets expired_token (the sliding mutant accepts the approval).
func TestDeviceApprovalAfterTheFixedEndIsRefused(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	now := t0
	s.store.SetClock(func() time.Time { return now })
	st := cliStart(t, s)

	now = t0.Add(100 * time.Second)
	wantError(t, cliPoll(t, s, st.DeviceCode), 400, apierr.AuthorizationPending)

	now = t0.Add(650 * time.Second)
	e := wantError(t, cliApprove(t, s, fx.memSess, st.UserCode), 400, apierr.InvalidRequest)
	if e.Details["reason"] != "expired" {
		t.Errorf("reason = %v, want expired", e.Details["reason"])
	}
	wantError(t, cliPoll(t, s, st.DeviceCode), 400, apierr.ExpiredToken)
}

// Ending a device is a change, so it needs the session's CSRF token as every session change does: a cookie alone is refused,
// and the device keeps working.
func TestDeviceRevokeNeedsCSRF(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	_, tok := approvedToken(t, s, fx.memSess)
	ids := listDeviceIDs(t, s, fx.memSess)
	if len(ids) != 1 {
		t.Fatalf("devices = %v, want one", ids)
	}
	req := jsonRequest(t, "DELETE", "/api/v1/auth/cli/devices/"+ids[0], nil)
	req.AddCookie(fx.memSess.cookie)
	req.Header.Set("Origin", s.origin)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoke without the CSRF token answered %d, want 403: %s", rec.Code, rec.Body.String())
	}
	wantStatus(t, getWith(t, s, tok, "/api/v1/folders"), 200)
}

// cliRequestGone reports whether the request of devCode is no longer stored.
func cliRequestGone(t *testing.T, s *Server, devCode string) bool {
	t.Helper()
	ctx := context.Background()
	gone := false
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.CLIRequestByDeviceHash(ctx, cliHash(s.cliKeys.deviceCode, devCode))
		gone = errors.Is(err, store.ErrNotFound)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return gone
}

// cliDeviceCount counts the member's live devices at now.
func cliDeviceCount(t *testing.T, fx *impFix, now time.Time) int {
	t.Helper()
	list, err := fx.s.store.CLIDevicesOf(context.Background(), fx.acc.ID, fx.member.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

// A request approved before a password change, a user token revoke or an account-wide token revoke cannot be claimed
// afterwards: the poll answers expired_token, the request is gone and no device is made.
func TestDevicePollAfterApprovalCutOffs(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, fx *impFix){
		"password change": func(t *testing.T, fx *impFix) {
			wantStatus(t, callSession(t, fx.s, fx.memSess, "POST", "/api/v1/me/password",
				map[string]any{"current_password": testPassword, "new_password": "a new password for the member"}), 204)
		},
		"user revoke": func(t *testing.T, fx *impFix) {
			wantStatus(t, call(t, fx.s, "POST", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.member.ID+"/tokens/revoke", fx.accKey, nil), 200)
		},
		"account revoke": func(t *testing.T, fx *impFix) {
			wantStatus(t, call(t, fx.s, "POST", "/api/v1/accounts/"+fx.acc.ID+"/tokens/revoke", fx.accKey, nil), 200)
		},
	}
	for name, cutOff := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newImpFix(t, false)
			t0 := time.Now().UTC().Truncate(time.Millisecond)
			now := t0
			fx.s.store.SetClock(func() time.Time { return now })
			st := cliStart(t, fx.s)
			wantStatus(t, cliApprove(t, fx.s, fx.memSess, st.UserCode), 200)
			now = t0.Add(time.Second)
			cutOff(t, fx)
			now = t0.Add(6 * time.Second)
			wantError(t, cliPoll(t, fx.s, st.DeviceCode), 400, apierr.Code("expired_token"))
			if !cliRequestGone(t, fx.s, st.DeviceCode) {
				t.Error("the request is still stored")
			}
			if n := cliDeviceCount(t, fx, now); n != 0 {
				t.Errorf("%d device(s) made, want none", n)
			}
		})
	}
}

// Control: a cut-off before the approval does not stop the claim.
func TestDevicePollCutOffBeforeApprovalStillClaims(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	now := t0
	fx.s.store.SetClock(func() time.Time { return now })
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.member.ID+"/tokens/revoke", fx.accKey, nil), 200)
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/accounts/"+fx.acc.ID+"/tokens/revoke", fx.accKey, nil), 200)
	now = t0.Add(time.Second)
	st := cliStart(t, fx.s)
	wantStatus(t, cliApprove(t, fx.s, fx.memSess, st.UserCode), 200)
	now = t0.Add(7 * time.Second)
	wantStatus(t, cliPoll(t, fx.s, st.DeviceCode), 200)
	if n := cliDeviceCount(t, fx, now); n != 1 {
		t.Errorf("%d device(s) made, want 1", n)
	}
}
