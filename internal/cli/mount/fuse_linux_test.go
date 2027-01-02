//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestFUSEMount(t *testing.T) {
	dev, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOENT) {
			t.Skipf("/dev/fuse is unavailable: %v", err)
		}
		t.Fatalf("open /dev/fuse: %v", err)
	}
	dev.Close()
	if _, err := exec.LookPath("fusermount3"); err != nil {
		if _, err := exec.LookPath("fusermount"); err != nil {
			t.Skip("fusermount3 and fusermount are unavailable")
		}
	}
	root := t.TempDir()
	mountpoint := filepath.Join(root, "mount")
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		t.Fatal(err)
	}
	folder := personalFolder()
	api := newFake()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: 9 << 20, ETag: `"v1"`, ParentID: folder.RootNodeID}}
	f, err := New(api, Options{Folder: folder.ID, CacheDir: filepath.Join(root, "cache"), Identity: "fuse-test", CacheMax: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv, err := MountFUSE(f, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		unmounted := make(chan error, 1)
		go func() { unmounted <- srv.Unmount() }()
		select {
		case err := <-unmounted:
			if err != nil {
				t.Errorf("unmount: %v", err)
				return
			}
			srv.Wait()
		case <-ctx.Done():
			t.Fatal("unmount did not finish within 30 seconds")
		}
	}()
	entries, err := os.ReadDir(mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "big.bin" {
		t.Fatalf("entries = %v", entries)
	}
	info, err := os.Stat(filepath.Join(mountpoint, "big.bin"))
	if err != nil || info.Size() != 9<<20 {
		t.Fatalf("stat = %v, %v", info, err)
	}
	want := bytes.Repeat([]byte{0}, 9<<20)
	data, err := os.ReadFile(filepath.Join(mountpoint, "big.bin"))
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("read length = %d, %v", len(data), err)
	}
	if _, err := os.Stat(filepath.Join(mountpoint, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing stat = %v", err)
	}
}

func TestFuseWriteFlagMapping(t *testing.T) {
	for _, flags := range []uint32{uint32(syscall.O_WRONLY), uint32(syscall.O_RDWR), uint32(syscall.O_TRUNC)} {
		if !writeOpenRequested(flags) {
			t.Errorf("write flags %#x were ignored", flags)
		}
	}
	if writeOpenRequested(uint32(syscall.O_RDONLY)) {
		t.Fatal("read-only open requested a write handle")
	}
	if got := fuseMountOptions(true); len(got) != 1 || got[0] != "ro" {
		t.Fatalf("read-only mount options %v", got)
	}
	if got := fuseMountOptions(false); len(got) != 0 {
		t.Fatalf("writable mount options %v", got)
	}
}

// errRequestCancelled stands for the API client's answer to a cancelled request, which does not wrap context.Canceled.
var errRequestCancelled = errors.New("the request was cancelled")

// interruptedContext is the context of a request the kernel has interrupted.
func interruptedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// fuseRoot is the adapter's root node over f, set up as a mount would but without one.
func fuseRoot(f *FS) *fuseNode {
	root := &fuseNode{f: f, ino: inoRoot}
	fs.NewNodeFS(root, &fs.Options{})
	return root
}

func TestFuseFailedListingAnswersEINTROnlyWhenInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want syscall.Errno
	}{
		{"interrupted", interruptedContext(), syscall.EINTR},
		{"live", context.Background(), syscall.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := personalFolder()
			api := newFake()
			api.folders = []Folder{folder}
			api.childrenErr[folder.ID] = errRequestCancelled
			root := fuseRoot(testFS(t, api, Options{Folder: folder.ID}))
			if _, e := root.Lookup(tc.ctx, "doc", &fuse.EntryOut{}); e != tc.want {
				t.Errorf("Lookup errno = %v, want %v", e, tc.want)
			}
			if _, e := root.Readdir(tc.ctx); e != tc.want {
				t.Errorf("Readdir errno = %v, want %v", e, tc.want)
			}
			if n := api.calls(folder.ID); n != 2 {
				t.Errorf("listing calls = %d, want 2", n)
			}
		})
	}
}

func TestFuseInterruptedLookupServesCachedListing(t *testing.T) {
	folder := personalFolder()
	api := newFake()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{fileNode("doc", 300)}
	f := testFS(t, api, Options{Folder: folder.ID})
	rootEntries(t, f, inoRoot)
	var out fuse.EntryOut
	if _, e := fuseRoot(f).Lookup(interruptedContext(), "doc", &out); e != 0 {
		t.Fatalf("Lookup errno = %v, want 0", e)
	}
	if out.Attr.Size != 300 {
		t.Fatalf("size = %d, want 300", out.Attr.Size)
	}
	if n := api.calls(folder.ID); n != 1 {
		t.Fatalf("listing calls = %d, want 1", n)
	}
}

