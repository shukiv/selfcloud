//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"syscall"
	"testing"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/winfsp/cgofuse/fuse"
)

// TestSysFlagsMapsCgofuseBits: cgofuse's O_* values differ from Go's on Windows, so each bit is mapped by name.
func TestSysFlagsMapsCgofuseBits(t *testing.T) {
	tests := []struct {
		name string
		in   int
		want int
	}{
		{"read", fuse.O_RDONLY, syscall.O_RDONLY},
		{"write", fuse.O_WRONLY, syscall.O_WRONLY},
		{"read write", fuse.O_RDWR, syscall.O_RDWR},
		{"create exclusive", fuse.O_RDWR | fuse.O_CREAT | fuse.O_EXCL, syscall.O_RDWR | syscall.O_CREAT | syscall.O_EXCL},
		{"truncate", fuse.O_WRONLY | fuse.O_TRUNC, syscall.O_WRONLY | syscall.O_TRUNC},
		{"append", fuse.O_WRONLY | fuse.O_APPEND, syscall.O_WRONLY | syscall.O_APPEND},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sysFlags(tt.in); got != uint32(tt.want) {
				t.Fatalf("sysFlags(%#x) = %#x, want %#x", tt.in, got, tt.want)
			}
		})
	}
	if sysFlags(fuse.O_EXCL)&uint32(syscall.O_APPEND) != 0 {
		t.Fatal("fuse.O_EXCL became syscall.O_APPEND")
	}
}

// TestFillWinStatIsOwnerOnly: WinFsp grants Everyone what the "other" bits allow, so group and other bits stay 0.
func TestFillWinStatIsOwnerOnly(t *testing.T) {
	for _, tt := range []struct {
		attr climount.Attr
		want uint32
	}{
		{climount.Attr{Dir: true}, fuse.S_IFDIR | 0700},
		{climount.Attr{Size: 5}, fuse.S_IFREG | 0600},
	} {
		var stat fuse.Stat_t
		fillWinStat(&stat, tt.attr)
		if stat.Mode != tt.want || stat.Mode&0077 != 0 {
			t.Fatalf("fillWinStat(%+v) mode %o, want %o", tt.attr, stat.Mode, tt.want)
		}
	}
}
