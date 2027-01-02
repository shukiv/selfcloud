//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"syscall"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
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
	case syscall.EINTR:
		return -fuse.EINTR
	case syscall.EINVAL:
		return -fuse.EINVAL
	case syscall.EXDEV:
		return -fuse.EXDEV
	// WinFsp has no EDQUOT; a full spool quota or local disk reads as "disk full".
	case syscall.ENOSPC, syscall.EDQUOT, windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL:
		return -fuse.ENOSPC
	case syscall.EFBIG:
		return -fuse.EFBIG
	case syscall.ENOTSUP:
		return -fuse.ENOTSUP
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
