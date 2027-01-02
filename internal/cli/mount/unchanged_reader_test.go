// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// totalCheckAPI refuses a range read whose stated total differs from the file's real size, as the server's
// Content-Range check does.
type totalCheckAPI struct {
	*fakeAPI
	total func() int64
}

func (a totalCheckAPI) ReadRange(ctx context.Context, node, etag string, off, n, size int64) ([]byte, error) {
	if want := a.total(); size != want {
		return nil, errors.New("content range total differs")
	}
	return a.fakeAPI.ReadRange(ctx, node, etag, off, n, size)
}

// serverChanges makes the server hold new bytes under a new version and delivers the change as the feed does.
func (u *unchangedTree) serverChanges(t *testing.T) {
	t.Helper()
	u.f.mu.Lock()
	rec := u.f.recs[u.ino]
	node, parent, space := rec.node, rec.parent, rec.space
	u.f.mu.Unlock()
	u.api.mu.Lock()
	var changed Node
	for p, nodes := range u.api.children {
		for i := range nodes {
			if nodes[i].ID == node {
				nodes[i].ETag, nodes[i].Size = `"v2"`, 7
				changed = nodes[i]
				u.api.children[p] = nodes
			}
		}
	}
	u.api.mu.Unlock()
	changed.ParentID = parent
	u.f.mu.Lock()
	u.f.applyChangeLocked(u.f.spaces[space], Change{NodeID: node, Node: &changed})
	u.f.mu.Unlock()
}

// serverBytes makes the server answer reads by version and total, and gives its nodes the parent id a real server
// sends, which the mount keys the listing by.
func (u *unchangedTree) serverBytes(t *testing.T) {
	t.Helper()
	u.f.mu.Lock()
	dirNode, space := u.f.recs[u.dir].node, u.f.recs[u.dir].space
	u.f.mu.Unlock()
	u.api.mu.Lock()
	for i := range u.api.children[dirNode] {
		u.api.children[dirNode][i].ParentID = dirNode
	}
	u.api.mu.Unlock()
	u.f.invalidateParent(space, dirNode)
	if _, e := u.f.Lookup(context.Background(), u.dir, "doc"); e != 0 {
		t.Fatal(e)
	}
	size := int64(3)
	u.api.readFn = func(_ context.Context, _, etag string, off, n int64) ([]byte, error) {
		body := []byte("old")
		if etag == `"v2"` {
			body = []byte("newer!!")
		}
		return body[off : off+n], nil
	}
	u.f.api = totalCheckAPI{fakeAPI: u.api, total: func() int64 {
		u.api.mu.Lock()
		defer u.api.mu.Unlock()
		for _, nodes := range u.api.children {
			for _, n := range nodes {
				if n.Name == "doc" {
					return n.Size
				}
			}
		}
		return size
	}}
}

func (u *unchangedTree) readAll(t *testing.T, h Handle) string {
	t.Helper()
	b, e := u.f.Read(context.Background(), u.ino, h, 0, 64)
	if e != 0 {
		t.Fatalf("read = %v", e)
	}
	return string(b)
}

func TestReaderKeepsReadingAfterUnchangedClose(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	w := u.open(t, false)
	h, e := u.f.Open(context.Background(), u.ino)
	if e != 0 || h.Spool == "" {
		t.Fatalf("open while spooled = %+v (%v), want a spool handle", h, e)
	}
	if got := u.readAll(t, h); got != "old" {
		t.Fatalf("read before close = %q", got)
	}
	u.release(t, w)
	if got := u.readAll(t, h); got != "old" {
		t.Fatalf("read after close = %q, want old", got)
	}
}

