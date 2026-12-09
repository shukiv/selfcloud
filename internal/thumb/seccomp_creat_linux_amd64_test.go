// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && amd64

package thumb

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

func checkCreat(path string) error {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	fd, _, errno := unix.Syscall(unix.SYS_CREAT, uintptr(unsafe.Pointer(name)), 0o600, 0)
	runtime.KeepAlive(name)
	if errno == 0 {
		_ = unix.Close(int(fd))
		return nil
	}
	return errno
}

func openWithTrunc(path string) error {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	r1, _, errno := unix.Syscall(unix.SYS_OPEN, uintptr(unsafe.Pointer(name)), unix.O_RDONLY|unix.O_TRUNC, 0)
	runtime.KeepAlive(name)
	if errno == 0 {
		_ = unix.Close(int(r1))
	}
	return errno
}

func openPlain(path string) error {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	fd, _, errno := unix.Syscall(unix.SYS_OPEN, uintptr(unsafe.Pointer(name)), unix.O_RDONLY, 0)
	runtime.KeepAlive(name)
	if errno == 0 {
		_ = unix.Close(int(fd))
		return nil
	}
	return errno
}
