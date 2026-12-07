// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestMetaDeadline: a server that stops answering makes Lookup and Readdir return EIO within MetaTimeout, and the next
// call succeeds once it answers again.
func TestMetaDeadline(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := Node{ID: id.New("nod"), Name: "a.txt", Kind: "file", Size: 4, ETag: `"v1"`,
		ParentID: folder.RootNodeID}
	unblock := make(chan struct{})
	api.childrenFn = func(ctx context.Context, parent string) ([]Node, error) {
		select {
		case <-unblock:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []Node{file}, nil
	}
	f := testFS(t, api, Options{Folder: folder.ID, MetaTimeout: 100 * time.Millisecond})

	start := time.Now()
	if _, errno := f.Lookup(context.Background(), inoRoot, "a.txt"); errno != 5 {
		t.Fatalf("Lookup errno %v, want EIO", errno)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Lookup took %v past its 100ms deadline", d)
	}

	start = time.Now()
	if _, errno := f.Readdir(context.Background(), inoRoot); errno != 5 {
		t.Fatalf("Readdir errno %v, want EIO", errno)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Readdir took %v past its 100ms deadline", d)
	}

	close(unblock)
	rootEntries(t, f, inoRoot)
}

// TestReadDeadline: a fetch slower than ReadTimeout gives the reader EIO in time; when the fetch finishes the block is
// waiting in the cache and the next read is served.
func TestReadDeadline(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	const etag = `"v1"`
	file := Node{ID: id.New("nod"), Name: "slow.bin", Kind: "file", Size: 1 << 20, ETag: etag,
		ParentID: folder.RootNodeID}
	api.children[folder.ID] = []Node{file}
	release := make(chan struct{})
	api.readFn = func(ctx context.Context, _, _ string, _, n int64) ([]byte, error) {
		<-release
		return make([]byte, n), nil
	}
	f := testFS(t, api, Options{Folder: folder.ID, ReadTimeout: 100 * time.Millisecond})
	ino, pinned := openFile(t, f, "slow.bin")

	start := time.Now()
	if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 5 {
		t.Fatalf("errno %v, want EIO", errno)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Read took %v past its 100ms deadline", d)
	}

	close(release)
	waitUntil(t, "the fetch to finish into the cache", func() bool {
		return f.cache.has(keyFor(file.ID, etag, 0))
	})
	if _, errno := f.Read(context.Background(), ino, pinned, 0, 10); errno != 0 {
		t.Fatalf("the next read errno %v", errno)
	}
}
