// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIDirValidation(t *testing.T) {
	t.Run("empty is fine", func(t *testing.T) {
		cfg := Defaults()
		cfg.CLI.Dir = ""
		if err := cfg.Validate(); err != nil {
			t.Fatalf("an empty cli.dir was refused: %v", err)
		}
	})

	t.Run("a readable directory is fine", func(t *testing.T) {
		cfg := Defaults()
		cfg.CLI.Dir = t.TempDir()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("a directory was refused: %v", err)
		}
	})

	t.Run("a missing path is refused", func(t *testing.T) {
		cfg := Defaults()
		cfg.CLI.Dir = filepath.Join(t.TempDir(), "missing")
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "cli.dir") {
			t.Fatalf("a missing cli.dir gave %v, want an error naming cli.dir", err)
		}
	})

	t.Run("a file is refused", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := Defaults()
		cfg.CLI.Dir = p
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "cli.dir") {
			t.Fatalf("a file as cli.dir gave %v, want an error naming cli.dir", err)
		}
	})

	t.Run("the environment sets it", func(t *testing.T) {
		dir := t.TempDir()
		cfg, err := Load("", env(map[string]string{"SELFCLOUD_CLI_DIR": dir}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.CLI.Dir != dir {
			t.Errorf("cli.dir = %q, want %q", cfg.CLI.Dir, dir)
		}
	})
}
