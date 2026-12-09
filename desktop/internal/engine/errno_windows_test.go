//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"syscall"
	"testing"

	"github.com/winfsp/cgofuse/fuse"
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
		{"EINVAL", syscall.EINVAL, -fuse.EINVAL},
		{"EXDEV", syscall.EXDEV, -fuse.EXDEV},
		{"ENOSPC", syscall.ENOSPC, -fuse.ENOSPC},
		{"EIO", syscall.EIO, -fuse.EIO},
		{"EBADF", syscall.EBADF, -fuse.EBADF},
		{"ENAMETOOLONG", syscall.ENAMETOOLONG, -fuse.ENAMETOOLONG},
		{"EBUSY", syscall.EBUSY, -fuse.EBUSY},
		{"ENOSYS", syscall.ENOSYS, -fuse.ENOSYS},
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
