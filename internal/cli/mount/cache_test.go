// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

// blockOf returns n bytes with a marker, so a test can tell blocks apart.
func blockOf(n int, marker byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = marker
	}
	return b
}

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

// TestCacheEvictsTheLeastRecentlyUsed: a fourth block over a three-block cap removes the first one.
func TestCacheEvictsTheLeastRecentlyUsed(t *testing.T) {
	c, err := newBlockCache(t.TempDir(), 30)
	if err != nil {
		t.Fatal(err)
	}
	node := id.New("nod")
	const etag = `"v1"`
	for b := int64(0); b < 4; b++ {
		c.add(keyFor(node, etag, b), blockOf(10, byte('a'+b)))
	}
	if _, ok, _ := c.read(keyFor(node, etag, 0), 0, 10); ok {
		t.Error("the first block was not evicted")
	}
	for b := int64(1); b < 4; b++ {
		if _, ok, err := c.read(keyFor(node, etag, b), 0, 10); err != nil || !ok {
			t.Errorf("block %d: hit=%v err=%v, want a hit", b, ok, err)
		}
	}
}

// TestCacheScanServesBlocks: a new cache on the same directory finds the blocks already there.
func TestCacheScanServesBlocks(t *testing.T) {
	dir := t.TempDir()
	node := id.New("nod")
	const etag = `"v1"`
	first, err := newBlockCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	first.add(keyFor(node, etag, 0), blockOf(8, 'z'))

	second, err := newBlockCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := second.read(keyFor(node, etag, 0), 1, 3)
	if err != nil || !ok {
		t.Fatalf("read cached block: hit=%v err=%v", ok, err)
	}
	if string(got) != "zzz" {
		t.Fatalf("read %q, want zzz", got)
	}
	if _, ok, _ := second.read(keyFor(node, `"v2"`, 0), 0, 8); ok {
		t.Error("another version read the old block")
	}
}

// TestCacheLeavesForeignFilesAlone: a file that does not match the layout is not counted.
func TestCacheLeavesForeignFilesAlone(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(strings.Repeat("x", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newBlockCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if c.total != 0 {
		t.Fatalf("cache counted %d bytes of a foreign file", c.total)
	}
}
