//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"syscall"
	"testing"

	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows"
)

func TestToFuseErrnoTable(t *testing.T) {
	tests := []struct {
		name string
		in   syscall.Errno
		want int
	}{
		{"zero", 0, 0},
		{"ENOENT", syscall.ENOENT, -fuse.ENOENT},
		{"EEXIST", syscall.EEXIST, -fuse.EEXIST},
		{"ENOTEMPTY", syscall.ENOTEMPTY, -fuse.ENOTEMPTY},
		{"ENOTDIR", syscall.ENOTDIR, -fuse.ENOTDIR},
		{"EISDIR", syscall.EISDIR, -fuse.EISDIR},
		{"EACCES", syscall.EACCES, -fuse.EACCES},
		{"EPERM", syscall.EPERM, -fuse.EPERM},
		{"EROFS", syscall.EROFS, -fuse.EROFS},
		{"EINTR", syscall.EINTR, -fuse.EINTR},
		{"EINVAL", syscall.EINVAL, -fuse.EINVAL},
		{"EXDEV", syscall.EXDEV, -fuse.EXDEV},
		{"ENOSPC", syscall.ENOSPC, -fuse.ENOSPC},
		{"EIO", syscall.EIO, -fuse.EIO},
		{"EBADF", syscall.EBADF, -fuse.EBADF},
		{"ENAMETOOLONG", syscall.ENAMETOOLONG, -fuse.ENAMETOOLONG},
		{"EBUSY", syscall.EBUSY, -fuse.EBUSY},
		{"ENOSYS", syscall.ENOSYS, -fuse.ENOSYS},
		{"EDQUOT", syscall.EDQUOT, -fuse.ENOSPC},
		{"EFBIG", syscall.EFBIG, -fuse.EFBIG},
		{"ENOTSUP", syscall.ENOTSUP, -fuse.ENOTSUP},
		{"EWOULDBLOCK", syscall.EWOULDBLOCK, -fuse.EIO},
		{"ERROR_DISK_FULL", windows.ERROR_DISK_FULL, -fuse.ENOSPC},
		{"ERROR_HANDLE_DISK_FULL", windows.ERROR_HANDLE_DISK_FULL, -fuse.ENOSPC},
		{"unknown", syscall.Errno(0xffff), -fuse.EIO},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toFuse(tt.in); got != tt.want {
				t.Fatalf("toFuse(%v) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

// TestToFuseCoversCoreErrnos: no errno the mount core returns falls to the default, except where EIO is meant.
func TestToFuseCoversCoreErrnos(t *testing.T) {
	for name, e := range coreErrnos {
		if name == "EIO" || name == "EWOULDBLOCK" {
			continue
		}
		if toFuse(e) == -fuse.EIO {
			t.Errorf("syscall.%s maps to -fuse.EIO", name)
		}
	}
}
