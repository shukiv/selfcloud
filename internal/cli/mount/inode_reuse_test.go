// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"io"
	"sync"
	"syscall"
	"testing"
)

// uploadLog records the bytes of every upload session in the order the sessions finish their pieces.
type uploadLog struct {
	mu    sync.Mutex
	order []string
	data  map[string]string
}

func trackUploads(api *fakeAPI) *uploadLog {
	l := &uploadLog{data: map[string]string{}}
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, err := io.ReadAll(r)
		if err != nil {
			return off, "", err
		}
		l.mu.Lock()
		if _, ok := l.data[key]; !ok {
			l.order = append(l.order, key)
		}
		l.data[key] += string(b)
		l.mu.Unlock()
		api.uploads[key] = append(api.uploads[key], b...)
		return off + int64(len(b)), "", nil
	}
	return l
}

func (l *uploadLog) contents() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, k := range l.order {
		out = append(out, l.data[k])
	}
	return out
}

func spoolOf(f *FS, ino uint64) *spoolEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.spools[ino]
}

func writeAll(t *testing.T, f *FS, h uint64, s string) {
	t.Helper()
	if _, e := f.Write(h, 0, []byte(s)); e != 0 {
		t.Fatal(e)
	}
}

// A file that was created, uploaded and renamed must not hand its inode to a later file of the same name.
func TestCreateAfterCommitAndRenameGetsFreshInode(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	log := trackUploads(api)
	ctx := context.Background()
	first, h1, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h1, "one")
	if e = f.Release(h1); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if e = f.Rename(ctx, parent, "f", parent, "f.bak", 0); e != 0 {
		t.Fatal(e)
	}
	second, h2, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	if second.Ino == first.Ino {
		t.Fatalf("new f reuses the inode %d of f.bak", first.Ino)
	}
	writeAll(t, f, h2, "two")
	if e = f.Unlink(ctx, parent, "f.bak"); e != 0 {
		t.Fatal(e)
	}
	if spoolOf(f, second.Ino) == nil {
		t.Fatal("removing f.bak discarded the spool of the new f")
	}
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	got := log.contents()
	if len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("uploads = %q, want [one two]", got)
	}
}

// With a --folder mount the root parent is built from two different route values; the new file's key must still be dropped by a rename.
func TestFolderMountRootCreateAfterRenameGetsFreshInode(t *testing.T) {
	a := newFake()
	folder := personalFolder()
	a.folders = []Folder{folder}
	a.shared = []Node{}
	a.children[folder.ID] = nil
	f := testFS(t, a, Options{Folder: folder.ID, SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	log := trackUploads(a)
	ctx := context.Background()
	if _, e := f.Readdir(ctx, inoRoot); e != 0 {
		t.Fatal(e)
	}
	first, h1, e := f.Create(ctx, inoRoot, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h1, "one")
	if e = f.Rename(ctx, inoRoot, "f", inoRoot, "f.bak", 0); e != 0 {
		t.Fatal(e)
	}
	second, h2, e := f.Create(ctx, inoRoot, "f")
	if e != 0 {
		t.Fatal(e)
	}
	if second.Ino == first.Ino {
		t.Fatalf("new f reuses the inode %d of f.bak at the folder root", first.Ino)
	}
	writeAll(t, f, h2, "two")
	if e = f.Unlink(ctx, inoRoot, "f.bak"); e != 0 {
		t.Fatal(e)
	}
	if spoolOf(f, second.Ino) == nil {
		t.Fatal("removing f.bak discarded the spool of the new f")
	}
	if e = f.Release(h1); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h2); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if got := log.contents(); len(got) != 1 || got[0] != "two" {
		t.Fatalf("uploads = %q, want [two]", got)
	}
	_ = f.Release(h1)
	_ = f.Release(h2)
}

// WinFsp unlinks at Cleanup and releases the handle at Close, so a same-name create can land in between.
func TestReleaseOfUnlinkedHandleLeavesNewSpoolAlone(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	log := trackUploads(api)
	ctx := context.Background()
	old, oldHandle, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, oldHandle, "old")
	if e = f.Unlink(ctx, parent, "f"); e != 0 {
		t.Fatal(e)
	}
	cur, curHandle, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	if cur.Ino == old.Ino {
		t.Fatalf("new f reuses the inode %d of the unlinked f", old.Ino)
	}
	writeAll(t, f, curHandle, "new")
	if e = f.Release(oldHandle); e != 0 {
		t.Fatal(e)
	}
	s := spoolOf(f, cur.Ino)
	if s == nil {
		t.Fatal("old handle's release dropped the new spool")
	}
	f.mu.Lock()
	open, handles := !s.Closed, s.handles
	f.mu.Unlock()
	if !open || handles != 1 {
		t.Fatalf("new spool closed=%v handles=%d after the old handle's release; its writer is still open", !open, handles)
	}
	if _, e = f.Write(curHandle, 3, []byte("-more")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(curHandle); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	got := log.contents()
	if len(got) != 1 || got[0] != "new-more" {
		t.Fatalf("uploads = %q, want [new-more]", got)
	}
}

func TestRenameOntoItselfChangesNothing(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	ctx := context.Background()
	attr, h, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "one")
	// A hard-link style second name for the same inode is not possible here, so the same-inode case is the
	// same-name rename that the kernel can still deliver with differing parent inodes for the root alias.
	if e = f.Rename(ctx, parent, "f", parent, "f", 0); e != syscall.Errno(0) {
		t.Fatalf("rename onto itself = %v", e)
	}
	got, e := f.Lookup(ctx, parent, "f")
	if e != 0 || got.Ino != attr.Ino || spoolOf(f, attr.Ino) == nil {
		t.Fatalf("after rename onto itself: %+v %v spool=%v", got, e, spoolOf(f, attr.Ino) != nil)
	}
	_ = f.Release(h)
}

