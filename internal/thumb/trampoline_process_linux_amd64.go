// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && amd64

package thumb

import "golang.org/x/sys/unix"

func trampolineForkVforkSyscalls() []uint32 {
	return []uint32{unix.SYS_FORK, unix.SYS_VFORK}
}
