// SPDX-License-Identifier: AGPL-3.0-or-later
package signin

import (
	"context"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/client"
)

func TestBeginAndWaitLibrary(t *testing.T) {
	isolate(t)
	srv := newFake(t, &script{polls: []string{"authorization_pending", "slow_down", ""}})
	cl, e := client.New(client.Options{BaseURL: srv.URL})
	if e != nil {
		t.Fatal(e)
	}
	st, e := Begin(context.Background(), cl, "Selfcloud desktop on linux")
	if e != nil {
		t.Fatal(e)
	}
	if st.UserCode != "BCDF-GHJK" || st.VerificationURL != "http://127.0.0.1/cli-approve" || st.DeviceCode == "" {
		t.Fatalf("Started = %+v", st)
	}
	token, expires, e := Wait(context.Background(), cl, st)
	if e != nil {
		t.Fatal(e)
	}
	if token != testToken || expires.IsZero() {
		t.Fatalf("Wait = token %q expiry %v", token, expires)
	}
	if strings.Contains(st.UserCode, token) || strings.Contains(st.VerificationURL, token) {
		t.Fatal("token crossed into started response")
	}
}
