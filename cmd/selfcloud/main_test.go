// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/store"
)

func runCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	if len(args) > 0 && args[0] == "admin" {
		seedAdminStore(t)
	}
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// migratedDB holds a database with every migration applied, made once per test binary: running the migrations for
// each test's own database took nearly half of this package's CPU time. store's own tests cover the migrations.
var (
	migratedOnce sync.Once
	migratedDB   []byte
	migratedErr  error
)

// seedMigratedDB writes a copy of migratedDB to path, for store.Open to find up to date.
func seedMigratedDB(t testing.TB, path string) {
	t.Helper()
	migratedOnce.Do(func() {
		dir, err := os.MkdirTemp("", "selfcloud-migrated")
		if err != nil {
			migratedErr = err
			return
		}
		defer os.RemoveAll(dir)
		p := filepath.Join(dir, "selfcloud.db")
		st, err := store.Open(context.Background(), store.Options{Path: p})
		if err != nil {
			migratedErr = err
			return
		}
		if err := st.Close(); err != nil {
			migratedErr = err
			return
		}
		migratedDB, migratedErr = os.ReadFile(p)
	})
	if migratedErr != nil {
		t.Fatal(migratedErr)
	}
	if err := os.WriteFile(path, migratedDB, 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedAdminStore seeds the database an admin command is about to open, when the test has set SELFCLOUD_DATA_DIR to a
// directory that has none yet. Anything else is left for the command to meet as it is.
func seedAdminStore(t *testing.T) {
	t.Helper()
	if _, set := os.LookupEnv("SELFCLOUD_DATA_DIR"); !set {
		return
	}
	cfg, err := config.Load("", os.LookupEnv)
	if err != nil {
		return
	}
	if fi, err := os.Stat(cfg.DataDir); err != nil || !fi.IsDir() {
		return
	}
	if _, err := os.Stat(cfg.Store.Path); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	seedMigratedDB(t, cfg.Store.Path)
}

func TestVersionAndUnknown(t *testing.T) {
	if code, out, _ := runCmd(t, "version"); code != 0 || strings.TrimSpace(out) == "" {
		t.Errorf("version = %d %q", code, out)
	}
	if code, out, _ := runCmd(t, "version", "--json"); code != 0 || strings.TrimSpace(out) == "" {
		t.Errorf("version --json = %d %q", code, out)
	}
	if code, out, _ := runCmd(t, "version", "ls", "-h"); code != 0 ||
		!strings.Contains(out, "usage: selfcloud version ls") {
		t.Errorf("version ls -h = %d %q", code, out)
	}
	if code, out, _ := runCmd(t, "version", "ls"); code != 2 || out != "" {
		t.Errorf("version ls without a file = %d %q", code, out)
	}
	if code, _, _ := runCmd(t, "frobnicate"); code != 2 {
		t.Errorf("unknown command exit = %d", code)
	}
	if code, _, _ := runCmd(t, "admin", "frobnicate"); code != 2 {
		t.Errorf("unknown admin command exit = %d", code)
	}
}

// TestAdminOnAFreshDataDirMigrates runs an admin command the way a new installation does: no data directory yet, so
// no database. It calls run directly, past runCmd's seeded copy, so the command itself creates the directory and the
// database and applies every migration.
func TestAdminOnAFreshDataDirMigrates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	t.Setenv("SELFCLOUD_DATA_DIR", dir)
	var out, errOut bytes.Buffer
	if code := run([]string{"admin", "create-key", "-name", "ops"}, &out, &errOut); code != 0 ||
		!auth.ValidKeyFormat(auth.AdminKeyPrefix, strings.TrimSpace(out.String())) {
		t.Fatalf("create-key on a fresh data directory = %d %q %q", code, out.String(), errOut.String())
	}
	path := filepath.Join(dir, "selfcloud.db")
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: %v, %v; want mode %v", p, fi, err, want)
		}
	}
	ctx := context.Background()
	cs, err := store.OpenCheck(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	got, err := cs.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, err := store.LatestSchemaVersion()
	if err != nil || got != want {
		t.Fatalf("schema version after the first admin command = %d, want %d (%v)", got, want, err)
	}
}

func TestAdminCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SELFCLOUD_DATA_DIR", dir)

	code, out, errOut := runCmd(t, "admin", "create-key", "-name", "ops")
	secret := strings.TrimSpace(out)
	if code != 0 || !auth.ValidKeyFormat(auth.AdminKeyPrefix, secret) {
		t.Fatalf("create-key = %d %q %q", code, out, errOut)
	}

	code, out, _ = runCmd(t, "admin", "list-keys")
	if code != 0 || !strings.Contains(out, "ops") || !strings.Contains(out, "active") {
		t.Fatalf("list-keys = %d\n%s", code, out)
	}
	keyID := strings.Fields(strings.Split(out, "\n")[1])[0]

	if code, out, errOut = runCmd(t, "admin", "revoke-key", keyID); code != 0 {
		t.Fatalf("revoke-key = %d %q %q", code, out, errOut)
	}
	if _, out, _ = runCmd(t, "admin", "list-keys"); !strings.Contains(out, "revoked") {
		t.Errorf("after revoke:\n%s", out)
	}
	if code, _, _ = runCmd(t, "admin", "revoke-key", "key_nope"); code != 1 {
		t.Errorf("revoking an unknown key exit = %d", code)
	}
	if code, _, _ = runCmd(t, "admin", "revoke-key"); code != 2 {
		t.Errorf("revoke-key without an ID exit = %d", code)
	}

	code, out, errOut = runCmd(t, "admin", "create-account", "-name", "Example", "-external-id", "ext-1", "-quota", "10GiB")
	if code != 0 || !strings.Contains(out, "account_id=acc_") || !strings.Contains(out, "account_key="+auth.AccountKeyPrefix) {
		t.Fatalf("create-account = %d %q %q", code, out, errOut)
	}
	if code, _, _ = runCmd(t, "admin", "create-account", "-name", "Again", "-external-id", "ext-1"); code != 1 {
		t.Errorf("duplicate external ID exit = %d", code)
	}
}

func TestBootstrapAdminKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.DiscardHandler)

	_, out, _ := runCmd(t, "admin", "generate-key")
	file := filepath.Join(dir, "admin.key")
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := bootstrapAdminKey(ctx, st, file, log); err != nil {
			t.Fatal(err)
		}
	}
	keys, _ := st.APIKeys(ctx, "")
	if len(keys) != 1 {
		t.Errorf("admin keys after two bootstraps = %d, want 1", len(keys))
	}

	bad := filepath.Join(dir, "bad.key")
	os.WriteFile(bad, []byte("not a key"), 0o600)
	if err := bootstrapAdminKey(ctx, st, bad, log); err == nil {
		t.Error("a malformed key file was accepted")
	}
}
