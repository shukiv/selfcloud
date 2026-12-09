// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/mount"
)

type fakeWinCore struct {
	attrs    map[uint64]mount.Attr
	children map[uint64][]mount.Entry
	lookups  atomic.Int64
}

func newFakeWinCore() *fakeWinCore {
	return &fakeWinCore{
		attrs: map[uint64]mount.Attr{1: {Ino: 1, Dir: true}, 2: {Ino: 2}, 3: {Ino: 3, Dir: true}, 4: {Ino: 4}},
		children: map[uint64][]mount.Entry{
			1: {{Name: `a:b`, Attr: mount.Attr{Ino: 2}}, {Name: "Folder", Attr: mount.Attr{Ino: 3}}},
			3: {{Name: "leaf", Attr: mount.Attr{Ino: 4}}},
		},
	}
}
func (f *fakeWinCore) Getattr(_ context.Context, ino uint64) (mount.Attr, syscall.Errno) {
	a, ok := f.attrs[ino]
	if !ok {
		return mount.Attr{}, syscall.ENOENT
	}
	return a, 0
}
func (f *fakeWinCore) Lookup(_ context.Context, parent uint64, name string) (mount.Attr, syscall.Errno) {
	f.lookups.Add(1)
	for _, e := range f.children[parent] {
		if e.Name == name {
			return e.Attr, 0
		}
	}
	return mount.Attr{}, syscall.ENOENT
}
func (f *fakeWinCore) Readdir(_ context.Context, ino uint64) ([]mount.Entry, syscall.Errno) {
	if _, ok := f.attrs[ino]; !ok {
		return nil, syscall.ENOENT
	}
	return append([]mount.Entry(nil), f.children[ino]...), 0
}
func (*fakeWinCore) Open(context.Context, uint64) (mount.Handle, syscall.Errno) {
	return mount.Handle{ETag: "etag"}, 0
}
func (*fakeWinCore) Read(context.Context, uint64, mount.Handle, int64, int) ([]byte, syscall.Errno) {
	return []byte("ok"), 0
}
func (*fakeWinCore) Create(context.Context, uint64, string) (mount.Attr, uint64, syscall.Errno) {
	return mount.Attr{}, 0, 0
}
func (*fakeWinCore) CreateFlags(context.Context, uint64, string, uint32) (mount.Attr, uint64, syscall.Errno) {
	return mount.Attr{}, 0, 0
}
func (*fakeWinCore) OpenWrite(context.Context, uint64, bool) (uint64, syscall.Errno) { return 7, 0 }
func (*fakeWinCore) Write(uint64, int64, []byte) (int, syscall.Errno)                { return 0, 0 }
func (*fakeWinCore) TruncateHandle(uint64, int64) syscall.Errno                      { return 0 }
func (*fakeWinCore) TruncateIno(context.Context, uint64, int64) syscall.Errno        { return 0 }
func (*fakeWinCore) Fsync(uint64) syscall.Errno                                      { return 0 }
func (*fakeWinCore) Flush(uint64) syscall.Errno                                      { return 0 }
func (*fakeWinCore) Release(uint64) syscall.Errno                                    { return 0 }
func (*fakeWinCore) Statfs() (uint64, uint64)                                        { return 10, 5 }

func TestWinFSPathWalkAndReaddirEncoding(t *testing.T) {
	c := newFakeWinCore()
	fs := NewWinFS(c)
	a, errno := fs.Lookup(context.Background(), `\a：b`)
	if errno != 0 || a.Ino != 2 {
		t.Fatalf("Lookup = %+v, %v", a, errno)
	}
	if c.lookups.Load() != 1 {
		t.Fatalf("Lookup calls = %d", c.lookups.Load())
	}
	leaf, errno := fs.Lookup(context.Background(), `Folder\leaf`)
	if errno != 0 || leaf.Ino != 4 {
		t.Fatalf("nested Lookup = %+v, %v", leaf, errno)
	}
	entries, errno := fs.Readdir(context.Background(), "/")
	if errno != 0 {
		t.Fatal(errno)
	}
	if entries[0].Name != `a：b` {
		t.Fatalf("encoded entry = %q", entries[0].Name)
	}
}

func TestWinFSCaseInsensitiveFallbackAndUndecodableENOENT(t *testing.T) {
	fs := NewWinFS(newFakeWinCore())
	a, errno := fs.Lookup(context.Background(), `/fOLDER`)
	if errno != 0 || a.Ino != 3 {
		t.Fatalf("case-insensitive Lookup = %+v, %v", a, errno)
	}
	if _, errno = fs.Lookup(context.Background(), `/trailing.`); errno != syscall.ENOENT {
		t.Fatalf("undecodable Lookup errno = %v", errno)
	}
}

func TestWinFSResolvesShortenedNamesFromReaddir(t *testing.T) {
	c := newFakeWinCore()
	long := strings.Repeat("😀", 200)
	c.attrs[9] = mount.Attr{Ino: 9}
	c.children[1] = append(c.children[1], mount.Entry{Name: long, Attr: c.attrs[9]})
	fs := NewWinFS(c)
	a, errno := fs.Lookup(context.Background(), "/"+Encode(long))
	if errno != 0 || a.Ino != 9 {
		t.Fatalf("Lookup shortened name = %+v, %v", a, errno)
	}
}

func TestWinFSErrnoResult(t *testing.T) {
	for _, tc := range []struct {
		in   syscall.Errno
		want int
	}{{0, 0}, {syscall.ENOENT, -2}, {syscall.EACCES, -13}, {syscall.EIO, -5}} {
		if got := ErrnoResult(tc.in); got != tc.want {
			t.Errorf("ErrnoResult(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestWinFSConcurrentHandleTable(t *testing.T) {
	fs := NewWinFS(newFakeWinCore())
	ctx := context.Background()
	const workers, each = 16, 100
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				h, e := fs.Open(ctx, `/a：b`)
				if e != 0 {
					t.Error(e)
					return
				}
				b, e := fs.Read(ctx, h, 0, 2)
				if e != 0 || string(b) != "ok" {
					t.Errorf("Read = %q, %v", b, e)
				}
				if e = fs.Release(h); e != 0 {
					t.Error(e)
				}
			}
		}()
	}
	wg.Wait()
	if len(fs.handles) != 0 {
		t.Fatalf("leaked handles: %d", len(fs.handles))
	}
}
