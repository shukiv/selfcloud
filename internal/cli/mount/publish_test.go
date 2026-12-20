// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// heldMount is a mount over one file whose cache writes wait at the seam until release is called.
type heldMount struct {
	f       *FS
	api     *fakeAPI
	ino     uint64
	h       Handle
	key     blockKey
	content []byte
	held    chan struct{}
	release func()
}

// newHeldMount builds a heldMount. Release also runs at cleanup, before Close, so a failed test never leaves Close
// waiting on a held write.
func newHeldMount(t *testing.T, size int64) *heldMount {
	t.Helper()
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "one.bin", Kind: "file", Size: size, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	content := pattern(file.Size)
	api.readFn = contentReader(content, etag)
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 5 * time.Second, MetaTimeout: 5 * time.Second})
	m := &heldMount{f: f, api: api, key: keyFor(file.ID, etag, 0), content: content, held: make(chan struct{}, 8)}
	gate := make(chan struct{})
	var once sync.Once
	m.release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(m.release)
	f.cache.beforeSync = func() {
		m.held <- struct{}{}
		<-gate
	}
	m.ino, m.h = openFile(t, f, "one.bin")
	return m
}

// read reads n bytes at off and checks them against the file's content.
func (m *heldMount) read(t *testing.T, off int64, n int) {
	t.Helper()
	got, errno := m.f.Read(context.Background(), m.ino, m.h, off, n)
	if errno != 0 {
		t.Fatalf("read at %d errno %v", off, errno)
	}
	if !bytes.Equal(got, m.content[off:off+int64(n)]) {
		t.Fatalf("read at %d returned other bytes (%d of %d)", off, len(got), n)
	}
}

// waitHeld waits until the cache write has reached the seam.
func (m *heldMount) waitHeld(t *testing.T) {
	t.Helper()
	select {
	case <-m.held:
	case <-time.After(pollLimit):
		t.Fatal("the cache write never started")
	}
}

// fetching reports whether the block's fetch is still in the map.
func (m *heldMount) fetching() bool {
	m.f.mu.Lock()
	defer m.f.mu.Unlock()
	_, ok := m.f.fetches[m.key]
	return ok
}

// TestReadAnswersBeforeTheCacheWrite: a reader gets the block while its cache write is held. Were the read waiting for
// the write, it would end in EIO at ReadTimeout, since the write is released only after the read returns.
func TestReadAnswersBeforeTheCacheWrite(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	m.read(t, 0, 100)
	m.waitHeld(t)
	if m.f.cache.has(m.key) {
		t.Fatal("the block is in the cache while its write is held")
	}
}

// TestReadDuringTheCacheWriteSharesTheFetch: a second reader of the block during the held write gets the same bytes
// from the finished fetch, and the server sees one range request.
func TestReadDuringTheCacheWriteSharesTheFetch(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	m.read(t, 0, 100)
	m.waitHeld(t)
	if !m.fetching() {
		t.Fatal("the fetch left the map before its cache write ended")
	}
	m.read(t, 0, 100)
	m.read(t, 4096, 200)
	if n := m.api.reads(); n != 1 {
		t.Fatalf("the server saw %d range requests, want 1", n)
	}
}

// TestCacheWriteEndsTheFetch: once the write is released the fetch leaves the map, and the next read is served from
// the cache.
func TestCacheWriteEndsTheFetch(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	m.read(t, 0, 100)
	m.waitHeld(t)
	m.release()
	waitUntil(t, "the fetch to leave the map", func() bool { return !m.fetching() })
	if !m.f.cache.has(m.key) {
		t.Fatal("the block is not in the cache after its write")
	}
	m.read(t, 1000, 300)
	if n := m.api.reads(); n != 1 {
		t.Fatalf("the server saw %d range requests, want 1", n)
	}
}

