// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

func TestWOPISaveAsPreservesNoDownload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		flag bool
	}{{"restricted", true}, {"normal", false}} {
		t.Run(tc.name, func(t *testing.T) {
			fx, tok := saveAsFixture(t)
			if tc.flag {
				wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+fx.doc.ID, fx.key, map[string]any{"no_download": true}), 200)
			}
			out := saveAsAnswer(t, fx.wopiCall(t, "POST", nodeRoute(fx.doc.ID), tok, strings.NewReader("copy"),
				saveAsHdr("", "copy.docx", false)))
			copy := rootChildren(t, fx)[out["Name"]]
			if copy.NoDownload != tc.flag {
				t.Errorf("copy NoDownload = %v, want %v", copy.NoDownload, tc.flag)
			}
		})
	}
}

func TestDAVAuthFailedRateLimitSharesIPv6Slash64(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t)
	request := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PROPFIND", "/dav/", nil)
		req.RemoteAddr = net.JoinHostPort(ip, "4000")
		req.SetBasicAuth(fx.u.Email, "scp_wrong")
		req.Header.Set("Depth", "0")
		rec := httptest.NewRecorder()
		fx.s.Handler().ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < 30; i++ {
		ip := "2001:db8:1234:5678::1"
		if i%2 != 0 {
			ip = "2001:db8:1234:5678::2"
		}
		wantStatus(t, request(ip), http.StatusUnauthorized)
	}
	wantStatus(t, request("2001:db8:1234:5678::3"), http.StatusTooManyRequests)
}

func TestImportCredentialLiveRejectsRevokedAccountKey(t *testing.T) {
	t.Parallel()
	fx := newImportFixture(t)
	ctx := t.Context()
	key, err := fx.s.store.APIKeyByHash(ctx, auth.HashKey(fx.key))
	if err != nil {
		t.Fatal(err)
	}
	p := &auth.Principal{Kind: auth.KindAccountKey, ID: key.ID, AccountID: fx.acc.ID}
	if err := fx.s.importCredentialLive(ctx, fx.s.store, p); err != nil {
		t.Fatalf("live account key rejected: %v", err)
	}
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		return tx.RevokeAPIKey(ctx, fx.acc.ID, key.ID, store.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if err := fx.s.importCredentialLive(ctx, fx.s.store, p); err == nil || err.Error() != importCredentialGone {
		t.Fatalf("revoked account key error = %v, want %q", err, importCredentialGone)
	}
}
