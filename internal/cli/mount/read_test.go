// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// pattern is deterministic content a range read can be checked against.
func pattern(n int64) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

// contentReader serves ranges of content, and reports a version other than want as changed.
func contentReader(content []byte, want string) func(context.Context, string, string, int64, int64) ([]byte, error) {
	return func(ctx context.Context, nodeID, etag string, off, n int64) ([]byte, error) {
		if etag != want {
			return nil, ErrChanged
		}
		if off < 0 || off+n > int64(len(content)) {
			return nil, errors.New("a range outside the file")
		}
		return append([]byte(nil), content[off:off+n]...), nil
	}
}

// openFile reads the root and pins a file's version and size.
func openFile(t *testing.T, f *FS, name string) (uint64, Handle) {
	t.Helper()
	entry, ok := rootEntries(t, f, inoRoot)[name]
	if !ok {
		t.Fatalf("%s is not in the listing", name)
	}
	h, errno := f.Open(context.Background(), entry.Attr.Ino)
	if errno != 0 {
		t.Fatalf("Open(%s) errno %v", name, errno)
	}
	return entry.Attr.Ino, h
}

// TestReadWholeFileAndCache: a 9 MiB file reads whole, across the block boundary in pieces, from the cache the second
// time, and past its end as nothing.
func TestReadWholeFileAndCache(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	size := int64(9 << 20)
	content := pattern(size)
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: size, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(content, etag)

	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, pinned := openFile(t, f, "big.bin")
	got, errno := f.Read(context.Background(), ino, pinned, 0, int(size))
	if errno != 0 || !bytes.Equal(got, content) {
		t.Fatalf("whole read: %d bytes, errno %v", len(got), errno)
	}
	if n := api.reads(); n != 3 {
		t.Fatalf("whole read made %d range calls, want 3", n)
	}
	got, errno = f.Read(context.Background(), ino, pinned, 0, int(size))
	if errno != 0 || !bytes.Equal(got, content) {
		t.Fatalf("cached read: %d bytes, errno %v", len(got), errno)
	}
	if n := api.reads(); n != 3 {
		t.Fatalf("the cached read made %d more calls", n-3)
	}

	off := int64(blockSize) - 10
	got, errno = f.Read(context.Background(), ino, pinned, off, 20)
	if errno != 0 || !bytes.Equal(got, content[off:off+20]) {
		t.Fatalf("boundary read: %d bytes, errno %v", len(got), errno)
	}
	got, errno = f.Read(context.Background(), ino, pinned, size, 10)
	if errno != 0 || len(got) != 0 {
		t.Fatalf("read past the end: %d bytes, errno %v", len(got), errno)
	}
}

