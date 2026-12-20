// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// blockKey names one cached block: a node's version and the block's number.
type blockKey struct {
	node  string
	hash  string
	block int64
}

// cacheEntry is one block file. seq orders the uses, so the least recently used block goes first.
type cacheEntry struct {
	path string
	size int64
	seq  uint64
}

// blockCache is the on-disk block cache and its in-memory LRU index. A block is a plain copy of a file's content.
type blockCache struct {
	dir      string
	max      int64
	disabled bool

	mu      sync.Mutex
	entries map[blockKey]*cacheEntry
	total   int64
	nextSeq uint64

	// beforeSync, when set, runs before a block file is synced. Tests set it to hold a cache write; it is nil otherwise.
	beforeSync func()
}

func disabledBlockCache() *blockCache { return &blockCache{disabled: true} }

// newBlockCache prepares the cache directory and seeds the index from it.
func newBlockCache(dir string, max int64) (*blockCache, error) {
	if dir == "" {
		return nil, errors.New("the mount needs a cache directory")
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create the cache directory: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("read the cache directory: %w", err)
	case !info.IsDir():
		return nil, errors.New("the cache path is not a directory")
	}
	info, err = os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("read the cache directory: %w", err)
	}
	if err := checkCacheOwner(info); err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("make the cache directory private: %w", err)
		}
	}
	c := &blockCache{dir: dir, max: max, entries: map[blockKey]*cacheEntry{}}
	c.scan()
	return c, nil
}

// keyFor names the block a node version holds.
func keyFor(nodeID, etag string, block int64) blockKey {
	sum := sha256.Sum256([]byte(etag))
	return blockKey{node: nodeID, hash: hex.EncodeToString(sum[:])[:32], block: block}
}

func (c *blockCache) path(key blockKey) string {
	return filepath.Join(c.dir, key.node, key.hash, strconv.FormatInt(key.block, 10))
}

