//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/mount"
)

// contentCounter counts the bytes the server sends for file content reads.
type contentCounter struct {
	http.Handler
	bytes atomic.Int64
}

type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (w countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.n.Add(int64(n))
	return n, err
}

func (w countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (c *contentCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content") {
		w = countingWriter{ResponseWriter: w, n: &c.bytes}
	}
	c.Handler.ServeHTTP(w, r)
}

// TestRealFUSEOpenTruncateAndTruncateReadNothing measures the server bytes the mount reads when a file is
// overwritten by an O_TRUNC open and when it is cut to size 0.
func TestRealFUSEOpenTruncateAndTruncateReadNothing(t *testing.T) {
	const size = 8 << 20
	s, key, _, folder := uploadSetup(t)
	counter := &contentCounter{Handler: s.Handler()}
	ts := httptest.NewServer(counter)
	defer ts.Close()
	c, err := client.New(client.Options{BaseURL: ts.URL, Credential: key})
	if err != nil {
		t.Fatal(err)
	}
	api := newRecordAPI(mount.NewAPI(c))
	api.printOnFail(t)
	big := bytes.Repeat([]byte("x"), size)
	for _, name := range []string{"open-trunc.bin", "truncate.bin"} {
		dest := mount.UploadTarget{Folder: folder.ID, Name: name, OnConflict: "fail"}
		upload, _, _, err := api.CreateUpload(context.Background(), dest, size)
		if err != nil {
			t.Fatalf("start seed %s: %v", name, err)
		}
		_, node, _, err := api.UploadPiece(context.Background(), upload, 0, big)
		if err != nil {
			t.Fatalf("send seed %s: %v", name, err)
		}
		if node == "" {
			if _, _, err = api.CommitUpload(context.Background(), upload, name, "fail", nil); err != nil {
				t.Fatalf("commit seed %s: %v", name, err)
			}
		}
	}
	nodeIDs := map[string]string{}
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		nodeIDs[n.Name] = n.ID
	}

	root := t.TempDir()
	mountpoint := filepath.Join(root, "drive")
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		t.Fatal(err)
	}
	notes := &lockedNotes{}
	printNotesOnFail(t, notes)
	f, err := mount.New(api, mount.Options{Notes: notes, Folder: folder.ID, CacheDir: filepath.Join(root, "cache"), Identity: "mountwrite-otr1", SpoolQuiet: 5 * time.Second, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv, err := mount.MountFUSE(f, mountpoint)
	if err != nil {
		if strings.Contains(err.Error(), "/dev/fuse") || strings.Contains(err.Error(), "fusermount") {
			t.Skipf("FUSE unavailable: %v", err)
		}
		t.Fatal(err)
	}
	defer func() {
		done := make(chan error, 1)
		go func() { done <- srv.Unmount() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("unmount: %v", err)
			}
			srv.Wait()
		case <-time.After(30 * time.Second):
			t.Error("unmount timeout")
		}
	}()

	// Warm the kernel's page cache with the old content before either file is emptied.
	for _, name := range []string{"open-trunc.bin", "truncate.bin"} {
		old, err := os.ReadFile(filepath.Join(mountpoint, name))
		if err != nil {
			t.Fatalf("warm read of %s: %v", name, err)
		}
		if len(old) != size {
			t.Fatalf("warm read of %s = %d bytes, want %d", name, len(old), size)
		}
	}

	counter.bytes.Store(0)
	file, err := os.OpenFile(filepath.Join(mountpoint, "open-trunc.bin"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatalf("open with O_TRUNC: %v", err)
	}
	if _, err = file.WriteString("0123456789"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	awaitMountWrites(t, f)
	openTrunc := counter.bytes.Load()

	counter.bytes.Store(0)
	if err = os.Truncate(filepath.Join(mountpoint, "truncate.bin"), 0); err != nil {
		t.Fatalf("truncate to 0: %v", err)
	}
	awaitMountWrites(t, f)
	truncate := counter.bytes.Load()

	t.Logf("otr1 bytes read: open-trunc=%d truncate=%d", openTrunc, truncate)

	// The mount itself must show the new content with a warm kernel cache: size and bytes, no stale tail.
	openInfo, err := os.Stat(filepath.Join(mountpoint, "open-trunc.bin"))
	if err != nil {
		t.Fatalf("stat open-trunc.bin: %v", err)
	}
	truncInfo, err := os.Stat(filepath.Join(mountpoint, "truncate.bin"))
	if err != nil {
		t.Fatalf("stat truncate.bin: %v", err)
	}
	openRead, err := os.ReadFile(filepath.Join(mountpoint, "open-trunc.bin"))
	if err != nil {
		t.Fatalf("read back open-trunc.bin: %v", err)
	}
	truncRead, err := os.ReadFile(filepath.Join(mountpoint, "truncate.bin"))
	if err != nil {
		t.Fatalf("read back truncate.bin: %v", err)
	}
	t.Logf("otr1 read-back: open-trunc size=%d len=%d truncate size=%d len=%d", openInfo.Size(), len(openRead), truncInfo.Size(), len(truncRead))
	head := openRead
	if len(head) > 32 {
		head = head[:32]
	}
	if openInfo.Size() != 10 || string(openRead) != "0123456789" {
		t.Fatalf("open-trunc.bin through the mount: size=%d len=%d first bytes %q, want 10 bytes \"0123456789\"", openInfo.Size(), len(openRead), head)
	}
	if truncInfo.Size() != 0 || len(truncRead) != 0 {
		t.Fatalf("truncate.bin through the mount: size=%d len=%d, want empty", truncInfo.Size(), len(truncRead))
	}
	if got := fileBody(t, s, key, nodeIDs["open-trunc.bin"]); got != "0123456789" {
		t.Fatalf("open-trunc content = %d bytes %q, want 10 bytes", len(got), got)
	}
	if got := fileBody(t, s, key, nodeIDs["truncate.bin"]); got != "" {
		t.Fatalf("truncate content = %d bytes, want empty", len(got))
	}
	// Overwriting or emptying a file must not download the old bytes first.
	const limit = 64 << 10
	if openTrunc >= limit || truncate >= limit {
		t.Fatalf("old bytes were read: open-trunc=%d truncate=%d, want both below %d", openTrunc, truncate, limit)
	}
}