func TestServerChangeDuringUnchangedOpenIsSeenAfterClose(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	u.serverBytes(t)
	w := u.open(t, false)
	u.serverChanges(t)
	// A listing read while the file is open keeps the spool's size for the record.
	if attr, e := u.f.Lookup(context.Background(), u.dir, "doc"); e != 0 || attr.Size != 3 {
		t.Fatalf("size while open = %d (%v), want 3", attr.Size, e)
	}
	u.release(t, w)
	// No lookup or listing refill yet: the record itself must already hold the server's size.
	if attr, e := u.f.Getattr(context.Background(), u.ino); e != 0 || attr.Size != 7 {
		t.Fatalf("getattr after close = %d (%v), want 7", attr.Size, e)
	}
	if h, e := u.f.Open(context.Background(), u.ino); e != 0 || u.readAll(t, h) != "newer!!" {
		t.Fatalf("open+read before any lookup = %+v (%v), want the new content", h, e)
	}
	attr, e := u.f.Lookup(context.Background(), u.dir, "doc")
	if e != 0 || attr.Size != 7 {
		t.Fatalf("size after close = %d (%v), want 7", attr.Size, e)
	}
	h, e := u.f.Open(context.Background(), u.ino)
	if e != 0 {
		t.Fatalf("open = %v", e)
	}
	if got := u.readAll(t, h); got != "newer!!" {
		t.Fatalf("read = %q, want the new content", got)
	}
	// C: a write open that keeps the bytes seeds from the new version.
	w2 := u.open(t, false)
	u.release(t, w2)
	if n := u.uploads(); n != 0 {
		t.Fatalf("uploads = %d, want 0", n)
	}
}

// listedSize looks doc up and lists its folder, checks that both show the same size, and returns it with the number of
// listing requests made for the folder so far.
func (u *unchangedTree) listedSize(t *testing.T) (size int64, calls int) {
	t.Helper()
	attr, e := u.f.Lookup(context.Background(), u.dir, "doc")
	if e != 0 {
		t.Fatalf("lookup = %v", e)
	}
	entries, e := u.f.Readdir(context.Background(), u.dir)
	if e != 0 || len(entries) != 1 || entries[0].Attr.Size != attr.Size {
		t.Fatalf("readdir = %+v (%v), want doc alone at size %d", entries, e, attr.Size)
	}
	u.f.mu.Lock()
	node := u.f.recs[u.dir].node
	u.f.mu.Unlock()
	return attr.Size, u.api.calls(node)
}

func TestUnchangedCloseKeepsCurrentListing(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	u.serverBytes(t)
	_, before := u.listedSize(t)
	w := u.open(t, false)
	h, e := u.f.Open(context.Background(), u.ino)
	if e != 0 {
		t.Fatalf("open = %v", e)
	}
	if got := u.readAll(t, h); got != "old" {
		t.Fatalf("read = %q, want old", got)
	}
	u.release(t, w)
	size, after := u.listedSize(t)
	if size != 3 {
		t.Fatalf("size after close = %d, want 3", size)
	}
	if after != before {
		t.Fatalf("listing requests = %d after the close, want %d", after, before)
	}
}

func TestUnchangedCloseRereadsListingWithOtherSize(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	u.serverBytes(t)
	_, before := u.listedSize(t)
	w := u.open(t, false)
	u.f.mu.Lock()
	changed := 0
	for _, d := range u.f.dirs {
		for i := range d.entries {
			if d.entries[i].Attr.Ino == u.ino {
				d.entries[i].Attr.Size = 9
				changed++
			}
		}
	}
	u.f.mu.Unlock()
	if changed != 1 {
		t.Fatalf("cached entries changed = %d, want 1", changed)
	}
	u.release(t, w)
	size, after := u.listedSize(t)
	if size != 3 {
		t.Fatalf("size after close = %d, want 3", size)
	}
	if after != before+1 {
		t.Fatalf("listing requests = %d after the close, want %d", after, before+1)
	}
}

// A truncating open of the same file makes an empty spool while a large seed is still reading, so the seed's next read
// is answered with no bytes before the size it expects.
func TestSeedEndsOnEmptyReadBeforeSize(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	u.f.mu.Lock()
	u.f.recs[u.ino].size = blockSize + 10
	u.f.mu.Unlock()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var first atomic.Bool
	u.api.readFn = func(_ context.Context, _, _ string, _, n int64) ([]byte, error) {
		if first.CompareAndSwap(false, true) {
			entered <- struct{}{}
			<-release
		}
		return make([]byte, n), nil
	}
	done := make(chan syscall.Errno, 1)
	go func() {
		_, e := u.f.OpenWrite(context.Background(), u.ino, false)
		done <- e
	}()
	waitEntered(t, entered)
	trunc := u.open(t, true)
	close(release)
	select {
	case e := <-done:
		if e != syscall.EIO {
			t.Fatalf("seeding open = %v, want EIO", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("seed spins on an empty read")
	}
	u.f.mu.Lock()
	reserved := u.f.spoolReserved
	u.f.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("reserved = %d after the failed seed, want 0", reserved)
	}
	u.release(t, trunc)
}
