//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func lockSpool(file *os.File) error {
	var overlapped windows.Overlapped
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if err == windows.ERROR_LOCK_VIOLATION {
		return syscall.EWOULDBLOCK
	}
	return err
}

func unlockSpool(file *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &overlapped)
}