func TestReadHandleContinuesAfterPendingFileCommit(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: -1, MetaTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	defer f.Close()
	attr, writeHandle, errno := f.Create(context.Background(), parent, "pending.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	want := []byte("committed pending bytes")
	if _, errno = f.Write(writeHandle, 0, want); errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.Open(context.Background(), attr.Ino)
	if errno != 0 {
		t.Fatal(errno)
	}
	first, errno := f.Read(context.Background(), attr.Ino, h, 0, 4)
	if errno != 0 || !bytes.Equal(first, want[:4]) {
		t.Fatalf("initial spool read = %q, %v", first, errno)
	}
	api.readFn = contentReader(want, `"v1"`)
	if errno = f.Release(writeHandle); errno != 0 {
		t.Fatal(errno)
	}
	waitNoPending(t, f)
	waitGone(t, h.Spool)
	rest, errno := f.Read(context.Background(), attr.Ino, h, 4, len(want)-4)
	if errno != 0 || !bytes.Equal(rest, want[4:]) {
		f.mu.Lock()
		committed, found := f.committed[h.Spool]
		rec := f.recs[attr.Ino]
		f.mu.Unlock()
		t.Fatalf("read after commit = %q, %v (handle=%+v committed=%+v found=%v rec=%+v)", rest, errno, h, committed, found, rec)
	}
}

func TestReadHandleAfterDiscardedSpoolReturnsEIO(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: blockSpoolUploadUntilClose, MetaTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	defer f.Close()
	attr, writeHandle, errno := f.Create(context.Background(), parent, "pending.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(writeHandle, 0, []byte("pending")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(writeHandle); errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.Open(context.Background(), attr.Ino)
	if errno != 0 {
		t.Fatal(errno)
	}
	f.discardSpool(context.Background(), attr.Ino)
	if _, errno = f.Read(context.Background(), attr.Ino, h, 0, 7); errno != syscall.EIO {
		t.Fatalf("read after discard errno = %v, want EIO", errno)
	}
}

func TestReadHandleUsesCurrentSpoolAfterAnotherWrite(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, Sleep: blockSpoolUploadUntilClose, MetaTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	defer f.Close()
	attr, writeHandle, errno := f.Create(context.Background(), parent, "pending.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = f.Write(writeHandle, 0, []byte("first version")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(writeHandle); errno != 0 {
		t.Fatal(errno)
	}
	h, errno := f.Open(context.Background(), attr.Ino)
	if errno != 0 {
		t.Fatal(errno)
	}
	f.mu.Lock()
	spool := f.spools[attr.Ino]
	generation := spool.generation
	f.mu.Unlock()
	f.finishSpoolWithETag(spool, 0, id.New("nod"), `"v1"`, generation)
	newHandle, errno := f.OpenWrite(context.Background(), attr.Ino, true)
	if errno != 0 {
		t.Fatal(errno)
	}
	newBytes := []byte("second version")
	if _, errno = f.Write(newHandle, 0, newBytes); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(newHandle); errno != 0 {
		t.Fatal(errno)
	}
	got, errno := f.Read(context.Background(), attr.Ino, h, 0, len(newBytes))
	if errno != 0 || !bytes.Equal(got, newBytes) {
		t.Fatalf("old handle read = %q, %v", got, errno)
	}
}

// TestReadAhead: reading block 0 starts block 1 in the background.
func TestReadAhead(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	size := int64(9 << 20)
	content := pattern(size)
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: size, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	base := contentReader(content, etag)
	var mu sync.Mutex
	var offsets []int64
	api.readFn = func(ctx context.Context, nodeID, etag string, off, n int64) ([]byte, error) {
		mu.Lock()
		offsets = append(offsets, off)
		mu.Unlock()
		return base(ctx, nodeID, etag, off, n)
	}
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, h := openFile(t, f, "big.bin")

	if _, errno := f.Read(context.Background(), ino, h, 0, 100); errno != 0 {
		t.Fatal(errno)
	}
	waitUntil(t, "the read-ahead of block 1", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, off := range offsets {
			if off == blockSize {
				return true
			}
		}
		return false
	})
}

// TestReadsShareFetchesConcurrently: two readers of one block that wait at the same time share one fetch.
func TestReadsShareFetchesConcurrently(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "one.bin", Kind: "file", Size: 1 << 20, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		once.Do(func() { close(started) })
		<-release
		return make([]byte, n), nil
	}
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, h := openFile(t, f, "one.bin")

	var ready sync.WaitGroup
	ready.Add(2)
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ready.Done()
			data, errno := f.Read(context.Background(), ino, h, 0, 100)
			if errno == 0 && len(data) != 100 {
				errno = 5
			}
			results <- int(errno)
		}()
	}
	ready.Wait()
	<-started
	// The fetch is blocked, so neither reader may return yet: both are waiting on it.
	time.Sleep(20 * time.Millisecond)
	select {
	case errno := <-results:
		t.Fatalf("a reader returned (%d) before the fetch finished", errno)
	default:
	}
	close(release)
	for i := 0; i < 2; i++ {
		if errno := <-results; errno != 0 {
			t.Fatalf("a reader returned errno %d", errno)
		}
	}
	if n := api.reads(); n != 1 {
		t.Fatalf("the shared fetch made %d range calls, want 1", n)
	}
}

