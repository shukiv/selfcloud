// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// coreErrnos is every syscall.E* the mount core returns. errno_windows_test.go checks each maps to its FUSE value.
var coreErrnos = map[string]syscall.Errno{
	"EACCES": syscall.EACCES, "EBADF": syscall.EBADF, "EDQUOT": syscall.EDQUOT, "EEXIST": syscall.EEXIST,
	"EFBIG": syscall.EFBIG, "EINTR": syscall.EINTR, "EINVAL": syscall.EINVAL, "EIO": syscall.EIO, "EISDIR": syscall.EISDIR,
	"ENOENT": syscall.ENOENT, "ENOSPC": syscall.ENOSPC, "ENOTDIR": syscall.ENOTDIR, "ENOTEMPTY": syscall.ENOTEMPTY,
	"ENOTSUP": syscall.ENOTSUP, "EPERM": syscall.EPERM, "EROFS": syscall.EROFS, "EWOULDBLOCK": syscall.EWOULDBLOCK,
	"EXDEV": syscall.EXDEV,
}

// TestCoreErrnosAreListed: a new errno in the mount core must be added to coreErrnos, and so to the Windows table.
func TestCoreErrnosAreListed(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "internal", "cli", "mount", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("mount core sources: %v (%d files)", err, len(files))
	}
	use := regexp.MustCompile(`syscall\.(E[A-Z0-9]+)`)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range use.FindAllStringSubmatch(string(src), -1) {
			if _, ok := coreErrnos[m[1]]; !ok {
				t.Errorf("%s returns syscall.%s, which coreErrnos does not list", filepath.Base(file), m[1])
			}
		}
	}
}
