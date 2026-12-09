// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"strings"
	"sync"
	"syscall"

	"github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/names"
)

// core is the platform-independent mount contract consumed by the Windows path adapter.
// mount.FS satisfies it; gui2b supplies the WinFsp callbacks.
type core interface {
	Getattr(context.Context, uint64) (mount.Attr, syscall.Errno)
	Lookup(context.Context, uint64, string) (mount.Attr, syscall.Errno)
	Readdir(context.Context, uint64) ([]mount.Entry, syscall.Errno)
	Open(context.Context, uint64) (mount.Handle, syscall.Errno)
	Read(context.Context, uint64, mount.Handle, int64, int) ([]byte, syscall.Errno)
	Create(context.Context, uint64, string) (mount.Attr, uint64, syscall.Errno)
	CreateFlags(context.Context, uint64, string, uint32) (mount.Attr, uint64, syscall.Errno)
	Mkdir(context.Context, uint64, string) (mount.Attr, syscall.Errno)
	Unlink(context.Context, uint64, string) syscall.Errno
	Rmdir(context.Context, uint64, string) syscall.Errno
	Rename(context.Context, uint64, string, uint64, string, uint32) syscall.Errno
	OpenWrite(context.Context, uint64, bool) (uint64, syscall.Errno)
	Write(uint64, int64, []byte) (int, syscall.Errno)
	TruncateHandle(uint64, int64) syscall.Errno
	TruncateIno(context.Context, uint64, int64) syscall.Errno
	Fsync(uint64) syscall.Errno
	Flush(uint64) syscall.Errno
	Release(uint64) syscall.Errno
	Statfs() (uint64, uint64)
}

type winHandle struct {
	ino     uint64
	read    mount.Handle
	write   uint64
	isWrite bool
}

// WinFS adapts Windows paths and handles to the inode-based mount core.
type WinFS struct {
	core    core
	mu      sync.RWMutex
	next    uint64
	handles map[uint64]winHandle
}

func NewWinFS(c core) *WinFS { return &WinFS{core: c, handles: make(map[uint64]winHandle)} }

func (w *WinFS) Getattr(ctx context.Context, path string) (mount.Attr, syscall.Errno) {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return mount.Attr{}, errno
	}
	return w.core.Getattr(ctx, ino)
}

func (w *WinFS) Lookup(ctx context.Context, path string) (mount.Attr, syscall.Errno) {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return mount.Attr{}, errno
	}
	return w.core.Getattr(ctx, ino)
}

func (w *WinFS) Readdir(ctx context.Context, path string) ([]mount.Entry, syscall.Errno) {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return nil, errno
	}
	entries, errno := w.core.Readdir(ctx, ino)
	if errno != 0 {
		return nil, errno
	}
	for i := range entries {
		entries[i].Name = Encode(entries[i].Name)
	}
	return entries, 0
}

func (w *WinFS) walk(ctx context.Context, path string) (uint64, syscall.Errno) {
	components := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
	ino := uint64(1) // mount.inoRoot
	for _, display := range components {
		real, ok := Decode(display)
		if !ok {
			// Long-name displays are intentionally shortened; resolve them against the parent listing.
			entries, errno := w.core.Readdir(ctx, ino)
			if errno != 0 {
				return 0, errno
			}
			found := false
			for _, entry := range entries {
				if Encode(entry.Name) == display || names.Key(Encode(entry.Name)) == names.Key(display) {
					real, found = entry.Name, true
					break
				}
			}
			if !found {
				return 0, syscall.ENOENT
			}
		}
		attr, errno := w.core.Lookup(ctx, ino, real)
		if errno == 0 {
			ino = attr.Ino
			continue
		}
		if errno != syscall.ENOENT {
			return 0, errno
		}
		entries, readErr := w.core.Readdir(ctx, ino)
		if readErr != 0 {
			return 0, readErr
		}
		key := names.Key(real)
		found := false
		for _, entry := range entries {
			if names.Key(entry.Name) == key {
				ino, found = entry.Attr.Ino, true
				break
			}
		}
		if !found {
			return 0, syscall.ENOENT
		}
	}
	return ino, 0
}

func (w *WinFS) Open(ctx context.Context, path string) (uint64, syscall.Errno) {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return 0, errno
	}
	h, errno := w.core.Open(ctx, ino)
	if errno != 0 {
		return 0, errno
	}
	return w.addHandle(winHandle{ino: ino, read: h}), 0
}

func (w *WinFS) Read(ctx context.Context, handle uint64, off int64, size int) ([]byte, syscall.Errno) {
	h, ok := w.getHandle(handle)
	if !ok {
		return nil, syscall.EBADF
	}
	return w.core.Read(ctx, h.ino, h.read, off, size)
}

func (w *WinFS) Create(ctx context.Context, path string) (mount.Attr, uint64, syscall.Errno) {
	return w.CreateFlags(ctx, path, 0)
}