// TestSlowFetchLandsInCache: a reader that times out gets EIO, but the fetch finishes into the cache and the next read
// needs no new range.
func TestSlowFetchLandsInCache(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "slow.bin", Kind: "file", Size: 1 << 20, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	release := make(chan struct{})
	var calls sync.Once
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		first := false
		calls.Do(func() { first = true })
		if first {
			<-release
		}
		return make([]byte, n), nil
	}
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 50 * time.Millisecond})
	ino, pinned := openFile(t, f, "slow.bin")
	if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 5 {
		t.Fatalf("the slow read errno %v, want EIO", errno)
	}
	close(release)
	waitUntil(t, "the fetch to land in the cache", func() bool {
		return f.cache.has(keyFor(file.ID, etag, 0))
	})
	data, errno := f.Read(context.Background(), ino, pinned, 0, 10)
	if errno != 0 || len(data) != 10 {
		t.Fatalf("the retried read: %d bytes, errno %v", len(data), errno)
	}
	if n := api.reads(); n != 1 {
		t.Fatalf("the retried read made %d range calls, want 1", n)
	}
}

// TestChangedReadDropsListing: a changed version is EIO, and the parent listing is read again next time.
func TestChangedReadDropsListing(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := Node{ID: id.New("nod"), Name: "a.txt", Kind: "file", Size: 10, ETag: `"v1"`,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = func(context.Context, string, string, int64, int64) ([]byte, error) {
		return nil, ErrChanged
	}
	f := testFS(t, api, Options{Folder: folder.ID})
	ino, pinned := openFile(t, f, "a.txt")
	if _, errno := f.Read(context.Background(), ino, pinned, 0, 4); errno != 5 {
		t.Fatalf("errno %v, want EIO", errno)
	}
	key := dirKey{space: folder.ID, parent: folder.ID}
	waitUntil(t, "the parent listing to be dropped", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.dirs[key]
		return !ok
	})
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != 2 {
		t.Fatalf("Children called %d times, want 2", got)
	}
}

// TestEmptyFileAndEmptyEtag: a size-0 file never reads, and a file with no content version cannot be opened.
func TestEmptyFileAndEmptyEtag(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	empty := Node{ID: id.New("nod"), Name: "empty.bin", Kind: "file", Size: 0, ETag: `"v1"`,
		ParentID: folder.RootNodeID}
	noVersion := Node{ID: id.New("nod"), Name: "stale.bin", Kind: "file", Size: 4, ETag: "",
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{empty, noVersion}
	api.readFn = func(context.Context, string, string, int64, int64) ([]byte, error) {
		t.Error("a read went to the server")
		return nil, errors.New("unexpected read")
	}
	var noted lockedBuffer
	f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})

	ino, pinned := openFile(t, f, "empty.bin")
	if data, errno := f.Read(context.Background(), ino, pinned, 0, 100); errno != 0 || len(data) != 0 {
		t.Fatalf("empty file: %d bytes, errno %v", len(data), errno)
	}

	bad, _ := rootEntries(t, f, inoRoot)["stale.bin"]
	if _, errno := f.Open(context.Background(), bad.Attr.Ino); errno != 5 {
		t.Fatalf("Open of a file with no version errno %v, want EIO", errno)
	}
	if _, errno := f.Open(context.Background(), bad.Attr.Ino); errno != 5 {
		t.Fatalf("second Open errno %v, want EIO", errno)
	}
	if got := countNotes(notesOf(&noted), "has no content version"); got != 1 {
		t.Fatalf("the note was written %d times, want 1", got)
	}
}