func folderMount(t *testing.T) (*FS, *fakeAPI) {
	t.Helper()
	a := newFake()
	folder := personalFolder()
	a.folders = []Folder{folder}
	a.shared = []Node{}
	a.children[folder.ID] = nil
	f := testFS(t, a, Options{Folder: folder.ID, SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	return f, a
}

// In a --folder mount an uncommitted root file stays findable under its new name and uploads under it.
func TestFolderMountRenameUncommittedRootFile(t *testing.T) {
	f, api := folderMount(t)
	log := trackUploads(api)
	ctx := context.Background()
	attr, h, e := f.Create(ctx, inoRoot, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "one")
	if e = f.Rename(ctx, inoRoot, "f", inoRoot, "g", 0); e != 0 {
		t.Fatal(e)
	}
	got, e := f.Lookup(ctx, inoRoot, "g")
	if e != 0 || got.Ino != attr.Ino {
		t.Fatalf("lookup of g = %+v %v, want inode %d", got, e, attr.Ino)
	}
	if _, e = f.Lookup(ctx, inoRoot, "f"); e != syscall.ENOENT {
		t.Fatalf("lookup of the old name = %v, want ENOENT", e)
	}
	if _, e = f.Write(h, 3, []byte("-two")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	api.mu.Lock()
	commits := append([]UploadTarget(nil), api.commitCalls...)
	api.mu.Unlock()
	if c := log.contents(); len(c) != 1 || c[0] != "one-two" || len(commits) != 1 || commits[0].Name != "g" {
		t.Fatalf("uploads %q commits %+v, want one-two as g", c, commits)
	}
}

// If a same-name uncommitted record is not found by Lookup, a create still gets its own inode and the old spool stays.
func TestCreateKeepsHiddenSameNameSpool(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	ctx := context.Background()
	first, h1, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h1, "aaa")
	f.mu.Lock()
	f.recs[first.Ino].parent = "elsewhere"
	f.mu.Unlock()
	if _, e = f.Lookup(ctx, parent, "f"); e != syscall.ENOENT {
		t.Fatalf("setup: lookup = %v, want ENOENT", e)
	}
	second, h2, e := f.Create(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	if second.Ino == first.Ino {
		t.Fatal("create reused the inode of a live uncommitted file")
	}
	writeAll(t, f, h2, "bb")
	if spoolOf(f, first.Ino) == nil || spoolOf(f, second.Ino) == nil {
		t.Fatal("a spool was orphaned")
	}
	f.mu.Lock()
	total := f.spoolTotal
	f.mu.Unlock()
	if total != 5 {
		t.Fatalf("spoolTotal = %d, want 5", total)
	}
}
