// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/mail"
)

func TestListCursorSealsAndBindsItsPosition(t *testing.T) {
	fx := newFixtureWithMailer(t, &mail.Recorder{})
	plain := "nod_hidden\x00Hidden name\x002026-01-01"
	tok, err := fx.s.sealListCursor("recent", "usr_owner", plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "l1_") {
		t.Fatalf("cursor prefix = %q", tok)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, "l1_"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "nod_hidden") || strings.Contains(string(raw), "Hidden name") {
		t.Fatalf("cursor exposes its position: %q", raw)
	}
	if got, err := fx.s.openListCursor("recent", "usr_owner", tok); err != nil || got != plain {
		t.Fatalf("opened cursor = %q, %v", got, err)
	}
	for _, tc := range []struct{ list, scope, token string }{
		{"starred", "usr_owner", tok}, {"recent", "usr_other", tok},
	} {
		if _, err := fx.s.openListCursor(tc.list, tc.scope, tc.token); err == nil {
			t.Errorf("opened cursor for %s/%s", tc.list, tc.scope)
		}
	}
	bad := tok[:3] + "A" + tok[4:]
	if tok[3] == 'A' {
		bad = tok[:3] + "B" + tok[4:]
	}
	if _, err := fx.s.openListCursor("recent", "usr_owner", bad); err == nil {
		t.Fatal("opened tampered cursor")
	}
}
