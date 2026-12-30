// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/files"
)

// fileHasher reads a file and returns its SHA-256 in hex and its size.
type fileHasher func(path string) (sha256hex string, size int64, err error)

// hashFile is the hasher the move verification reads a downloaded file back with. Tests replace it.
var hashFile fileHasher = func(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// afterVerify is called by the live Fetch after it verifies a download and before it reads the drive again. A test
// uses it to change the drive there.
var afterVerify func()

// pickHasher takes the hasher a test gave, or the real one.
func pickHasher(hashers []fileHasher) fileHasher {
	if len(hashers) > 0 && hashers[0] != nil {
		return hashers[0]
	}
	return hashFile
}

// movedFile checks that a downloaded file holds what get checked: a sha256 check passes as it is; a size check reads
// the file back and needs the bytes received, by size and hash; anything else, or a failed read, fails closed.
func movedFile(res files.TreeItemResult, localPath string, hashers ...fileHasher) error {
	switch res.Checked {
	case "sha256":
		return nil
	case "size":
		sum, size, err := pickHasher(hashers)(localPath)
		if err != nil {
			return fmt.Errorf("cannot read %s back: %w", localPath, err)
		}
		if size != res.Size {
			return fmt.Errorf("%s is %d bytes, but %d arrived", localPath, size, res.Size)
		}
		if !strings.EqualFold(sum, res.SHA256) {
			return fmt.Errorf("%s does not hold the bytes that arrived", localPath)
		}
		return nil
	default:
		return fmt.Errorf("%s was not verified after the download", localPath)
	}
}

// movedTree requires every planned file to have arrived intact or matched the drive by SHA-256 on this run.
func movedTree(res files.TreeResult, planned int, root string, hashers ...fileHasher) error {
	switch {
	case res.ExitCode != 0:
		return fmt.Errorf("the folder's download did not finish")
	case len(res.Failed) > 0:
		return fmt.Errorf("%s in the folder did not download", res.Failed[0].Rel)
	}
	for _, skip := range res.Skipped {
		if !skip.VerifiedEqual {
			return fmt.Errorf("%s in the folder was skipped", skip.Rel)
		}
	}
	if count := len(res.Got) + len(res.Skipped); count != planned {
		return fmt.Errorf("%d of %d files in the folder arrived", count, planned)
	}
	h := pickHasher(hashers)
	for _, got := range res.Got {
		if err := movedFile(got, filepath.Join(root, filepath.FromSlash(got.Rel)), h); err != nil {
			return err
		}
	}
	return nil
}

// snapEntry is one drive node as a move's snapshot records it.
type snapEntry struct {
	rel      string
	id       string
	dir      bool
	size     int64
	modified string
	etag     string
}

// sameSnapshot reports whether two snapshots of the same drive item are equal, whatever order the listings came in.
func sameSnapshot(before, after []snapEntry) bool {
	if len(before) != len(after) {
		return false
	}
	a := append([]snapEntry(nil), before...)
	b := append([]snapEntry(nil), after...)
	sort.Slice(a, func(i, j int) bool { return a[i].rel < a[j].rel })
	sort.Slice(b, func(i, j int) bool { return b[i].rel < b[j].rel })
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// gotMatches checks each downloaded or verified local file against the snapshot exactly once, by path and size.
func gotMatches(res files.TreeResult, before []snapEntry) bool {
	expected := map[string]int64{}
	for _, e := range before {
		if !e.dir {
			if _, duplicate := expected[e.rel]; duplicate {
				return false
			}
			expected[e.rel] = e.size
		}
	}
	match := func(item files.TreeItemResult) bool {
		size, ok := expected[item.Rel]
		delete(expected, item.Rel)
		return ok && size == item.Size
	}
	for _, got := range res.Got {
		if !match(got) {
			return false
		}
	}
	for _, skip := range res.Skipped {
		if !skip.VerifiedEqual || !match(skip) {
			return false
		}
	}
	return len(expected) == 0
}
