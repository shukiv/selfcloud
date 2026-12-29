// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// bigDocFixture mounts a personal folder holding doc (300 bytes of byte(i%251), etag "v1") and counts content reads.
func bigDocFixture(t *testing.T, o Options) *unchangedTree {
	t.Helper()
	f, api, root := writeTree(t, o)
	dir, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID, fileNode("doc", 300))
	api.readFn = func(_ context.Context, _, _ string, off, n int64) ([]byte, error) {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte((off + int64(i)) % 251)
		}
		return b, nil
	}
	sizes := &[]int64{}
	create := api.createUploadFn
	api.createUploadFn = func(ctx context.Context, tgt UploadTarget, size int64) (string, error) {
		*sizes = append(*sizes, size)
		return create(ctx, tgt, size)
	}
	attr, e := f.Lookup(context.Background(), dir, "doc")
	if e != 0 {
		t.Fatal(e)
	}
	return &unchangedTree{f: f, api: api, srv: srv, sizes: sizes, dir: dir, ino: attr.Ino}
}

// Cutting a file to size 0 with no open spool is the path a kernel without atomic O_TRUNC takes: it must not read.
func TestTruncateInoZeroWithoutSpoolReadsNothing(t *testing.T) {
	u := bigDocFixture(t, uploadTreeOpts())
	if e := u.f.TruncateIno(context.Background(), u.ino, 0); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, u.f)
	if n := u.api.reads(); n != 0 {
		t.Fatalf("size-0 truncate read content %d times, want 0", n)
	}
	if len(*u.sizes) != 1 || (*u.sizes)[0] != 0 {
		t.Fatalf("uploads %v, want one empty upload", *u.sizes)
	}
}

// An O_TRUNC open that closes with no writes still replaces the file with an empty one, without a read.
func TestOpenTruncCloseWithoutWritesUploadsEmptyFile(t *testing.T) {
	u := bigDocFixture(t, uploadTreeOpts())
	u.release(t, u.open(t, true))
	waitNoPending(t, u.f)
	if n := u.api.reads(); n != 0 {
		t.Fatalf("O_TRUNC open read content %d times, want 0", n)
	}
	if len(*u.sizes) != 1 || (*u.sizes)[0] != 0 {
		t.Fatalf("uploads %v, want one empty upload", *u.sizes)
	}
}

// Only size 0 skips the seed: a cut to N keeps exactly the first N bytes.
func TestTruncateInoToNKeepsFirstNBytes(t *testing.T) {
	u := bigDocFixture(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, MetaTimeout: 5 * time.Second, Sleep: blockSpoolUploadUntilClose, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if e := u.f.TruncateIno(context.Background(), u.ino, 100); e != 0 {
		t.Fatal(e)
	}
	spool, ok := snapshotSpool(u.f, u.ino)
	if !ok {
		t.Fatal("no spool after truncate")
	}
	got, err := os.ReadFile(spool.dataPath)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 100)
	for i := range want {
		want[i] = byte(i % 251)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("spool holds %d bytes, want the first 100 of the file", len(got))
	}
}

// The upload still names the version the file had when it was opened, so a change made on the server meanwhile
// is a conflict, never a silent overwrite.
func TestTruncateSkipKeepsBaseVersion(t *testing.T) {
	for name, cut := range map[string]func(u *unchangedTree, t *testing.T){
		"open-trunc": func(u *unchangedTree, t *testing.T) { u.release(t, u.open(t, true)) },
		"truncate-0": func(u *unchangedTree, t *testing.T) {
			if e := u.f.TruncateIno(context.Background(), u.ino, 0); e != 0 {
				t.Fatal(e)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := bigDocFixture(t, uploadTreeOpts())
			cut(u, t)
			waitNoPending(t, u.f)
			u.api.mu.Lock()
			defer u.api.mu.Unlock()
			if len(u.api.createTargets) != 1 {
				t.Fatalf("uploads = %d, want 1", len(u.api.createTargets))
			}
			if tgt := u.api.createTargets[0]; tgt.IfMatch != `"v1"` || tgt.OnConflict != "replace" {
				t.Fatalf("upload target %+v, want replace guarded by the etag at open time", tgt)
			}
		})
	}
}

// A mount that may only read refuses both ways of emptying a file, and uploads nothing.
func TestTruncateOnReadOnlyMountFailsUploadsNothing(t *testing.T) {
	u := bigDocFixture(t, uploadTreeOpts())
	u.f.o.ReadOnly = true // the tree needs a writable mount to be built
	if e := u.f.TruncateIno(context.Background(), u.ino, 0); e != syscall.EROFS {
		t.Fatalf("TruncateIno errno = %v, want EROFS", e)
	}
	if _, e := u.f.OpenWrite(context.Background(), u.ino, true); e != syscall.EROFS {
		t.Fatalf("OpenWrite errno = %v, want EROFS", e)
	}
	if n := u.uploads(); n != 0 || u.api.reads() != 0 {
		t.Fatalf("uploads=%d reads=%d, want 0 and 0", n, u.api.reads())
	}
}
