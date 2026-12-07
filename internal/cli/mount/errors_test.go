// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"syscall"
	"testing"
)

// TestPosixErrors: the tree answers the errno a caller can act on.
func TestPosixErrors(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	dir := dirNode("sub", folder.RootNodeID)
	file := fileNode("a.txt", 3)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{dir, file}
	api.children[dir.ID] = []Node{}
	f := testFS(t, api, Options{Folder: folder.ID})
	ctx := context.Background()
	entries := rootEntries(t, f, inoRoot)
	dirIno := entries["sub"].Attr.Ino
	fileIno := entries["a.txt"].Attr.Ino

	if attr, errno := f.Getattr(ctx, inoRoot); errno != 0 || !attr.Dir || attr.Ino != inoRoot {
		t.Fatalf("Getattr(root) = %+v, %v", attr, errno)
	}
	attr, errno := f.Getattr(ctx, fileIno)
	if errno != 0 || attr.Dir || attr.Size != 3 {
		t.Fatalf("Getattr(file) = %+v, %v", attr, errno)
	}
	if _, errno := f.Getattr(ctx, 9999); errno != syscall.ENOENT {
		t.Fatalf("Getattr(missing) errno %v", errno)
	}
	if attr, errno := f.Lookup(ctx, inoRoot, "sub"); errno != 0 || !attr.Dir {
		t.Fatalf("Lookup(sub) = %+v, %v", attr, errno)
	}
	if _, errno := f.Lookup(ctx, inoRoot, "missing"); errno != syscall.ENOENT {
		t.Fatalf("Lookup(missing) errno %v", errno)
	}
	if _, errno := f.Lookup(ctx, fileIno, "x"); errno != syscall.ENOTDIR {
		t.Fatalf("Lookup under a file errno %v", errno)
	}
	if _, errno := f.Readdir(ctx, fileIno); errno != syscall.ENOTDIR {
		t.Fatalf("Readdir(file) errno %v", errno)
	}
	if _, errno := f.Open(ctx, dirIno); errno != syscall.EISDIR {
		t.Fatalf("Open(dir) errno %v", errno)
	}
	if _, errno := f.Read(ctx, dirIno, Handle{ETag: `"v1"`}, 0, 1); errno != syscall.EISDIR {
		t.Fatalf("Read(dir) errno %v", errno)
	}
	if _, errno := f.Readdir(ctx, 9999); errno != syscall.ENOENT {
		t.Fatalf("Readdir(missing) errno %v", errno)
	}
}

// TestForbiddenIsEACCES: a refusal from the server is EACCES to the caller.
func TestForbiddenIsEACCES(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.childrenErr = map[string]error{folder.ID: ErrForbidden}
	f := testFS(t, api, Options{Folder: folder.ID})
	if _, errno := f.Readdir(context.Background(), inoRoot); errno != syscall.EACCES {
		t.Fatalf("Readdir errno %v, want EACCES", errno)
	}
	if _, errno := f.Lookup(context.Background(), inoRoot, "x"); errno != syscall.EACCES {
		t.Fatalf("Lookup errno %v, want EACCES", errno)
	}
}
