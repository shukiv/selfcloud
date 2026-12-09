//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"syscall"

	"github.com/winfsp/cgofuse/fuse"
)

func toFuse(e syscall.Errno) int {
	if e == 0 {
		return 0
	}
	switch e {
	case syscall.ENOENT:
		return -fuse.ENOENT
	case syscall.EEXIST:
		return -fuse.EEXIST
	case syscall.ENOTEMPTY:
		return -fuse.ENOTEMPTY
	case syscall.ENOTDIR:
		return -fuse.ENOTDIR
	case syscall.EISDIR:
		return -fuse.EISDIR
	case syscall.EACCES:
		return -fuse.EACCES
	case syscall.EPERM:
		return -fuse.EPERM
	case syscall.EROFS:
		return -fuse.EROFS
	case syscall.EINVAL:
		return -fuse.EINVAL
	case syscall.EXDEV:
		return -fuse.EXDEV
	case syscall.ENOSPC:
		return -fuse.ENOSPC
	case syscall.EIO:
		return -fuse.EIO
	case syscall.EBADF:
		return -fuse.EBADF
	case syscall.ENAMETOOLONG:
		return -fuse.ENAMETOOLONG
	case syscall.EBUSY:
		return -fuse.EBUSY
	case syscall.ENOSYS:
		return -fuse.ENOSYS
	default:
		return -fuse.EIO
	}
}
