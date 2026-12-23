// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/shukiv/selfcloud/internal/cli/mount"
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

// WinFS adapts Windows paths and handles to the inode-based mount core. Its case-insensitive
// fallback follows a Windows-style per-character upper-case comparison (winSameName), not the
// server's names.Key.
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

// winSameName reports whether Windows treats a and b as the same name: equal, or the same length
// in runes with each pair equal after simple upper-casing. No normalisation or multi-rune folding;
// runes above U+FFFF (a surrogate pair in UTF-16) must match exactly. The mapping is Go's simple
// upper-case mapping, close to Windows' upcase table but not identical for every character.
func winSameName(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) != len(rb) {
		return false
	}
	for i, x := range ra {
		y := rb[i]
		if x == y {
			continue
		}
		if x > 0xFFFF || y > 0xFFFF || unicode.ToUpper(x) != unicode.ToUpper(y) {
			return false
		}
	}
	return true
}

// resolveExisting returns the attr and the real name of the entry that name denotes in parent:
// the exact name if the core knows it, else the listing entry that winSameName matches.
func (w *WinFS) resolveExisting(ctx context.Context, parent uint64, name string) (mount.Attr, string, syscall.Errno) {
	attr, errno := w.core.Lookup(ctx, parent, name)
	if errno == 0 {
		return attr, name, 0
	}
	if errno != syscall.ENOENT {
		return mount.Attr{}, "", errno
	}
	entries, errno := w.core.Readdir(ctx, parent)
	if errno != 0 {
		return mount.Attr{}, "", errno
	}
	for _, entry := range entries {
		if winSameName(entry.Name, name) {
			return entry.Attr, entry.Name, 0
		}
	}
	return mount.Attr{}, "", syscall.ENOENT
}

func (w *WinFS) walk(ctx context.Context, path string) (uint64, syscall.Errno) {
	components := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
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
				if winSameName(Encode(entry.Name), display) {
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
		found := false
		for _, entry := range entries {
			if winSameName(entry.Name, real) {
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
		for _, entry := range entries {
			if winSameName(entry.Name, name) {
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
	_, name, errno = w.resolveExisting(ctx, parent, name)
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
	_, name, errno = w.resolveExisting(ctx, parent, name)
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
	src, oldName, errno := w.resolveExisting(ctx, oldParent, oldName)
	if errno != 0 {
		return errno
	}
	// A destination that names another existing entry keeps that entry's real name, so a replace
	// lands on it; the source itself (case-only rename) or no match keeps the name as given.
	entries, errno := w.core.Readdir(ctx, newParent)
	if errno != 0 {
		return errno
	}
	exact := false
	for _, entry := range entries {
		if entry.Name == newName {
			exact = true
			break
		}
	}
	if !exact {
		for _, entry := range entries {
			if entry.Attr.Ino != src.Ino && winSameName(entry.Name, newName) {
				newName = entry.Name
				break
			}
		}
	}
	// WinFsp's fsp_fuse_intf_Rename (src/dll/fuse/fuse_intf.c) answers STATUS_OBJECT_NAME_COLLISION for an existing target
	// unless the caller asked to replace, and never replaces a directory, before it calls rename; so flags 0 (replace) is right.
	return w.core.Rename(ctx, oldParent, oldName, newParent, newName, 0)
}

func (w *WinFS) parent(ctx context.Context, path string) (uint64, string, syscall.Errno) {
	clean := strings.TrimRight(path, "/")
	i := strings.LastIndex(clean, "/")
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
