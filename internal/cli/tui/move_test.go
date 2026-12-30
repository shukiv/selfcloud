// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"errors"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/files"
)

func fixedHasher(sum string, size int64, err error) fileHasher {
	return func(string) (string, int64, error) { return sum, size, err }
}

func TestMovedFileAcceptsWhatGetVerified(t *testing.T) {
	res := files.TreeItemResult{Checked: "sha256", Size: 3, SHA256: "abc"}
	if err := movedFile(res, "never-read", fixedHasher("", 0, errors.New("should not run"))); err != nil {
		t.Fatalf("a sha256-checked file: %v", err)
	}
}

func TestMovedFileRechecksAFileCheckedBySize(t *testing.T) {
	res := files.TreeItemResult{Checked: "size", Size: 3, SHA256: "abc"}
	if err := movedFile(res, "p", fixedHasher("abc", 3, nil)); err != nil {
		t.Fatalf("matching re-read: %v", err)
	}
	if err := movedFile(res, "p", fixedHasher("abd", 3, nil)); err == nil {
		t.Fatal("a different hash was taken")
	}
	if err := movedFile(res, "p", fixedHasher("abc", 4, nil)); err == nil {
		t.Fatal("a different size was taken")
	}
}

func TestMovedFileFailsClosed(t *testing.T) {
	if err := movedFile(files.TreeItemResult{Checked: ""}, "p", fixedHasher("abc", 3, nil)); err == nil {
		t.Fatal("an unchecked download was taken")
	}
	if err := movedFile(files.TreeItemResult{Checked: "size", Size: 3, SHA256: "abc"}, "p",
		fixedHasher("", 0, errors.New("cannot read"))); err == nil {
		t.Fatal("a hash error was taken")
	}
}

func TestMovedTreeChecksTheWholeFolder(t *testing.T) {
	got := []files.TreeItemResult{{Rel: "photos/a.txt", Size: 1, Checked: "sha256"},
		{Rel: "photos/sub/b.txt", Size: 2, Checked: "sha256"}}
	good := files.TreeResult{Got: got}
	if err := movedTree(good, 2, "/tmp", fixedHasher("", 0, nil)); err != nil {
		t.Fatalf("all good: %v", err)
	}
	if err := movedTree(files.TreeResult{}, 0, "/tmp", fixedHasher("", 0, nil)); err != nil {
		t.Fatalf("an empty folder: %v", err)
	}
	for _, tc := range []struct {
		name string
		res  files.TreeResult
	}{
		{"failed", files.TreeResult{Got: got, Failed: []files.TreeItemResult{{Rel: "photos/c.txt"}}}},
		{"skipped", files.TreeResult{Got: got, Skipped: []files.TreeItemResult{{Rel: "photos/link"}}}},
		{"same size", files.TreeResult{Got: got[:1], Skipped: []files.TreeItemResult{
			{Rel: "photos/sub/b.txt", Size: 2, Reason: "same size"},
		}}},
		{"exit code", files.TreeResult{Got: got, ExitCode: 1}},
		{"missing", files.TreeResult{Got: got[:1]}},
	} {
		if err := movedTree(tc.res, 2, "/tmp", fixedHasher("", 0, nil)); err == nil {
			t.Errorf("%s was taken", tc.name)
		}
	}
	bad := files.TreeResult{Got: []files.TreeItemResult{{Rel: "photos/a.txt", Size: 1, Checked: "size", SHA256: "aa"}}}
	if err := movedTree(bad, 0, "/tmp", fixedHasher("bb", 1, nil)); err == nil {
		t.Fatal("a mismatching file in the folder was taken")
	}
}

func TestSameSnapshot(t *testing.T) {
	before := []snapEntry{
		{rel: "photos", id: "nod_d", dir: true},
		{rel: "photos/a.txt", id: "nod_a", size: 1, modified: "m1"},
		{rel: "photos/sub", id: "nod_s", dir: true},
		{rel: "photos/sub/b.txt", id: "nod_b", size: 2, modified: "m2"},
	}
	same := append([]snapEntry(nil), before...)
	same[0], same[3] = same[3], same[0] // The listings' order is not part of the snapshot.
	if !sameSnapshot(before, same) {
		t.Fatal("the same entries in another order differ")
	}
	for _, tc := range []struct {
		name   string
		change func([]snapEntry) []snapEntry
	}{
		{"added", func(s []snapEntry) []snapEntry {
			return append(s, snapEntry{rel: "photos/sub/c.txt", id: "nod_c", size: 3, modified: "m3"})
		}},
		{"removed", func(s []snapEntry) []snapEntry { return s[:len(s)-1] }},
		{"resized", func(s []snapEntry) []snapEntry {
			s = append([]snapEntry(nil), s...)
			s[1].size = 9
			return s
		}},
		{"re-stamped", func(s []snapEntry) []snapEntry {
			s = append([]snapEntry(nil), s...)
			s[1].modified = "later"
			return s
		}},
	} {
		if sameSnapshot(before, tc.change(append([]snapEntry(nil), before...))) {
			t.Errorf("%s went unnoticed", tc.name)
		}
	}
}

func TestGotMatchesTheSnapshot(t *testing.T) {
	before := []snapEntry{
		{rel: "photos", id: "nod_d", dir: true},
		{rel: "photos/a.txt", id: "nod_a", size: 1, modified: "m1"},
		{rel: "photos/sub", id: "nod_s", dir: true},
		{rel: "photos/sub/b.txt", id: "nod_b", size: 2, modified: "m2"},
	}
	got := []files.TreeItemResult{{Rel: "photos/a.txt", Size: 1}, {Rel: "photos/sub/b.txt", Size: 2}}
	if !gotMatches(files.TreeResult{Got: got}, before) {
		t.Fatal("the listed files did not match")
	}
	if gotMatches(files.TreeResult{Got: got[:1]}, before) {
		t.Fatal("a missing file went unnoticed")
	}
	extra := append(append([]files.TreeItemResult(nil), got...), files.TreeItemResult{Rel: "photos/sub/c.txt", Size: 3})
	if gotMatches(files.TreeResult{Got: extra}, before) {
		t.Fatal("an extra file went unnoticed")
	}
	changed := append([]files.TreeItemResult(nil), got...)
	changed[0].Size = 9
	if gotMatches(files.TreeResult{Got: changed}, before) {
		t.Fatal("a file of another size went unnoticed")
	}
	retry := files.TreeResult{Got: got[:1], Skipped: []files.TreeItemResult{
		{Rel: "photos/sub/b.txt", Size: 2, VerifiedEqual: true},
	}}
	if !gotMatches(retry, before) {
		t.Fatal("a verified skip did not match")
	}
	retry.Skipped[0].Size = 9
	if gotMatches(retry, before) {
		t.Fatal("a verified skip of another size went unnoticed")
	}
	retry.Skipped[0] = files.TreeItemResult{Rel: "photos/a.txt", Size: 1, VerifiedEqual: true}
	if gotMatches(retry, before) {
		t.Fatal("a file both downloaded and skipped went unnoticed")
	}
}
