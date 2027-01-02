//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// Server is a mounted tree.
type Server struct {
	srv *fuse.Server
}

// MountFUSE mounts f at dir and serves it until Unmount. It returns once the kernel has accepted the mount.
func MountFUSE(f *FS, dir string) (*Server, error) {
	if err := checkFUSE(); err != nil {
		return nil, err
	}
	oneSecond := time.Second
	noTime := time.Duration(0)
	mountOptions := fuseMountOptions(f.o.ReadOnly)
	srv, err := fs.Mount(dir, &fuseNode{f: f, ino: inoRoot}, &fs.Options{
		MountOptions: fuse.MountOptions{
			Options: mountOptions,
			FsName:  "selfcloud",
			Name:    "selfcloud",
			// Without this the kernel strips O_TRUNC from OPEN and sends a separate SETATTR size 0, so the open
			// would copy the whole old file into the spool before the cut.
			ExtraCapabilities: fuse.CAP_ATOMIC_O_TRUNC,
		},
		EntryTimeout:    &oneSecond,
		AttrTimeout:     &oneSecond,
		NegativeTimeout: &noTime,
		UID:             uint32(os.Getuid()),
		GID:             uint32(os.Getgid()),
	})
	if err != nil {
		return nil, err
	}
	return &Server{srv: srv}, nil
}

// Wait waits for the mount to end.
func (s *Server) Wait() { s.srv.Wait() }

// Unmount unmounts the tree. It returns an error while a program still uses the mount.
func (s *Server) Unmount() error { return s.srv.Unmount() }

// checkFUSE names what is missing when the system cannot mount FUSE.
func checkFUSE() error {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		return fmt.Errorf("selfcloud mount needs /dev/fuse: %w (in Docker, pass --device /dev/fuse --cap-add SYS_ADMIN)", err)
	}
	for _, tool := range []string{"fusermount3", "fusermount"} {
		if _, err := exec.LookPath(tool); err == nil {
			return nil
		}
	}
	return errors.New("selfcloud mount needs fusermount3 or fusermount (install the fuse3 package; in Docker, pass --device /dev/fuse --cap-add SYS_ADMIN)")
}

// fuseNode is one inode of the tree: the root, a space, a directory, or a file.
type fuseNode struct {
	fs.Inode
	f   *FS
	ino uint64
}

// fuseHandle is an open file pinned at its version and size.
type fuseHandle struct {
	f           *FS
	ino         uint64
	h           Handle
	writeHandle uint64
}

var (
	_ fs.NodeGetattrer = (*fuseNode)(nil)
	_ fs.NodeLookuper  = (*fuseNode)(nil)
	_ fs.NodeReaddirer = (*fuseNode)(nil)
	_ fs.NodeOpener    = (*fuseNode)(nil)
	_ fs.NodeStatfser  = (*fuseNode)(nil)
	_ fs.FileReader    = (*fuseHandle)(nil)
	_ fs.NodeCreater   = (*fuseNode)(nil)
	_ fs.NodeSetattrer = (*fuseNode)(nil)
	_ fs.FileWriter    = (*fuseHandle)(nil)
	_ fs.FileFlusher   = (*fuseHandle)(nil)
	_ fs.FileFsyncer   = (*fuseHandle)(nil)
	_ fs.FileReleaser  = (*fuseHandle)(nil)
	_ fs.NodeMkdirer   = (*fuseNode)(nil)
	_ fs.NodeUnlinker  = (*fuseNode)(nil)
	_ fs.NodeRmdirer   = (*fuseNode)(nil)
	_ fs.NodeRenamer   = (*fuseNode)(nil)
	_ fs.NodeSymlinker = (*fuseNode)(nil)
	_ fs.NodeLinker    = (*fuseNode)(nil)
)

// interrupted answers EINTR for a request that failed after the kernel interrupted it. go-fuse ends ctx when the calling
// thread gets a signal and says an honored interrupt is answered with EINTR; Go programs under load get such interrupts
// from the runtime's preemption signals, and the os package retries EINTR where an EIO would reach the caller.
//
// Use it only where a retry is safe: the request changed nothing on the server, or repeating it gives the same result.
// Create, Mkdir, Unlink, Rmdir and Rename pass the tree's errno on as it is: only the tree knows whether the request
// failed before the server was asked to change anything (see beforeChange). Flush, Release and Fsync never answer EINTR:
// close(2) closes the descriptor even then, and a write that was not made durable must stay an error.
func interrupted(ctx context.Context, e syscall.Errno) syscall.Errno {
	if e != 0 && ctx.Err() != nil {
		return syscall.EINTR
	}
	return e
}

