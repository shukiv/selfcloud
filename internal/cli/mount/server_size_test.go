// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"syscall"
	"testing"
)

// Keep the new file reachable by name without a listing filling in its server size before Rename.
func commitWithoutListing(t *testing.T, r *restoreRig, content string) uint64 {
	t.Helper()
	ctx := context.Background()
	a, h, e := r.f.Create(ctx, r.parent, "draft")
	if e != 0 {
		t.Fatal(e)
	}
	d, e := r.f.listing(ctx, r.parent)
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, r.f, h, content)
	if e = r.f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, r.f)
	r.f.mu.Lock()
	r.f.dirs[d.key] = d
	r.f.insertCachedLocked(d.space, d.route, "draft", r.f.recs[a.Ino].attr())
	r.f.mu.Unlock()
	return a.Ino
}

func TestRenamedFileKeepsSizeAfterUnchangedClose(t *testing.T) {
	const content = "hello"
	r := newRestoreRig(t)
	ino := commitWithoutListing(t, r, content)
	ctx := context.Background()
	r.api.readFn = func(_ context.Context, _, _ string, off, n int64) ([]byte, error) {
		return []byte(content[off : off+n]), nil
	}
	// Open after the server moves the file but before its reply updates the record. The spool then pins
	// the previous version, so its last close must use the size from the move.
	move := r.api.moveNodeFn
	var first uint64
	r.api.moveNodeFn = func(ctx context.Context, id, etag string, target MoveTarget) (Node, error) {
		n, err := move(ctx, id, etag, target)
		if err != nil {
			return Node{}, err
		}
		h, e := r.f.OpenWrite(ctx, ino, false)
		if e != 0 {
			t.Fatal(e)
		}
		first = h
		return n, nil
	}
	r.rename(t, "draft", "doc")
	h, e := r.f.OpenWrite(ctx, ino, false)
	if e != 0 {
		t.Fatal(e)
	}
	if e = r.f.Release(first); e != 0 {
		t.Fatal(e)
	}
	if e = r.f.Release(h); e != 0 {
		t.Fatal(e)
	}
	if a, e := r.f.Getattr(ctx, ino); e != 0 || a.Size != int64(len(content)) {
		t.Fatalf("size after unchanged close = %d (%v), want %d", a.Size, e, len(content))
	}
}

func TestServerSizeAfterCommitAndRename(t *testing.T) {
	r := newRestoreRig(t)
	ino := commitWithoutListing(t, r, "hello")
	r.f.mu.Lock()
	size := r.f.recs[ino].serverSize
	r.f.mu.Unlock()
	if size != 5 {
		t.Errorf("serverSize after commit = %d, want 5", size)
	}
	// Make the move answer distinguishable from the commit.
	r.api.moveNodeFn = func(_ context.Context, id, _ string, target MoveTarget) (Node, error) {
		return Node{ID: id, Name: target.Name, Kind: "file", ETag: `"moved"`, Size: 9}, nil
	}
	r.rename(t, "draft", "doc")
	r.f.mu.Lock()
	size = r.f.recs[ino].serverSize
	r.f.mu.Unlock()
	if size != 9 {
		t.Errorf("serverSize after rename = %d, want 9", size)
	}
}

func TestRenameOverExistingTakesTargetServerSize(t *testing.T) {
	target := fileNode("doc", 3)
	r := newRestoreRig(t, target)
	ctx := context.Background()
	// Truncate only the local copy so the target's two sizes differ.
	_, old, e := r.f.CreateFlags(ctx, r.parent, "doc", syscall.O_TRUNC)
	if e != 0 {
		t.Fatal(e)
	}
	a, h, e := r.f.Create(ctx, r.parent, "draft")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, r.f, h, "replacement")
	r.rename(t, "draft", "doc")
	r.f.mu.Lock()
	size := r.f.recs[a.Ino].serverSize
	r.f.mu.Unlock()
	if size != target.Size {
		t.Errorf("serverSize after replacing target = %d, want %d", size, target.Size)
	}
	if e = r.f.Release(old); e != 0 {
		t.Fatal(e)
	}
	if e = r.f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, r.f)
}
