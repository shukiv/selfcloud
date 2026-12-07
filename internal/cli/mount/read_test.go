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

// openFile reads the root and pins a file's version.
func openFile(t *testing.T, f *FS, name string) (uint64, string) {
	t.Helper()
	entry, ok := rootEntries(t, f, inoRoot)[name]
	if !ok {
		t.Fatalf("%s is not in the listing", name)
	}
	etag, errno := f.Open(context.Background(), entry.Attr.Ino)
	if errno != 0 {
		t.Fatalf("Open(%s) errno %v", name, errno)
	}
	return entry.Attr.Ino, etag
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

	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second})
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
	api.readFn = contentReader(content, etag)
	f := testFS(t, api, Options{Folder: folder.ID, CacheMax: 64 << 20, ReadTimeout: 30 * time.Second})
	ino, pinned := openFile(t, f, "big.bin")

	if _, errno := f.Read(context.Background(), ino, pinned, 0, 100); errno != 0 {
		t.Fatal(errno)
	}
	waitUntil(t, "the read-ahead of block 1", func() bool { return api.reads() >= 2 })
}

// TestReadsShareFetchesAndSurviveCancellation: two readers of one block share one fetch, and one giving up does not stop
// the other.
func TestReadsShareFetchesAndSurviveCancellation(t *testing.T) {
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
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 2 * time.Second})
	ino, pinned := openFile(t, f, "one.bin")

	ctx1, cancel1 := context.WithCancel(context.Background())
	first := make(chan int, 1)
	go func() {
		_, errno := f.Read(ctx1, ino, pinned, 0, 100)
		first <- int(errno)
	}()
	<-started
	cancel1()
	if errno := <-first; errno != int(0) && errno != 5 {
		t.Fatalf("the cancelled reader returned errno %d", errno)
	}

	second := make(chan int, 1)
	go func() {
		data, errno := f.Read(context.Background(), ino, pinned, 0, 100)
		if errno == 0 && len(data) != 100 {
			errno = 5
		}
		second <- int(errno)
	}()
	close(release)
	if errno := <-second; errno != 0 {
		t.Fatalf("the second reader returned errno %d", errno)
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
	var noted bytes.Buffer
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
	first := testFS(t, firstAPI, Options{Folder: folder.ID, CacheDir: dir})
	ino, pinned := openFile(t, first, "a.bin")
	if _, errno := first.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
		t.Fatal(errno)
	}
	first.Close()

	secondAPI := newFake()
	secondAPI.folders = []Folder{folder}
	secondAPI.children[folder.ID] = []Node{file}
	secondAPI.readFn = contentReader(content, etag)
	second := testFS(t, secondAPI, Options{Folder: folder.ID, CacheDir: dir})
	ino, pinned = openFile(t, second, "a.bin")
	if data, errno := second.Read(context.Background(), ino, pinned, 0, 10); errno != 0 || len(data) != 10 {
		t.Fatalf("cached read: %d bytes, errno %v", len(data), errno)
	}
	if n := secondAPI.reads(); n != 0 {
		t.Fatalf("the cached block made %d range calls", n)
	}

	const other = `"v2"`
	thirdAPI := newFake()
	thirdAPI.folders = []Folder{folder}
	otherFile := file
	otherFile.ETag = other
	thirdAPI.children[folder.ID] = []Node{otherFile}
	thirdAPI.readFn = contentReader(content, other)
	third := testFS(t, thirdAPI, Options{Folder: folder.ID, CacheDir: dir})
	ino, pinned = openFile(t, third, "a.bin")
	if _, errno := third.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
		t.Fatal(errno)
	}
	if n := thirdAPI.reads(); n != 1 {
		t.Fatalf("the other version made %d range calls, want 1", n)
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
	rootEntries(t, f, inoRoot)
	<-feedStarted

	ino, etag := openFile(t, f, "a.bin")
	readErr := make(chan int, 1)
	go func() {
		_, errno := f.Read(context.Background(), ino, etag, 0, 10)
		readErr <- int(errno)
	}()
	<-fetchStarted

	f.Close()
	select {
	case <-feedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed goroutine did not stop")
	}
	select {
	case <-fetchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the fetch goroutine did not stop")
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
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 5 * time.Second})
	entries := rootEntries(t, f, inoRoot)
	var wg sync.WaitGroup
	errs := make(chan int, len(files))
	for _, n := range files {
		entry := entries[n.Name]
		etag, errno := f.Open(context.Background(), entry.Attr.Ino)
		if errno != 0 {
			t.Fatal(errno)
		}
		wg.Add(1)
		go func(ino uint64, etag string) {
			defer wg.Done()
			_, errno := f.Read(context.Background(), ino, etag, 0, 1024)
			errs <- int(errno)
		}(entry.Attr.Ino, etag)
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