func (w *WinFS) CreateFlags(ctx context.Context, path string, flags uint32) (mount.Attr, uint64, syscall.Errno) {
	parent, name, errno := w.parent(ctx, path)
	if errno != 0 {
		return mount.Attr{}, 0, errno
	}
	attr, errno := w.core.Lookup(ctx, parent, name)
	if errno == syscall.ENOENT {
		entries, readErr := w.core.Readdir(ctx, parent)
		if readErr != 0 {
			return mount.Attr{}, 0, readErr
		}
		key := names.Key(name)
		for _, entry := range entries {
			if names.Key(entry.Name) == key {
				attr, errno = entry.Attr, 0
				break
			}
		}
	}
	if errno == 0 {
		if flags&uint32(syscall.O_EXCL) != 0 {
			return mount.Attr{}, 0, syscall.EEXIST
		}
		inner, openErr := w.core.OpenWrite(ctx, attr.Ino, flags&uint32(syscall.O_TRUNC) != 0)
		if openErr != 0 {
			return mount.Attr{}, 0, openErr
		}
		read, readErr := w.core.Open(ctx, attr.Ino)
		if readErr != 0 {
			_ = w.core.Release(inner)
			return mount.Attr{}, 0, readErr
		}
		return attr, w.addHandle(winHandle{ino: attr.Ino, read: read, write: inner, isWrite: true}), 0
	}
	if errno != syscall.ENOENT {
		return mount.Attr{}, 0, errno
	}
	attr, inner, errno := w.core.CreateFlags(ctx, parent, name, flags)
	if errno != 0 {
		return mount.Attr{}, 0, errno
	}
	read, errno := w.core.Open(ctx, attr.Ino)
	if errno != 0 {
		_ = w.core.Release(inner)
		return mount.Attr{}, 0, errno
	}
	return attr, w.addHandle(winHandle{ino: attr.Ino, read: read, write: inner, isWrite: true}), 0
}

func (w *WinFS) OpenWrite(ctx context.Context, path string, trunc bool) (uint64, syscall.Errno) {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return 0, errno
	}
	inner, errno := w.core.OpenWrite(ctx, ino, trunc)
	if errno != 0 {
		return 0, errno
	}
	read, errno := w.core.Open(ctx, ino)
	if errno != 0 {
		_ = w.core.Release(inner)
		return 0, errno
	}
	return w.addHandle(winHandle{ino: ino, read: read, write: inner, isWrite: true}), 0
}

func (w *WinFS) Write(handle uint64, off int64, data []byte) (int, syscall.Errno) {
	h, ok := w.getHandle(handle)
	if !ok || !h.isWrite {
		return 0, syscall.EBADF
	}
	return w.core.Write(h.write, off, data)
}
func (w *WinFS) TruncateHandle(handle uint64, size int64) syscall.Errno {
	h, ok := w.getHandle(handle)
	if !ok || !h.isWrite {
		return syscall.EBADF
	}
	return w.core.TruncateHandle(h.write, size)
}
func (w *WinFS) TruncateIno(ctx context.Context, path string, size int64) syscall.Errno {
	ino, errno := w.walk(ctx, path)
	if errno != 0 {
		return errno
	}
	return w.core.TruncateIno(ctx, ino, size)
}
func (w *WinFS) Fsync(handle uint64) syscall.Errno {
	h, ok := w.getHandle(handle)
	if !ok || !h.isWrite {
		return syscall.EBADF
	}
	return w.core.Fsync(h.write)
}
func (w *WinFS) Flush(handle uint64) syscall.Errno {
	h, ok := w.getHandle(handle)
	if !ok {
		return syscall.EBADF
	}
	if !h.isWrite {
		return 0
	}
	return w.core.Flush(h.write)
}
func (w *WinFS) Release(handle uint64) syscall.Errno {
	w.mu.Lock()
	h, ok := w.handles[handle]
	if ok {
		delete(w.handles, handle)
	}
	w.mu.Unlock()
	if !ok {
		return syscall.EBADF
	}
	if h.isWrite {
		return w.core.Release(h.write)
	}
	return 0
}
func (w *WinFS) Statfs() (uint64, uint64) { return w.core.Statfs() }

func (w *WinFS) Mkdir(ctx context.Context, path string) (mount.Attr, syscall.Errno) {
	parent, name, errno := w.parent(ctx, path)
	if errno != 0 {
		return mount.Attr{}, errno
	}
	return w.core.Mkdir(ctx, parent, name)
}

func (w *WinFS) Unlink(ctx context.Context, path string) syscall.Errno {
	parent, name, errno := w.parent(ctx, path)
	if errno != 0 {
		return errno
	}
	return w.core.Unlink(ctx, parent, name)
}

func (w *WinFS) Rmdir(ctx context.Context, path string) syscall.Errno {
	parent, name, errno := w.parent(ctx, path)
	if errno != 0 {
		return errno
	}
	return w.core.Rmdir(ctx, parent, name)
}

func (w *WinFS) Rename(ctx context.Context, oldpath, newpath string) syscall.Errno {
	oldParent, oldName, errno := w.parent(ctx, oldpath)
	if errno != 0 {
		return errno
	}
	newParent, newName, errno := w.parent(ctx, newpath)
	if errno != 0 {
		return errno
	}
	// WinFsp's fsp_fuse_intf_Rename (src/dll/fuse/fuse_intf.c) answers STATUS_OBJECT_NAME_COLLISION for an existing target
	// unless the caller asked to replace, and never replaces a directory, before it calls rename; so flags 0 (replace) is right.
	return w.core.Rename(ctx, oldParent, oldName, newParent, newName, 0)
}

func (w *WinFS) parent(ctx context.Context, path string) (uint64, string, syscall.Errno) {
	clean := strings.TrimRight(path, `/\\`)
	i := strings.LastIndexAny(clean, `/\\`)
	parentPath, display := "", clean
	if i >= 0 {
		parentPath, display = clean[:i], clean[i+1:]
	}
	if display == "" {
		return 0, "", syscall.ENOENT
	}
	real, ok := Decode(display)
	if !ok {
		return 0, "", syscall.ENOENT
	}
	parent, errno := w.walk(ctx, parentPath)
	return parent, real, errno
}

func (w *WinFS) addHandle(h winHandle) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.next++
	if w.next == 0 {
		w.next++
	}
	w.handles[w.next] = h
	return w.next
}
func (w *WinFS) getHandle(id uint64) (winHandle, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	h, ok := w.handles[id]
	return h, ok
}