// TestNewFSReusesTheCache: a fresh mount on the same cache directory serves a block without the server; another version
// misses.
func TestNewFSReusesTheCache(t *testing.T) {
	dir := t.TempDir()
	folder := personalFolder()
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "a.bin", Kind: "file", Size: 1 << 20, ETag: etag,
		ParentID: folder.RootNodeID}
	content := pattern(file.Size)

	firstAPI := newFake()
	firstAPI.folders = []Folder{folder}
	firstAPI.children[folder.ID] = []Node{file}
	firstAPI.readFn = contentReader(content, etag)
	first := testFS(t, firstAPI, Options{Folder: folder.ID, CacheDir: dir, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, pinned := openFile(t, first, "a.bin")
	if _, errno := first.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
		t.Fatal(errno)
	}
	first.Close()

	secondAPI := newFake()
	secondAPI.folders = []Folder{folder}
	secondAPI.children[folder.ID] = []Node{file}
	secondAPI.readFn = contentReader(content, etag)
	second := testFS(t, secondAPI, Options{Folder: folder.ID, CacheDir: dir, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, pinned = openFile(t, second, "a.bin")
	if data, errno := second.Read(context.Background(), ino, pinned, 0, 10); errno != 0 || len(data) != 10 {
		t.Fatalf("cached read: %d bytes, errno %v", len(data), errno)
	}
	if n := secondAPI.reads(); n != 0 {
		t.Fatalf("the cached block made %d range calls", n)
	}
	second.Close()

	const other = `"v2"`
	thirdAPI := newFake()
	thirdAPI.folders = []Folder{folder}
	otherFile := file
	otherFile.ETag = other
	thirdAPI.children[folder.ID] = []Node{otherFile}
	thirdAPI.readFn = contentReader(content, other)
	third := testFS(t, thirdAPI, Options{Folder: folder.ID, CacheDir: dir, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, pinned = openFile(t, third, "a.bin")
	if _, errno := third.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
		t.Fatal(errno)
	}
	if n := thirdAPI.reads(); n != 1 {
		t.Fatalf("the other version made %d range calls, want 1", n)
	}
}

func TestBlockCacheIsScopedToIdentity(t *testing.T) {
	dir := t.TempDir()
	folder := personalFolder()
	file := Node{ID: id.New("nod"), Name: "a.bin", Kind: "file", Size: 1 << 20, ETag: `"v1"`, ParentID: folder.RootNodeID}
	content := pattern(file.Size)
	read := func(identity string) (*FS, *fakeAPI) {
		api := newFake()
		api.folders = []Folder{folder}
		api.children[folder.ID] = []Node{file}
		api.readFn = contentReader(content, file.ETag)
		f := testFS(t, api, Options{Folder: folder.ID, CacheDir: dir, Identity: identity, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
		ino, pinned := openFile(t, f, "a.bin")
		if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
			t.Fatal(errno)
		}
		return f, api
	}
	a, apiA := read("account-A")
	if apiA.reads() != 1 {
		t.Fatalf("A reads=%d, want 1", apiA.reads())
	}
	a.Close()
	b, apiB := read("account-B")
	if apiB.reads() != 1 {
		t.Fatalf("B reads=%d, want 1", apiB.reads())
	}
	b.Close()
	a2, apiA2 := read("account-A")
	if apiA2.reads() != 0 {
		t.Fatalf("second A reads=%d, want 0", apiA2.reads())
	}
	a2.Close()
}

func TestCacheOffFetchesEveryRead(t *testing.T) {
	dir := t.TempDir()
	folder := personalFolder()
	file := Node{ID: id.New("nod"), Name: "a.bin", Kind: "file", Size: 1 << 20, ETag: `"v1"`, ParentID: folder.RootNodeID}
	api := newFake()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(pattern(file.Size), file.ETag)
	f := testFS(t, api, Options{Folder: folder.ID, CacheDir: dir, Identity: "off-account", CacheOff: true,
		ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, pinned := openFile(t, f, "a.bin")
	for range 2 {
		if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
			t.Fatal(errno)
		}
	}
	if n := api.reads(); n != 2 {
		t.Fatalf("range calls=%d, want 2", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "blocks")); !os.IsNotExist(err) {
		t.Fatalf("blocks path exists or stat failed: %v", err)
	}
	f.Close()
}

func TestMissingIdentityDisablesBlockCache(t *testing.T) {
	dir := t.TempDir()
	folder := personalFolder()
	file := Node{ID: id.New("nod"), Name: "a.bin", Kind: "file", Size: 1 << 20, ETag: `"v1"`, ParentID: folder.RootNodeID}
	api := newFake()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(pattern(file.Size), file.ETag)
	f, err := New(api, Options{Folder: folder.ID, CacheDir: dir, CacheMax: 10 << 20, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ino, pinned := openFile(t, f, "a.bin")
	for range 2 {
		if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
			t.Fatal(errno)
		}
	}
	if n := api.reads(); n != 2 {
		t.Fatalf("range calls=%d, want 2", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "blocks")); !os.IsNotExist(err) {
		t.Fatalf("blocks path exists or stat failed: %v", err)
	}
}

// countNotes counts the lines that hold want.
func countNotes(notes, want string) int {
	count := 0
	for _, line := range bytes.Split([]byte(notes), []byte("\n")) {
		if bytes.Contains(line, []byte(want)) {
			count++
		}
	}
	return count
}

// TestCloseStopsGoroutines: Close cancels the feed and any in-flight fetch, and waits for both goroutines to end.
func TestCloseStopsGoroutines(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.bin", 1<<20)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}

	feedStarted := make(chan struct{})
	feedDone := make(chan struct{})
	var feedStart, feedEnd sync.Once
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		feedStart.Do(func() { close(feedStarted) })
		<-ctx.Done()
		feedEnd.Do(func() { close(feedDone) })
		return Feed{}, ctx.Err()
	}

	fetchStarted := make(chan struct{})
	fetchDone := make(chan struct{})
	var fetchStart, fetchEnd sync.Once
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		fetchStart.Do(func() { close(fetchStarted) })
		<-ctx.Done()
		fetchEnd.Do(func() { close(fetchDone) })
		return nil, ctx.Err()
	}

	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 5 * time.Second})
	runMount(t, f)
	rootEntries(t, f, inoRoot)
	<-feedStarted

	ino, h := openFile(t, f, "a.bin")
	readErr := make(chan int, 1)
	go func() {
		_, errno := f.Read(context.Background(), ino, h, 0, 10)
		readErr <- int(errno)
	}()
	<-fetchStarted

	f.Close()
	// Close waits for both goroutines, so their channels are closed the moment it returns.
	select {
	case <-feedDone:
	default:
		t.Fatal("the feed goroutine did not stop before Close returned")
	}
	select {
	case <-fetchDone:
	default:
		t.Fatal("the fetch goroutine did not stop before Close returned")
	}
	if errno := <-readErr; errno != 5 {
		t.Fatalf("the blocked read returned errno %d, want EIO", errno)
	}
}

// TestConcurrentReadsCapFetches: eight readers at once never make more than four range requests at the same time.
func TestConcurrentReadsCapFetches(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	var files []Node
	for i := 0; i < 8; i++ {
		n := Node{ID: id.New("nod"), Name: "f" + string(rune('0'+i)) + ".bin", Kind: "file", Size: 1 << 20,
			ETag: `"v1"`, ParentID: folder.RootNodeID}
		files = append(files, n)
	}
	api.children[folder.ID] = files
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		time.Sleep(15 * time.Millisecond)
		return make([]byte, n), nil
	}
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	entries := rootEntries(t, f, inoRoot)
	var wg sync.WaitGroup
	errs := make(chan int, len(files))
	for _, n := range files {
		entry := entries[n.Name]
		h, errno := f.Open(context.Background(), entry.Attr.Ino)
		if errno != 0 {
			t.Fatal(errno)
		}
		wg.Add(1)
		go func(ino uint64, h Handle) {
			defer wg.Done()
			_, errno := f.Read(context.Background(), ino, h, 0, 1024)
			errs <- int(errno)
		}(entry.Attr.Ino, h)
	}
	wg.Wait()
	close(errs)
	for errno := range errs {
		if errno != 0 {
			t.Fatalf("a concurrent read returned errno %d", errno)
		}
	}
	api.mu.Lock()
	got := api.maxReadInFlight
	api.mu.Unlock()
	if got > 4 || got == 0 {
		t.Fatalf("peak range requests %d, want 1..4", got)
	}
}

// TestHandleServesTheOldVersionAfterAChange: an open handle keeps serving its pinned version from the cache after the
// file changes on the server, so a whole read still returns the old bytes, not a short one.
func TestHandleServesTheOldVersionAfterAChange(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	oldSize := int64(9 << 20)
	oldContent := pattern(oldSize)
	const oldETag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: oldSize, ETag: oldETag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(oldContent, oldETag)
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, h := openFile(t, f, "big.bin")
	if got, errno := f.Read(context.Background(), ino, h, 0, int(oldSize)); errno != 0 || !bytes.Equal(got, oldContent) {
		t.Fatalf("the first read: %d bytes, errno %v", len(got), errno)
	}
	reads := api.reads()

	newContent := pattern(1 << 20)
	newFile := file
	newFile.Size = 1 << 20
	newFile.ETag = `"v2"`
	api.mu.Lock()
	api.children[folder.ID] = []Node{newFile}
	api.readFn = contentReader(newContent, `"v2"`)
	api.mu.Unlock()

	got, errno := f.Read(context.Background(), ino, h, 0, int(oldSize))
	if errno != 0 || !bytes.Equal(got, oldContent) {
		t.Fatalf("the read with the old handle: %d bytes, errno %v", len(got), errno)
	}
	if n := api.reads(); n != reads {
		t.Fatalf("the cached old version made %d more range calls", n-reads)
	}
}

// TestUncachedBlocksOfAChangedFileAreEIO: the cached block of the pinned version still serves, but a missing one the
// server can no longer give is EIO, never a short read.
func TestUncachedBlocksOfAChangedFileAreEIO(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	size := int64(9 << 20)
	content := pattern(size)
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: size, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(content, etag)
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	ino, h := openFile(t, f, "big.bin")
	if _, errno := f.Read(context.Background(), ino, h, 0, blockSize); errno != 0 {
		t.Fatal(errno)
	}

	newFile := file
	newFile.Size = 1 << 20
	newFile.ETag = `"v2"`
	api.mu.Lock()
	api.children[folder.ID] = []Node{newFile}
	api.readFn = contentReader(pattern(1<<20), `"v2"`)
	api.mu.Unlock()

	data, errno := f.Read(context.Background(), ino, h, blockSize, int(size-blockSize))
	if errno != 5 || data != nil {
		t.Fatalf("the read past the cached block: %d bytes, errno %v, want EIO with no data", len(data), errno)
	}
}

// TestFreshOpenPinsTheNewVersion: once the listing is read again, a fresh Open pins the new size and version and reads
// the new bytes.
func TestFreshOpenPinsTheNewVersion(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	oldContent := pattern(9 << 20)
	const oldETag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: int64(len(oldContent)), ETag: oldETag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = contentReader(oldContent, oldETag)
	clock := newFakeClock()
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second,
		Now: clock.Now, Sleep: clock.Sleep})
	ino, h := openFile(t, f, "big.bin")
	if _, errno := f.Read(context.Background(), ino, h, 0, 100); errno != 0 {
		t.Fatal(errno)
	}

	newContent := pattern(1 << 20)
	newFile := file
	newFile.Size = int64(len(newContent))
	newFile.ETag = `"v2"`
	api.mu.Lock()
	api.children[folder.ID] = []Node{newFile}
	api.readFn = contentReader(newContent, `"v2"`)
	api.mu.Unlock()

	clock.Advance(11 * time.Second)
	rootEntries(t, f, inoRoot)
	ino2, h2 := openFile(t, f, "big.bin")
	if ino2 != ino {
		t.Fatalf("the inode changed from %d to %d", ino, ino2)
	}
	if h2.ETag != `"v2"` || h2.Size != int64(len(newContent)) {
		t.Fatalf("the fresh handle is %+v", h2)
	}
	got, errno := f.Read(context.Background(), ino2, h2, 0, int(h2.Size))
	if errno != 0 || !bytes.Equal(got, newContent) {
		t.Fatalf("the new version read: %d bytes, errno %v", len(got), errno)
	}
}