// read serves bytes from a cached block, or reports a miss. Only the bytes asked are read.
func (c *blockCache) read(key blockKey, off, n int) ([]byte, bool, error) {
	if c.disabled {
		return nil, false, nil
	}
	c.mu.Lock()
	e := c.entries[key]
	if e == nil {
		c.mu.Unlock()
		return nil, false, nil
	}
	c.nextSeq++
	e.seq = c.nextSeq
	path, size := e.path, e.size
	c.mu.Unlock()

	if off < 0 || int64(off)+int64(n) > size {
		return nil, false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.forgetEntry(key, e)
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, int64(off)); err != nil {
		if errors.Is(err, io.EOF) {
			c.forgetEntry(key, e)
			return nil, false, nil
		}
		return nil, false, err
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return buf, true, nil
}

// add writes a block and keeps the cache within its limit, removing the least recently used blocks first.
func (c *blockCache) add(key blockKey, data []byte) {
	if c.disabled || c.max <= 0 {
		return
	}
	path := c.path(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".block-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	written := false
	defer func() {
		if !written {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return
	}
	if c.beforeSync != nil {
		c.beforeSync()
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		return
	}
	written = true
	now := time.Now()
	_ = os.Chtimes(path, now, now)

	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.entries[key]; old != nil {
		c.total -= old.size
	}
	c.nextSeq++
	c.entries[key] = &cacheEntry{path: path, size: int64(len(data)), seq: c.nextSeq}
	c.total += int64(len(data))
	c.evictLocked()
}

// has reports whether a block is in the cache.
func (c *blockCache) has(key blockKey) bool {
	if c.disabled {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[key] != nil
}

// cleanupLegacyBlockCache removes only files recognized by the former top-level cache scan.
func cleanupLegacyBlockCache(root string) int {
	nodes, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	removed := 0
	for _, node := range nodes {
		if !node.IsDir() || !id.Valid("nod", node.Name()) {
			continue
		}
		nodePath := filepath.Join(root, node.Name())
		hashes, err := os.ReadDir(nodePath)
		if err != nil {
			continue
		}
		for _, hash := range hashes {
			if !hash.IsDir() || !isCacheHash(hash.Name()) {
				continue
			}
			hashPath := filepath.Join(nodePath, hash.Name())
			files, err := os.ReadDir(hashPath)
			if err != nil {
				continue
			}
			for _, file := range files {
				if !file.Type().IsRegular() {
					continue
				}
				name := file.Name()
				block, parseErr := strconv.ParseInt(name, 10, 64)
				numeric := parseErr == nil && block >= 0 && strconv.FormatInt(block, 10) == name
				if strings.HasPrefix(name, ".block-") || numeric {
					if os.Remove(filepath.Join(hashPath, name)) == nil {
						removed++
					}
				}
			}
			_ = os.Remove(hashPath)
		}
		_ = os.Remove(nodePath)
	}
	return removed
}

// forgetEntry drops an index entry whose file has gone, but only when the entry is still the one the read started
// with: another reader may have re-added the key while this one was opening the old file.
func (c *blockCache) forgetEntry(key blockKey, e *cacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == e {
		delete(c.entries, key)
		c.total -= e.size
	}
}

// evictLocked removes the least recently used blocks until the cache fits its limit.
func (c *blockCache) evictLocked() {
	for c.total > c.max {
		var victim blockKey
		var seq uint64
		found := false
		for key, e := range c.entries {
			if !found || e.seq < seq {
				victim, seq, found = key, e.seq, true
			}
		}
		if !found {
			return
		}
		e := c.entries[victim]
		_ = os.Remove(e.path)
		delete(c.entries, victim)
		c.total -= e.size
	}
}

// scan seeds the index from the cache directory. Files that do not match the layout are left alone and not counted.
func (c *blockCache) scan() {
	nodes, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type found struct {
		key  blockKey
		path string
		size int64
		when time.Time
	}
	var files []found
	for _, nodeDir := range nodes {
		if !nodeDir.IsDir() || !id.Valid("nod", nodeDir.Name()) {
			continue
		}
		hashes, err := os.ReadDir(filepath.Join(c.dir, nodeDir.Name()))
		if err != nil {
			continue
		}
		for _, hashDir := range hashes {
			if !hashDir.IsDir() || !isCacheHash(hashDir.Name()) {
				continue
			}
			blocks, err := os.ReadDir(filepath.Join(c.dir, nodeDir.Name(), hashDir.Name()))
			if err != nil {
				continue
			}
			for _, file := range blocks {
				if !file.Type().IsRegular() {
					continue
				}
				if strings.HasPrefix(file.Name(), ".block-") {
					// A block being written when the last mount stopped: its rename never happened.
					_ = os.Remove(filepath.Join(c.dir, nodeDir.Name(), hashDir.Name(), file.Name()))
					continue
				}
				b, err := strconv.ParseInt(file.Name(), 10, 64)
				if err != nil || b < 0 || strconv.FormatInt(b, 10) != file.Name() {
					continue
				}
				info, err := file.Info()
				if err != nil {
					continue
				}
				files = append(files, found{
					key:  blockKey{node: nodeDir.Name(), hash: hashDir.Name(), block: b},
					path: filepath.Join(c.dir, nodeDir.Name(), hashDir.Name(), file.Name()),
					size: info.Size(),
					when: info.ModTime(),
				})
			}
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].when.Equal(files[j].when) {
			return files[i].path < files[j].path
		}
		return files[i].when.Before(files[j].when)
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range files {
		c.nextSeq++
		c.entries[f.key] = &cacheEntry{path: f.path, size: f.size, seq: c.nextSeq}
		c.total += f.size
	}
	c.evictLocked()
}

// isCacheHash reports whether name is the first 32 hex characters of a block's version hash.
func isCacheHash(name string) bool {
	if len(name) != 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}
