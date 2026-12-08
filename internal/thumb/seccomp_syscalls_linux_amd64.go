// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && amd64

package thumb

import "golang.org/x/sys/unix"

func openSyscallFilters() []unix.SockFilter {
	program := openFlagsFilter(unix.SYS_OPEN, 16)
	return append(program,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: unix.SYS_CREAT},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
	)
}
