// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/internal/id"
)

func TestAddReturnsFieldErrorForBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.json")
	service := NewMounts(path, engine.Unavailable{}, nil, nil, nil)
	mount := config.Mount{What: "drive", Name: "files", CacheGiB: 0}
	if runtime.GOOS == "windows" {
		mount.Letter = "R:"
	} else {
		mount.What = "folder"
		mount.FolderID = id.New("fld")
		mount.Path = filepath.Join(t.TempDir(), "mount")
	}
	err := service.Add(mount)
	if err == nil {
		t.Fatal("Add accepted invalid cache size")
	}
	var fieldErr *config.FieldError
	if !errors.As(err, &fieldErr) || fieldErr.Field != "cache_gib" {
		t.Fatalf("Add error %v does not unwrap to a cache_gib FieldError", err)
	}
	bindingError, err := json.Marshal(&err)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Field   string `json:"field"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(bindingError, &payload); err != nil {
		t.Fatalf("decode binding error %s: %v", bindingError, err)
	}
	if payload.Field != "cache_gib" {
		t.Errorf("binding field = %q, want cache_gib", payload.Field)
	}
	if payload.Message != "mount 1: cache size must be 1..1024 GiB" {
		t.Errorf("binding message = %q", payload.Message)
	}
}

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
