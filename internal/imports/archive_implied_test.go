// SPDX-License-Identifier: AGPL-3.0-or-later

package imports

import (
	"archive/tar"
	"fmt"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// deepPaths returns n file paths, each depth segments deep (depth-1 folders then the file), with a unique first segment.
func deepPaths(n, depth int, withFolders bool) []string {
	var out []string
	for i := range n {
		parts := []string{fmt.Sprintf("r%d", i)}
		for d := 1; d < depth-1; d++ {
			parts = append(parts, fmt.Sprintf("d%d", d))
		}
		dir := ""
		for k := range parts {
			dir += strings.Join(parts[k:k+1], "") + "/"
			if withFolders {
				out = append(out, dir)
			}
		}
		out = append(out, dir+"f.txt")
	}
	return out
}

func zipPaths(t *testing.T, paths []string) []byte {
	t.Helper()
	files := map[string]string{}
	for _, p := range paths {
		files[p] = ""
	}
	return zipOf(t, files, paths)
}

func tarPaths(t *testing.T, paths []string) []byte {
	t.Helper()
	var es []tarEntry
	for _, p := range paths {
		h := tar.Header{Name: p, Mode: 0o644, Typeflag: tar.TypeReg}
		if strings.HasSuffix(p, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		}
		es = append(es, tarEntry{hdr: h})
	}
	return tarOf(t, es, false)
}

func wantEntries(t *testing.T, data []byte, max int, refuse bool) {
	t.Helper()
	c := caps()
	c.MaxEntries = max
	sum, err := scanBytes(t, data, c)
	if refuse {
		ae := refusedWith(t, err, apierr.TooLarge)
		if ae.Details["reason"] != "entries" {
			t.Fatalf("reason = %v, want entries", ae.Details["reason"])
		}
		return
	}
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	_ = sum
}

// 10 trees, each 4 deep: the files alone are 10 entries, the folders they imply 30 more.
func TestImpliedFoldersCountTowardTheEntryCap(t *testing.T) {
	paths := deepPaths(10, 4, false)
	for name, data := range map[string][]byte{"zip": zipPaths(t, paths), "tar": tarPaths(t, paths)} {
		t.Run(name, func(t *testing.T) {
			wantEntries(t, data, 39, true)
			wantEntries(t, data, 40, false)
		})
	}
}

// The same tree with every folder listed: each folder counts once, so the cap is the same 40.
func TestListedFoldersAreNotCountedTwice(t *testing.T) {
	paths := deepPaths(10, 4, true)
	for name, data := range map[string][]byte{"zip": zipPaths(t, paths), "tar": tarPaths(t, paths)} {
		t.Run(name, func(t *testing.T) {
			wantEntries(t, data, 39, true)
			wantEntries(t, data, 40, false)
		})
	}
}

// Files that share their folders count those folders once: 1,000 files under a/b/c are 1,003 entries.
func TestSharedAncestorsCountOnce(t *testing.T) {
	var paths []string
	for i := range 1000 {
		paths = append(paths, fmt.Sprintf("a/b/c/f%d.txt", i))
	}
	data := zipPaths(t, paths)
	wantEntries(t, data, 1002, true)
	wantEntries(t, data, 1003, false)
}

// A folder listed twice stays harmless; a file listed twice is still refused.
func TestImpliedCountKeepsTheDuplicateRules(t *testing.T) {
	wantEntries(t, tarPaths(t, []string{"a/", "a/", "a/b/f.txt"}), 10, false)
	_, err := scanBytes(t, tarPaths(t, []string{"a/f.txt", "a/f.txt"}), caps())
	refusedWith(t, err, apierr.InvalidPath)
}

// The live case, at the default caps: 50,000 folder entries, each 32 deep with a unique first segment. The entries are
// within the cap; the folders they imply (31 each) are not. The scan refuses; it stages nothing.
func TestImpliedFoldersAtTheDefaultCapsAreRefused(t *testing.T) {
	var paths []string
	for i := range 50000 {
		p := fmt.Sprintf("r%d", i)
		for range 31 {
			p += "/d"
		}
		paths = append(paths, p+"/")
	}
	data := zipPaths(t, paths)
	c := Caps{MaxEntries: 50000, MaxDepth: 32, MaxRatio: 100, MaxFile: 1 << 30, MaxTotal: 1 << 30}
	sum, err := scanBytes(t, data, c)
	ae := refusedWith(t, err, apierr.TooLarge)
	if ae.Details["reason"] != "entries" {
		t.Fatalf("reason = %v, want entries", ae.Details["reason"])
	}
	if sum != (Summary{}) {
		t.Fatalf("a refused scan reported %+v", sum)
	}
}
