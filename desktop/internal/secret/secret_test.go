// SPDX-License-Identifier: AGPL-3.0-or-later
package secret

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestKeyringRoundTrip(t *testing.T) {
	keyring.MockInit()
	s := New()
	if e := s.Set("https://cloud.example", "secret-value"); e != nil {
		t.Fatal(e)
	}
	got, e := s.Get("https://cloud.example")
	if e != nil || got != "secret-value" {
		t.Fatalf("Get = %q, %v", got, e)
	}
	if e = s.Delete("https://cloud.example"); e != nil {
		t.Fatal(e)
	}
	got, e = s.Get("https://cloud.example")
	if e != nil || got != "" {
		t.Fatalf("deleted Get = %q, %v", got, e)
	}
}
func TestUnavailableKeyringKeepsOnlyMemory(t *testing.T) {
	keyring.MockInitWithError(errors.New("org.freedesktop.DBus.Error.ServiceUnknown: no keychain service"))
	s := New()
	if e := s.Set("https://cloud.example", "secret-value"); e != nil {
		t.Fatal(e)
	}
	got, e := s.Get("https://cloud.example")
	if e != nil || got != "secret-value" {
		t.Fatalf("Get = %q, %v", got, e)
	}
	if s.Available() {
		t.Fatal("unavailable keyring reported available")
	}
	if e = s.Delete("https://cloud.example"); e != nil {
		t.Fatal(e)
	}
	got, e = s.Get("https://cloud.example")
	if e != nil || got != "" {
		t.Fatalf("deleted in-memory Get = %q, %v", got, e)
	}
}

func TestLockedKeyringErrorsAreReturnedAndDoNotFlipAvailability(t *testing.T) {
	keyring.MockInitWithError(errors.New("locked"))
	s := New()
	if _, err := s.Get("https://cloud.example"); err == nil {
		t.Fatal("Get swallowed a keychain error")
	}
	if s.Set("https://cloud.example", "token") == nil {
		t.Fatal("Set swallowed a keychain error")
	}
	if !s.Available() {
		t.Fatal("ordinary keychain errors marked the service unavailable")
	}
}

func TestNormalizeServerOrigin(t *testing.T) {
	got, e := NormalizeServerOrigin("HTTPS://Cloud.Example:443/files/")
	if e != nil {
		t.Fatal(e)
	}
	if got != "https://cloud.example" {
		t.Fatalf("origin %q", got)
	}
}
