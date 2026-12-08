// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
)

func TestAddGeneratesIDAndUpdateCanKeepOccupiedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path behavior is Unix-specific")
	}
	path := filepath.Join(t.TempDir(), "desktop.json")
	service := NewMounts(path, engine.Unavailable{}, nil, nil, nil)
	target := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "existing-file"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	mount := config.Mount{ID: "caller-supplied", What: "drive", Name: "files", Path: target, AutoMount: true, CacheGiB: 10}
	if err := service.Add(mount); err == nil {
		t.Fatal("Add accepted non-empty new mount path")
	}
	if err := os.Remove(filepath.Join(target, "existing-file")); err != nil {
		t.Fatal(err)
	}
	if err := service.Add(mount); err != nil {
		t.Fatal(err)
	}
	added := service.List()[0]
	if added.ID == mount.ID || len(added.ID) != 12 {
		t.Fatalf("Add did not replace caller ID: %q", added.ID)
	}
	if err := os.WriteFile(filepath.Join(target, "existing-file"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	added.Name = "updated"
	if err := service.Update(added); err != nil {
		t.Fatalf("Update rejected its own occupied path: %v", err)
	}
}

func TestDefaultConfigPathReturnsLookupError(t *testing.T) {
	original := defaultConfigPath
	defaultConfigPath = func() (string, error) { return "", errors.New("config directory unavailable") }
	defer func() { defaultConfigPath = original }()
	if path, err := DefaultConfigPath(); err == nil || path != "" {
		t.Fatalf("DefaultConfigPath = %q, %v", path, err)
	}
}
