//go:build !windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"errors"
	"os"
	"syscall"
)

func checkCacheOwner(info os.FileInfo) error {
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return errors.New("the cache directory is not owned by this user")
	}
	return nil
}
