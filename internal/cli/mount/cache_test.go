// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestCleanupLegacyBlockCacheAndKeepUnrelatedPaths(t *testing.T) {
	root := t.TempDir()
	node, hash := id.New("nod"), strings.Repeat("a", 32)
	oldDir := filepath.Join(root, node, hash)
	if err := os.MkdirAll(oldDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0", ".block-stale"} {
		if err := os.WriteFile(filepath.Join(oldDir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{filepath.Join(root, "unrelated"), filepath.Join(root, "spool", "keep"), filepath.Join(root, "not-a-node", hash, "0")}
	for _, path := range keep {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := cleanupLegacyBlockCache(root); got != 2 {
		t.Fatalf("removed=%d, want 2", got)
	}
	if _, err := os.Stat(filepath.Join(root, node)); !os.IsNotExist(err) {
		t.Fatalf("old empty node remains: %v", err)
	}
	for _, path := range keep {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unrelated path %q: %v", path, err)
		}
	}
}

func TestSpoolDirectoryIdentityPartKeepsLegacyFormula(t *testing.T) {
	const identity = "identity-stable"
	sum := sha256.Sum256([]byte(identity))
	want := filepath.Join("cache", "spool", hex.EncodeToString(sum[:])[:16])
	if got := spoolDirectory("cache", identity); got != want {
		t.Fatalf("spool path=%q, want %q", got, want)
	}
}

func TestNewRequiresCacheDirectoryWithoutCreatingRelativePaths(t *testing.T) {
	workingDir := t.TempDir()
	t.Chdir(workingDir)
	f, err := New(newFake(), Options{CacheOff: true, Identity: "cache-test"})
	if err == nil || err.Error() != "the mount needs a cache directory" {
		if f != nil {
			f.Close()
		}
		t.Fatalf("New error = %v, want missing cache directory", err)
	}
	entries, err := os.ReadDir(workingDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("New created paths in the working directory: %v", entries)
	}
}

// blockOf returns n bytes with a marker, so a test can tell blocks apart.
func blockOf(n int, marker byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = marker
	}
	return b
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

// TestCacheReadMarksBlockUsed: a read hit makes that block the most recently used, so the other one is the next to go.
func TestCacheReadMarksBlockUsed(t *testing.T) {
	c, err := newBlockCache(t.TempDir(), 20)
	if err != nil {
		t.Fatal(err)
	}
	node := id.New("nod")
	const etag = `"v1"`
	for b := int64(0); b < 2; b++ {
		c.add(keyFor(node, etag, b), blockOf(10, byte('a'+b)))
	}
	if _, ok, err := c.read(keyFor(node, etag, 0), 0, 10); err != nil || !ok {
		t.Fatalf("read block 0: hit=%v err=%v", ok, err)
	}
	c.add(keyFor(node, etag, 2), blockOf(10, 'c'))
	if _, ok, _ := c.read(keyFor(node, etag, 1), 0, 10); ok {
		t.Error("the untouched block was not the one evicted")
	}
	for _, b := range []int64{0, 2} {
		if _, ok, err := c.read(keyFor(node, etag, b), 0, 10); err != nil || !ok {
			t.Errorf("block %d: hit=%v err=%v, want a hit", b, ok, err)
		}
	}
}

// TestCacheForgetKeepsAFreshEntry: a read that started on an evicted entry must not delete a new entry that has since
// taken its place.
func TestCacheForgetKeepsAFreshEntry(t *testing.T) {
	c, err := newBlockCache(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	key := keyFor(id.New("nod"), `"v1"`, 0)
	c.add(key, blockOf(4, 'a'))
	c.mu.Lock()
	old := c.entries[key]
	c.mu.Unlock()

	c.add(key, blockOf(6, 'b'))
	c.forgetEntry(key, old)
	if !c.has(key) {
		t.Fatal("a stale forget deleted the fresh entry")
	}
	if c.total != 6 {
		t.Fatalf("total %d, want 6", c.total)
	}
	c.mu.Lock()
	fresh := c.entries[key]
	c.mu.Unlock()
	c.forgetEntry(key, fresh)
	if c.has(key) || c.total != 0 {
		t.Fatalf("the current entry was not forgotten: has=%v total=%d", c.has(key), c.total)
	}
}

// TestCacheRemovesLeftoverTemps: a block temp file left by an interrupted add is removed on the next open, and a real
// block in the same directory still loads.
func TestCacheRemovesLeftoverTemps(t *testing.T) {
	dir := t.TempDir()
	node := id.New("nod")
	key := keyFor(node, `"v1"`, 0)
	blockDir := filepath.Join(dir, key.node, key.hash)
	if err := os.MkdirAll(blockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(blockDir, ".block-123")
	if err := os.WriteFile(tmp, blockOf(5, 't'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockDir, "0"), blockOf(8, 'z'), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newBlockCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("the temp file is still there: %v", err)
	}
	got, ok, err := c.read(key, 0, 8)
	if err != nil || !ok || string(got) != "zzzzzzzz" {
		t.Fatalf("read real block: %q hit=%v err=%v", got, ok, err)
	}
}
