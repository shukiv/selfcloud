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
	attrs        map[uint64]mount.Attr
	children     map[uint64][]mount.Entry
	lookups      atomic.Int64
	openWrites   atomic.Int64
	creates      atomic.Int64
	lastWriteIno uint64
	lastTruncate bool
	writeData    []byte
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
func (f *fakeWinCore) Open(_ context.Context, ino uint64) (mount.Handle, syscall.Errno) {
	return mount.Handle{ETag: "etag", Size: int64(len(f.writeData))}, 0
}
func (f *fakeWinCore) Read(_ context.Context, _ uint64, _ mount.Handle, off int64, size int) ([]byte, syscall.Errno) {
	if len(f.writeData) > 0 {
		if off >= int64(len(f.writeData)) {
			return nil, 0
		}
		end := int(off) + size
		if end > len(f.writeData) {
			end = len(f.writeData)
		}
		return append([]byte(nil), f.writeData[off:end]...), 0
	}
	return []byte("ok"), 0
}
func (*fakeWinCore) Create(context.Context, uint64, string) (mount.Attr, uint64, syscall.Errno) {
	return mount.Attr{}, 0, 0
}
func (f *fakeWinCore) CreateFlags(_ context.Context, _ uint64, _ string, _ uint32) (mount.Attr, uint64, syscall.Errno) {
	f.creates.Add(1)
	return mount.Attr{Ino: 10}, 8, 0
}
func (f *fakeWinCore) OpenWrite(_ context.Context, ino uint64, trunc bool) (uint64, syscall.Errno) {
	f.openWrites.Add(1)
	f.lastWriteIno, f.lastTruncate = ino, trunc
	if trunc {
		f.writeData = nil
	}
	return 7, 0
}
func (f *fakeWinCore) Write(_ uint64, off int64, data []byte) (int, syscall.Errno) {
	if off > int64(len(f.writeData)) {
		f.writeData = append(f.writeData, make([]byte, off-int64(len(f.writeData)))...)
	}
	end := int(off) + len(data)
	if end > len(f.writeData) {
		f.writeData = append(f.writeData, make([]byte, end-len(f.writeData))...)
	}
	copy(f.writeData[off:], data)
	return len(data), 0
}
func (*fakeWinCore) TruncateHandle(uint64, int64) syscall.Errno               { return 0 }
func (*fakeWinCore) TruncateIno(context.Context, uint64, int64) syscall.Errno { return 0 }
func (*fakeWinCore) Fsync(uint64) syscall.Errno                               { return 0 }
func (*fakeWinCore) Flush(uint64) syscall.Errno                               { return 0 }
func (*fakeWinCore) Release(uint64) syscall.Errno                             { return 0 }
func (*fakeWinCore) Statfs() (uint64, uint64)                                 { return 10, 5 }
func (*fakeWinCore) Mkdir(_ context.Context, _ uint64, _ string) (mount.Attr, syscall.Errno) {
	return mount.Attr{Ino: 11, Dir: true}, 0
}
func (*fakeWinCore) Unlink(context.Context, uint64, string) syscall.Errno { return 0 }
func (*fakeWinCore) Rmdir(context.Context, uint64, string) syscall.Errno  { return 0 }
func (*fakeWinCore) Rename(context.Context, uint64, string, uint64, string, uint32) syscall.Errno {
	return 0
}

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

func TestWinFSReadAfterWriteUsesTheWriteHandleInode(t *testing.T) {
	c := newFakeWinCore()
	fs := NewWinFS(c)
	h, errno := fs.OpenWrite(context.Background(), `/a：b`, false)
	if errno != 0 {
		t.Fatal(errno)
	}
	if n, errno := fs.Write(h, 0, []byte("saved")); errno != 0 || n != 5 {
		t.Fatalf("Write = %d, %v", n, errno)
	}
	got, errno := fs.Read(context.Background(), h, 0, 5)
	if errno != 0 || string(got) != "saved" {
		t.Fatalf("Read after Write = %q, %v", got, errno)
	}
}

func TestWinFSCreateCaseMatchOpensExistingNode(t *testing.T) {
	c := newFakeWinCore()
	c.children[1] = append(c.children[1], mount.Entry{Name: "report.txt", Attr: mount.Attr{Ino: 4}})
	fs := NewWinFS(c)
	attr, _, errno := fs.CreateFlags(context.Background(), "/Report.TXT", uint32(syscall.O_TRUNC))
	if errno != 0 || attr.Ino != 4 {
		t.Fatalf("CreateFlags = %+v, %v", attr, errno)
	}
	if c.creates.Load() != 0 || c.openWrites.Load() != 1 || c.lastWriteIno != 4 || !c.lastTruncate {
		t.Fatalf("create=%d openWrite=%d ino=%d truncate=%v", c.creates.Load(), c.openWrites.Load(), c.lastWriteIno, c.lastTruncate)
	}
}

func TestWinFSCreateExclusiveOverCaseMatchIsEEXIST(t *testing.T) {
	c := newFakeWinCore()
	c.children[1] = append(c.children[1], mount.Entry{Name: "report.txt", Attr: mount.Attr{Ino: 4}})
	fs := NewWinFS(c)
	if _, _, errno := fs.CreateFlags(context.Background(), "/Report.TXT", uint32(syscall.O_CREAT|syscall.O_EXCL)); errno != syscall.EEXIST {
		t.Fatalf("CreateFlags = %v, want EEXIST", errno)
	}
	if c.creates.Load() != 0 || c.openWrites.Load() != 0 {
		t.Fatalf("create=%d openWrite=%d, want neither", c.creates.Load(), c.openWrites.Load())
	}
}
