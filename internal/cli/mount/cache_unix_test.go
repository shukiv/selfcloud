// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package mount

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestCacheModes: the cache directory is 0700, a block file is 0600, and an existing 0755 directory is made 0700.
func TestCacheModes(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)

	dir := filepath.Join(t.TempDir(), "cache")
	c, err := newBlockCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("cache directory mode %o, want 700", got)
	}
	key := keyFor(id.New("nod"), `"v1"`, 0)
	c.add(key, blockOf(4, 'a'))
	info, err = os.Stat(c.path(key))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("block file mode %o, want 600", got)
	}

	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := newBlockCache(open, 1<<20); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(open)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("existing cache directory mode %o, want 700", got)
	}
}
