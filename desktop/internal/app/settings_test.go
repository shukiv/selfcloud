// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"path/filepath"
	"testing"

	"github.com/shukiv/selfcloud/desktop/internal/config"
)

func TestUpdateCheckSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.json")
	s := NewSettings(path)
	if !s.UpdateCheck() {
		t.Fatal("an unset setting must mean on")
	}
	if err := s.SetUpdateCheck(false); err != nil {
		t.Fatal(err)
	}
	if s.UpdateCheck() {
		t.Error("UpdateCheck() = true after SetUpdateCheck(false)")
	}
	f, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.UpdateCheck == nil || *f.UpdateCheck {
		t.Errorf("saved UpdateCheck = %v, want false", f.UpdateCheck)
	}
	if err := s.SetUpdateCheck(true); err != nil {
		t.Fatal(err)
	}
	if !s.UpdateCheck() {
		t.Error("UpdateCheck() = false after SetUpdateCheck(true)")
	}
}

func TestVersionBinding(t *testing.T) {
	s := NewSettings(filepath.Join(t.TempDir(), "desktop.json"))
	if s.Version() != Version {
		t.Errorf("Version() = %q, want %q", s.Version(), Version)
	}
}
