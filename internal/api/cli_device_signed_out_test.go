// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"reflect"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// The browser routes are session routes: before sign-in, a real pending code and a made-up one must look the same and
// change nothing, and the signed-out requests must not spend the approval budget of the address they came from.
func TestDeviceBrowserRoutesBeforeSignInChangeNothing(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	st := cliStart(t, s)
	madeUp := otherCode(st.UserCode)

	for _, path := range []string{"/api/v1/auth/cli/lookup", "/api/v1/auth/cli/approve"} {
		real := cliFrom(t, s, "POST", path, "198.51.100.31", map[string]any{"user_code": st.UserCode}, nil)
		fake := cliFrom(t, s, "POST", path, "198.51.100.32", map[string]any{"user_code": madeUp}, nil)
		realErr := wantError(t, real, 401, apierr.Unauthenticated)
		fakeErr := wantError(t, fake, 401, apierr.Unauthenticated)
		if realErr.Code != fakeErr.Code || realErr.Message != fakeErr.Message || !reflect.DeepEqual(realErr.Details, fakeErr.Details) {
			t.Errorf("%s answers a real and a made-up code differently:\n  real: %s\n  fake: %s", path, real.Body, fake.Body)
		}
		if realErr.RequestID == "" || fakeErr.RequestID == "" {
			t.Errorf("%s must name the request that failed: real %q, fake %q", path, realErr.RequestID, fakeErr.RequestID)
		}
	}

	// Nothing was approved: the member can still look the request up and approve it.
	wantStatus(t, cliLookup(t, s, fx.memSess, st.UserCode), 200)
	wantStatus(t, cliApprove(t, s, fx.memSess, st.UserCode), 200)
}

func TestDeviceBrowserRoutesBeforeSignInSpendNoApprovalRate(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, false)
	s := fx.s
	st := cliStart(t, s)
	ip := "198.51.100.41"
	for _, path := range []string{"/api/v1/auth/cli/lookup", "/api/v1/auth/cli/approve"} {
		for range 10 {
			wantError(t, cliFrom(t, s, "POST", path, ip, map[string]any{"user_code": st.UserCode}, nil), 401, apierr.Unauthenticated)
		}
	}
	// The signed-in approval at the same address is the first charge, so it is allowed even past ten signed-out tries.
	wantStatus(t, cliFrom(t, s, "POST", "/api/v1/auth/cli/approve", ip, map[string]any{"user_code": st.UserCode}, &fx.memSess), 200)
}
