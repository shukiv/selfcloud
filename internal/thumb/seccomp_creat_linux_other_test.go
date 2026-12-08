// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && !amd64

package thumb

import "golang.org/x/sys/unix"

func checkCreat(string) error { return nil }
func openWithTrunc(path string) error {
	fd, err := unix.Openat(unix.AT_FDCWD, path, unix.O_RDONLY|unix.O_TRUNC, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}

func openPlain(path string) error {
	fd, err := unix.Openat(unix.AT_FDCWD, path, unix.O_RDONLY, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}
