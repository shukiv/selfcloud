// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestCheckMountpoint(t *testing.T) {
	root := t.TempDir()
	if err := checkMountpoint(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing mount point accepted")
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(file); err == nil {
		t.Fatal("file mount point accepted")
	}
	if err := checkMountpoint(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "entry"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(root); err == nil {
		t.Fatal("non-empty mount point accepted")
	}
	old := mountStat
	mountStat = func(string) (os.FileInfo, error) { return nil, syscall.ENOTCONN }
	t.Cleanup(func() { mountStat = old })
	err := checkMountpoint(root)
	if err == nil || !errors.Is(err, syscall.ENOTCONN) {
		t.Fatalf("stale mount error = %v", err)
	}
}

func TestParseMountSize(t *testing.T) {
	for in, want := range map[string]int64{"1K": 1 << 10, "2M": 2 << 20, "3G": 3 << 30, "1T": 1 << 40, "10GiB": 10 << 30} {
		got, err := parseMountSize(in)
		if err != nil || got != want {
			t.Errorf("parseMountSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1G", "nope"} {
		if _, err := parseMountSize(in); err == nil {
			t.Errorf("parseMountSize(%q) succeeded", in)
		}
	}
}