func (n *fuseNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	attr, errno := n.f.Getattr(ctx, n.ino)
	if errno != 0 {
		return interrupted(ctx, errno)
	}
	fillAttr(&out.Attr, attr, n.f.o.ReadOnly)
	return 0
}

func (n *fuseNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	attr, errno := n.f.Lookup(ctx, n.ino, name)
	if errno != 0 {
		return nil, interrupted(ctx, errno)
	}
	fillAttr(&out.Attr, attr, n.f.o.ReadOnly)
	return n.NewInode(ctx, &fuseNode{f: n.f, ino: attr.Ino}, stableAttr(attr)), 0
}

func (n *fuseNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, errno := n.f.Readdir(ctx, n.ino)
	if errno != 0 {
		return nil, interrupted(ctx, errno)
	}
	list := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		list = append(list, fuse.DirEntry{Name: e.Name, Ino: e.Attr.Ino, Mode: modeOf(e.Attr)})
	}
	return fs.NewListDirStream(list), 0
}

func (n *fuseNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if writeOpenRequested(flags) {
		h, errno := n.f.OpenWrite(ctx, n.ino, flags&uint32(syscall.O_TRUNC) != 0)
		if errno != 0 {
			return nil, 0, interrupted(ctx, errno)
		}
		return &fuseHandle{f: n.f, ino: n.ino, writeHandle: h}, 0, 0
	}
	h, errno := n.f.Open(ctx, n.ino)
	if errno != 0 {
		return nil, 0, interrupted(ctx, errno)
	}
	return &fuseHandle{f: n.f, ino: n.ino, h: h}, 0, 0
}

func fuseMountOptions(readOnly bool) []string {
	if readOnly {
		return []string{"ro"}
	}
	return nil
}
func writeOpenRequested(flags uint32) bool {
	return flags&(uint32(syscall.O_WRONLY)|uint32(syscall.O_RDWR)|uint32(syscall.O_TRUNC)) != 0
}

func (n *fuseNode) Create(ctx context.Context, name string, flags, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	a, h, errno := n.f.CreateFlags(ctx, n.ino, name, flags)
	if errno != 0 {
		return nil, nil, 0, errno
	}
	fillAttr(&out.Attr, a, n.f.o.ReadOnly)
	return n.NewInode(ctx, &fuseNode{f: n.f, ino: a.Ino}, stableAttr(a)), &fuseHandle{f: n.f, ino: a.Ino, writeHandle: h}, 0, 0
}
func (n *fuseNode) Setattr(ctx context.Context, fh fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if size, ok := in.GetSize(); ok {
		h, ok := fh.(*fuseHandle)
		truncateTarget := n.ino
		if ok && h.writeHandle != 0 {
			truncateTarget = h.writeHandle
		} else if n.f.o.ReadOnly {
			return syscall.EROFS
		}
		var e syscall.Errno
		if ok && h.writeHandle != 0 {
			e = n.f.TruncateHandle(truncateTarget, int64(size))
		} else {
			e = n.f.TruncateIno(ctx, truncateTarget, int64(size))
		}
		if e != 0 {
			return interrupted(ctx, e)
		}
	}
	a, e := n.f.Getattr(ctx, n.ino)
	if e == 0 {
		fillAttr(&out.Attr, a, n.f.o.ReadOnly)
	}
	return interrupted(ctx, e)
}
func (n *fuseNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	a, errno := n.f.Mkdir(ctx, n.ino, name)
	if errno != 0 {
		return nil, errno
	}
	fillAttr(&out.Attr, a, n.f.o.ReadOnly)
	return n.NewInode(ctx, &fuseNode{f: n.f, ino: a.Ino}, stableAttr(a)), 0
}
func (n *fuseNode) Unlink(ctx context.Context, name string) syscall.Errno {
	return n.f.Unlink(ctx, n.ino, name)
}
func (n *fuseNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	return n.f.Rmdir(ctx, n.ino, name)
}
func (n *fuseNode) Rename(ctx context.Context, oldName string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	parent, ok := newParent.EmbeddedInode().Operations().(*fuseNode)
	if !ok {
		return syscall.EINVAL
	}
	return n.f.Rename(ctx, n.ino, oldName, parent.ino, newName, flags)
}
func (n *fuseNode) Symlink(context.Context, string, string, *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	return nil, n.namespaceErrno()
}
func (n *fuseNode) Link(context.Context, fs.InodeEmbedder, string, *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	return nil, n.namespaceErrno()
}
func (n *fuseNode) namespaceErrno() syscall.Errno {
	if n.f.o.ReadOnly {
		return syscall.EROFS
	}
	return syscall.ENOTSUP
}

