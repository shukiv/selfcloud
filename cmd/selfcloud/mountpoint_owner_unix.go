//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"syscall"
)

func mountpointOwnedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid())
}
