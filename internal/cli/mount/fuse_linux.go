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

// Server is a mounted read-only tree.
type Server struct {
	srv *fuse.Server
}

// MountFUSE mounts f read-only at dir and serves it until Unmount. It returns once the kernel has accepted the mount.
func MountFUSE(f *FS, dir string) (*Server, error) {
	if err := checkFUSE(); err != nil {
		return nil, err
	}
	oneSecond := time.Second
	noTime := time.Duration(0)
	srv, err := fs.Mount(dir, &fuseNode{f: f, ino: inoRoot}, &fs.Options{
		MountOptions: fuse.MountOptions{
			Options: []string{"ro"},
			FsName:  "selfcloud",
			Name:    "selfcloud",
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
	f   *FS
	ino uint64
	h   Handle
}

var (
	_ fs.NodeGetattrer = (*fuseNode)(nil)
	_ fs.NodeLookuper  = (*fuseNode)(nil)
	_ fs.NodeReaddirer = (*fuseNode)(nil)
	_ fs.NodeOpener    = (*fuseNode)(nil)
	_ fs.NodeStatfser  = (*fuseNode)(nil)
	_ fs.FileReader    = (*fuseHandle)(nil)
)

func (n *fuseNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	attr, errno := n.f.Getattr(ctx, n.ino)
	if errno != 0 {
		return errno
	}
	fillAttr(&out.Attr, attr)
	return 0
}

func (n *fuseNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	attr, errno := n.f.Lookup(ctx, n.ino, name)
	if errno != 0 {
		return nil, errno
	}
	fillAttr(&out.Attr, attr)
	return n.NewInode(ctx, &fuseNode{f: n.f, ino: attr.Ino}, stableAttr(attr)), 0
}

func (n *fuseNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, errno := n.f.Readdir(ctx, n.ino)
	if errno != 0 {
		return nil, errno
	}
	list := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		list = append(list, fuse.DirEntry{Name: e.Name, Ino: e.Attr.Ino, Mode: modeOf(e.Attr)})
	}
	return fs.NewListDirStream(list), 0
}

func (n *fuseNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(uint32(syscall.O_WRONLY)|uint32(syscall.O_RDWR)|uint32(syscall.O_TRUNC)) != 0 {
		return nil, 0, syscall.EROFS
	}
	h, errno := n.f.Open(ctx, n.ino)
	if errno != 0 {
		return nil, 0, errno
	}
	return &fuseHandle{f: n.f, ino: n.ino, h: h}, 0, 0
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
	data, errno := h.f.Read(ctx, h.ino, h.h, off, len(dest))
	if errno != 0 {
		return nil, errno
	}
	return fuse.ReadResultData(data), 0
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
func fillAttr(out *fuse.Attr, a Attr) {
	out.Ino = a.Ino
	size := max(a.Size, 0)
	out.Size = uint64(size)
	if out.Size > 0 {
		out.Blocks = (out.Size + 511) / 512
	}
	out.Blksize = statfsBlockSize
	if a.Dir {
		out.Mode = uint32(syscall.S_IFDIR) | 0555
		out.Nlink = 2
	} else {
		out.Mode = uint32(syscall.S_IFREG) | 0444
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
