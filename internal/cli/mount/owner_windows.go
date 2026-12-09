//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import "os"

func checkCacheOwner(os.FileInfo) error {
	// The cache dir sits under the user's profile, whose ACL already limits it.
	return nil
}