// TestCloseDuringReads: Close runs against in-flight and new reads without a panic, and no fetch writes a block after
// Close returns.
func TestCloseDuringReads(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	size := int64(9 << 20)
	file := Node{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: size, ETag: `"v1"`,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 5 * time.Second})
	ino, h := openFile(t, f, "big.bin")

	var wg sync.WaitGroup
	for block := int64(0); block < 3; block++ {
		wg.Add(1)
		go func(block int64) {
			defer wg.Done()
			_, _ = f.Read(context.Background(), ino, h, block*blockSize, blockSize)
		}(block)
	}
	waitUntil(t, "a range fetch to start", func() bool { return api.reads() > 0 })
	f.Close()
	wg.Wait()

	before := cacheFileCount(t, f)
	time.Sleep(50 * time.Millisecond)
	if after := cacheFileCount(t, f); after != before {
		t.Fatalf("the cache grew from %d to %d files after Close returned", before, after)
	}
	if _, errno := f.Read(context.Background(), ino, h, 0, 10); errno != 5 {
		t.Fatalf("a read after Close returned errno %v, want EIO", errno)
	}
}

// cacheFileCount counts the files under a mount's cache directory.
func cacheFileCount(t *testing.T, f *FS) int {
	t.Helper()
	var n int
	err := filepath.WalkDir(f.cache.dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestNotesAreKeyedByKind: a file with a long name and no content version gets both notes.
func TestNotesAreKeyedByKind(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := Node{ID: id.New("nod"), Name: strings.Repeat("x", 296) + ".txt", Kind: "file", Size: 4,
		ETag: "", ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	var noted lockedBuffer
	f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})
	entry := rootEntries(t, f, inoRoot)[assignNames([]Node{file})[file.ID]]
	if _, errno := f.Open(context.Background(), entry.Attr.Ino); errno != 5 {
		t.Fatalf("Open errno %v, want EIO", errno)
	}
	if got := countNotes(notesOf(&noted), "longer than"); got != 1 {
		t.Fatalf("the long-name note appears %d times:\n%s", got, noted.String())
	}
	if got := countNotes(notesOf(&noted), "has no content version"); got != 1 {
		t.Fatalf("the no-version note appears %d times:\n%s", got, noted.String())
	}
}

// TestNotesSanitizeNames: an ESC sequence in a server-supplied name never reaches the notes raw.
func TestNotesSanitizeNames(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := Node{ID: id.New("nod"), Name: "evil\x1b[31m.txt", Kind: "file", Size: 4,
		ETag: "", ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	var noted lockedBuffer
	f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})
	entry := rootEntries(t, f, inoRoot)["evil\x1b[31m.txt"]
	if _, errno := f.Open(context.Background(), entry.Attr.Ino); errno != 5 {
		t.Fatalf("Open errno %v, want EIO", errno)
	}
	if strings.ContainsRune(noted.String(), '\x1b') {
		t.Fatalf("an ESC reached the notes: %q", noted.String())
	}
	if !strings.Contains(noted.String(), "selfcloud: ") {
		t.Fatalf("no note was written: %q", noted.String())
	}
}
