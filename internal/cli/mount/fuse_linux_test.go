//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestFUSEMount(t *testing.T) {
	fuse, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOENT) {
			t.Skipf("/dev/fuse is unavailable: %v", err)
		}
		t.Fatalf("open /dev/fuse: %v", err)
	}
	fuse.Close()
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
	f, err := New(api, Options{Folder: folder.ID, CacheDir: filepath.Join(root, "cache"), Identity: "fuse-test", CacheMax: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv, err := MountFUSE(f, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		unmounted := make(chan error, 1)
		go func() { unmounted <- srv.Unmount() }()
		select {
		case err := <-unmounted:
			if err != nil {
				t.Errorf("unmount: %v", err)
				return
			}
			srv.Wait()
		case <-ctx.Done():
			t.Fatal("unmount did not finish within 30 seconds")
		}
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
	want := bytes.Repeat([]byte{0}, 9<<20)
	data, err := os.ReadFile(filepath.Join(mountpoint, "big.bin"))
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("read length = %d, %v", len(data), err)
	}
	if _, err := os.Stat(filepath.Join(mountpoint, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing stat = %v", err)
	}
}

func TestFuseWriteFlagMapping(t *testing.T) {
	for _, flags := range []uint32{uint32(syscall.O_WRONLY), uint32(syscall.O_RDWR), uint32(syscall.O_TRUNC)} {
		if !writeOpenRequested(flags) {
			t.Errorf("write flags %#x were ignored", flags)
		}
	}
	if writeOpenRequested(uint32(syscall.O_RDONLY)) {
		t.Fatal("read-only open requested a write handle")
	}
	if got := fuseMountOptions(true); len(got) != 1 || got[0] != "ro" {
		t.Fatalf("read-only mount options %v", got)
	}
	if got := fuseMountOptions(false); len(got) != 0 {
		t.Fatalf("writable mount options %v", got)
	}
}
