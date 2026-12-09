//go:build !windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"os"
	"syscall"
)

func lockSpool(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func unlockSpool(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}
