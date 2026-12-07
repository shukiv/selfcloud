//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestFUSEMount(t *testing.T) {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("/dev/fuse is unavailable")
	}
	if _, err := exec.LookPath("fusermount3"); err != nil {
		if _, err := exec.LookPath("fusermount"); err != nil {
			t.Skip("fusermount3 and fusermount are unavailable")
		}
	}
	root := t.TempDir()
	mountpoint := filepath.Join(root, "mount")
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		t.Fatal(err)
	}
	folder := personalFolder()
	api := newFake()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{{ID: id.New("nod"), Name: "big.bin", Kind: "file", Size: 9 << 20, ETag: `"v1"`, ParentID: folder.RootNodeID}}
	f, err := New(api, Options{Folder: folder.ID, CacheDir: filepath.Join(root, "cache"), CacheMax: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv, err := MountFUSE(f, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := srv.Unmount(); err != nil {
			t.Errorf("unmount: %v", err)
		}
		srv.Wait()
	}()
	entries, err := os.ReadDir(mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "big.bin" {
		t.Fatalf("entries = %v", entries)
	}
	info, err := os.Stat(filepath.Join(mountpoint, "big.bin"))
	if err != nil || info.Size() != 9<<20 {
		t.Fatalf("stat = %v, %v", info, err)
	}
	data, err := os.ReadFile(filepath.Join(mountpoint, "big.bin"))
	if err != nil || len(data) != 9<<20 {
		t.Fatalf("read length = %d, %v", len(data), err)
	}
	if _, err := os.Stat(filepath.Join(mountpoint, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing stat = %v", err)
	}
}