// TestFetchAfterTheWriteUsesTheCache: a reader that missed the cache just before a write ended, and then found no fetch
// in the map, starts a fetch; that fetch finds the block in the cache and asks the server for nothing.
func TestFetchAfterTheWriteUsesTheCache(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	m.read(t, 0, 100)
	m.waitHeld(t)
	m.release()
	waitUntil(t, "the fetch to leave the map", func() bool { return !m.fetching() })
	size := int64(len(m.content))
	data, err := m.f.fetchBlock(context.Background(), m.key, m.key.node, m.h.ETag, 0, size, size)
	if err != nil {
		t.Fatalf("the fetch after the write: %v", err)
	}
	if !bytes.Equal(data, m.content) {
		t.Fatalf("the fetch after the write returned other bytes (%d of %d)", len(data), size)
	}
	if n := m.api.reads(); n != 1 {
		t.Fatalf("the server saw %d range requests, want 1", n)
	}
}

// TestFailedFetchIsRetried: a failed range request is forgotten, so the next read asks the server again.
func TestFailedFetchIsRetried(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	serve := m.api.readFn
	var failed sync.Once
	m.api.mu.Lock()
	m.api.readFn = func(ctx context.Context, node, etag string, off, n int64) ([]byte, error) {
		first := false
		failed.Do(func() { first = true })
		if first {
			return nil, errors.New("the connection dropped")
		}
		return serve(ctx, node, etag, off, n)
	}
	m.api.mu.Unlock()
	if _, errno := m.f.Read(context.Background(), m.ino, m.h, 0, 100); errno != 5 {
		t.Fatalf("the failed read errno %v, want EIO", errno)
	}
	m.read(t, 0, 100)
	if n := m.api.reads(); n != 2 {
		t.Fatalf("the server saw %d range requests, want 2", n)
	}
}

// TestCloseWaitsForAHeldCacheWrite: Close does not return while a cache write is held, and returns once it is released.
func TestCloseWaitsForAHeldCacheWrite(t *testing.T) {
	m := newHeldMount(t, 1<<20)
	m.read(t, 0, 100)
	m.waitHeld(t)
	closed := make(chan struct{})
	go func() {
		m.f.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while a cache write was held")
	case <-time.After(50 * time.Millisecond):
	}
	m.release()
	select {
	case <-closed:
	case <-time.After(pollLimit):
		t.Fatal("Close did not return after the cache write was released")
	}
	if !m.f.cache.has(m.key) {
		t.Fatal("the released write did not finish into the cache")
	}
}

// TestCacheWritesAreCapped: with four cache writes held, a fetch that would start a fifth serves its reader and caches
// nothing. Reading blocks 0 and 2 fetches them and prefetches 1 and 3, so exactly four writes are held; block 5 is the
// last, so reading it prefetches nothing.
func TestCacheWritesAreCapped(t *testing.T) {
	m := newHeldMount(t, 6*blockSize)
	m.read(t, 0, 100)
	m.read(t, 2*blockSize, 100)
	for range 4 {
		m.waitHeld(t)
	}
	m.read(t, 5*blockSize, 100)
	key5 := keyFor(m.key.node, m.h.ETag, 5)
	m.f.mu.Lock()
	_, fetching := m.f.fetches[key5]
	m.f.mu.Unlock()
	if fetching {
		t.Fatal("the uncached fetch is still in the map")
	}
	if m.f.cache.has(key5) {
		t.Fatal("block 5 is in the cache although every write slot was taken")
	}
	select {
	case <-m.held:
		t.Fatal("a fifth cache write reached the seam")
	default:
	}
	if n := m.api.reads(); n != 5 {
		t.Fatalf("the server saw %d range requests, want 5", n)
	}

	m.release()
	closed := make(chan struct{})
	go func() {
		m.f.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(pollLimit):
		t.Fatal("Close did not return after the cache writes were released")
	}
	for _, b := range []int64{0, 1, 2, 3} {
		if !m.f.cache.has(keyFor(m.key.node, m.h.ETag, b)) {
			t.Fatalf("held block %d is not in the cache after its write", b)
		}
	}
}