// A cut to a smaller size fails reading the bytes to keep. A cut to nothing reads nothing and succeeds, and then the
// attributes the answer needs are refused.
func TestFuseInterruptedTruncateAnswersEINTR(t *testing.T) {
	for _, size := range []uint64{100, 0} {
		u := bigDocFixture(t, uploadTreeOpts())
		u.api.readFn = func(context.Context, string, string, int64, int64) ([]byte, error) {
			return nil, errRequestCancelled
		}
		in := &fuse.SetAttrIn{SetAttrInCommon: fuse.SetAttrInCommon{Valid: fuse.FATTR_SIZE, Size: size}}
		node := &fuseNode{f: u.f, ino: u.ino}
		if e := node.Setattr(interruptedContext(), nil, in, &fuse.AttrOut{}); e != syscall.EINTR {
			t.Errorf("truncate to %d: errno = %v, want EINTR", size, e)
		}
	}
}

// interruptedTree mounts a folder holding doc; every call that would change the server is counted and fails.
func interruptedTree(t *testing.T) (root *fuseNode, api *fakeAPI, changes *int) {
	t.Helper()
	f, api, ino := writeTree(t, uploadTreeOpts())
	api.children[api.folders[0].ID] = []Node{fileNode("doc", 3)}
	changes = new(int)
	api.createDirectoryFn = func(context.Context, string, string, string) (Node, error) {
		*changes++
		return Node{}, errRequestCancelled
	}
	api.deleteNodeFn = func(context.Context, string, string) error {
		*changes++
		return errRequestCancelled
	}
	api.moveNodeFn = func(context.Context, string, string, MoveTarget) (Node, error) {
		*changes++
		return Node{}, errRequestCancelled
	}
	root = &fuseNode{f: f, ino: ino}
	fs.NewNodeFS(root, &fs.Options{})
	return root, api, changes
}

var changingOps = []struct {
	name string
	run  func(ctx context.Context, root *fuseNode) syscall.Errno
}{
	{"Mkdir", func(ctx context.Context, root *fuseNode) syscall.Errno {
		_, e := root.Mkdir(ctx, "new", 0o755, &fuse.EntryOut{})
		return e
	}},
	{"Unlink", func(ctx context.Context, root *fuseNode) syscall.Errno { return root.Unlink(ctx, "doc") }},
	{"Rename", func(ctx context.Context, root *fuseNode) syscall.Errno {
		return root.Rename(ctx, "doc", root, "new", 0)
	}},
}

// A listing that fails before the server was asked to change anything can be tried again.
func TestFuseInterruptedBeforeChangeAnswersEINTR(t *testing.T) {
	for _, op := range changingOps {
		t.Run(op.name, func(t *testing.T) {
			root, api, changes := interruptedTree(t)
			api.childrenErr[api.folders[0].ID] = errRequestCancelled
			if e := op.run(interruptedContext(), root); e != syscall.EINTR {
				t.Errorf("interrupted: errno = %v, want EINTR", e)
			}
			if e := op.run(context.Background(), root); e != syscall.EIO {
				t.Errorf("live: errno = %v, want EIO", e)
			}
			if *changes != 0 {
				t.Errorf("changing calls = %d, want 0", *changes)
			}
		})
	}
}

// The server may have made the change before the request was cancelled, so a retry is not safe.
func TestFuseInterruptedChangeStaysEIO(t *testing.T) {
	for _, op := range changingOps {
		t.Run(op.name, func(t *testing.T) {
			root, _, changes := interruptedTree(t)
			rootEntries(t, root.f, root.ino)
			if e := op.run(interruptedContext(), root); e != syscall.EIO {
				t.Errorf("errno = %v, want EIO", e)
			}
			if *changes != 1 {
				t.Errorf("changing calls = %d, want 1", *changes)
			}
		})
	}
}

// A lookup that was cut off does not say the name is free, so no new file may take it.
func TestFuseInterruptedCreateAnswersEINTR(t *testing.T) {
	root, api, _ := interruptedTree(t)
	api.childrenErr[api.folders[0].ID] = errRequestCancelled
	if _, _, _, e := root.Create(interruptedContext(), "doc", 0, 0o644, &fuse.EntryOut{}); e != syscall.EINTR {
		t.Errorf("errno = %v, want EINTR", e)
	}
	if n := len(root.f.Pending()); n != 0 {
		t.Errorf("pending files = %d, want 0", n)
	}
}