func (n *fuseNode) Statfs(ctx context.Context, out *fuse.StatfsOut) syscall.Errno {
	total, free := n.f.Statfs()
	out.Bsize = statfsBlockSize
	out.Frsize = statfsBlockSize
	out.Blocks = total / statfsBlockSize
	out.Bfree = free / statfsBlockSize
	out.Bavail = free / statfsBlockSize
	out.NameLen = 255
	return 0
}

func (h *fuseHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if h.writeHandle != 0 {
		fh, e := h.f.Open(ctx, h.ino)
		if e != 0 {
			return nil, interrupted(ctx, e)
		}
		data, e := h.f.Read(ctx, h.ino, fh, off, len(dest))
		if e != 0 {
			return nil, interrupted(ctx, e)
		}
		return fuse.ReadResultData(data), 0
	}
	data, errno := h.f.Read(ctx, h.ino, h.h, off, len(dest))
	if errno != 0 {
		return nil, interrupted(ctx, errno)
	}
	return fuse.ReadResultData(data), 0
}
func (h *fuseHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	if h.writeHandle == 0 {
		return 0, syscall.EROFS
	}
	n, e := h.f.Write(h.writeHandle, off, data)
	return uint32(n), e
}
func (h *fuseHandle) Flush(context.Context) syscall.Errno {
	if h.writeHandle == 0 {
		return 0
	}
	return h.f.Flush(h.writeHandle)
}
func (h *fuseHandle) Fsync(context.Context, uint32) syscall.Errno {
	if h.writeHandle == 0 {
		return 0
	}
	return h.f.Fsync(h.writeHandle)
}
func (h *fuseHandle) Release(context.Context) syscall.Errno {
	if h.writeHandle == 0 {
		return 0
	}
	return h.f.Release(h.writeHandle)
}

// modeOf is the file type part of a StableAttr. The bridge adds the permissions Getattr returns.
func modeOf(a Attr) uint32 {
	if a.Dir {
		return syscall.S_IFDIR
	}
	return syscall.S_IFREG
}

func stableAttr(a Attr) fs.StableAttr {
	return fs.StableAttr{Mode: modeOf(a), Ino: a.Ino}
}

// fillAttr copies the tree's attributes into a FUSE attr. The mount is read-only, so the modes are 0555 and 0444.
func fillAttr(out *fuse.Attr, a Attr, readOnly bool) {
	out.Ino = a.Ino
	size := max(a.Size, 0)
	out.Size = uint64(size)
	if out.Size > 0 {
		out.Blocks = (out.Size + 511) / 512
	}
	out.Blksize = statfsBlockSize
	if a.Dir {
		mode := uint32(0755)
		if readOnly {
			mode = 0555
		}
		out.Mode = uint32(syscall.S_IFDIR) | mode
		out.Nlink = 2
	} else {
		mode := uint32(0644)
		if readOnly {
			mode = 0444
		}
		out.Mode = uint32(syscall.S_IFREG) | mode
		out.Nlink = 1
	}
	if a.Mtime.IsZero() {
		return
	}
	unix := a.Mtime.Unix()
	if unix < 0 {
		unix = 0
	}
	sec, nsec := uint64(unix), uint32(a.Mtime.Nanosecond())
	out.Atime, out.Atimensec = sec, nsec
	out.Mtime, out.Mtimensec = sec, nsec
	out.Ctime, out.Ctimensec = sec, nsec
}
