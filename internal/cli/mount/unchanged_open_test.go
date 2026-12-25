// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"
)

type unchangedTree struct {
	f   *FS
	api *fakeAPI
	srv *uploadServer
	// sizes lists the size of every upload created, in order.
	sizes *[]int64
	dir   uint64
	ino   uint64
}

// unchangedFixture mounts a personal folder holding dir/doc ("old", 3 bytes, etag "v1") that reads back as "old".
func unchangedFixture(t *testing.T, o Options) *unchangedTree {
	t.Helper()
	f, api, root := writeTree(t, o)
	dir, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID, fileNode("doc", 3))
	api.readFn = func(_ context.Context, _, _ string, off, n int64) ([]byte, error) {
		return []byte("old")[off : off+n], nil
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

func (u *unchangedTree) open(t *testing.T, trunc bool) uint64 {
	t.Helper()
	h, e := u.f.OpenWrite(context.Background(), u.ino, trunc)
	if e != 0 {
		t.Fatalf("open = %v", e)
	}
	return h
}

func (u *unchangedTree) release(t *testing.T, h uint64) {
	t.Helper()
	if e := u.f.Release(h); e != 0 {
		t.Fatalf("release = %v", e)
	}
}

func (u *unchangedTree) uploads() int {
	u.api.mu.Lock()
	defer u.api.mu.Unlock()
	return len(u.api.createTargets)
}

// wantEmptyUpload checks that exactly one upload was made and that it carried no bytes.
func (u *unchangedTree) wantEmptyUpload(t *testing.T) {
	t.Helper()
	u.api.mu.Lock()
	defer u.api.mu.Unlock()
	if !reflect.DeepEqual(*u.sizes, []int64{0}) {
		t.Fatalf("upload sizes = %v, want [0]", *u.sizes)
	}
}

func spoolFiles(t *testing.T, f *FS) []string {
	t.Helper()
	var out []string
	for _, pat := range []string{"*.data", "*.json"} {
		m, err := filepath.Glob(filepath.Join(f.spoolDir, pat))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m...)
	}
	return out
}

func TestUnchangedReadWriteOpenUploadsNothing(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	h := u.open(t, false)
	u.release(t, h)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 0 {
		t.Fatalf("uploads created = %d, want 0", n)
	}
	if files := spoolFiles(t, u.f); len(files) != 0 {
		t.Fatalf("spool files left: %v", files)
	}
	attr, e := u.f.Getattr(context.Background(), u.ino)
	if e != 0 || attr.Size != 3 {
		t.Fatalf("size = %d (%v), want 3", attr.Size, e)
	}
	u.f.mu.Lock()
	etag := u.f.recs[u.ino].etag
	u.f.mu.Unlock()
	if etag != `"v1"` {
		t.Fatalf("etag = %q, want v1", etag)
	}
	b, e := u.f.Read(context.Background(), u.ino, Handle{ETag: etag, Size: 3}, 0, 3)
	if e != 0 || string(b) != "old" {
		t.Fatalf("read = %q (%v), want old", b, e)
	}
	u.srv.wantState(t, "doc=old")
}

func TestWrittenOpenUploadsOnce(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	h := u.open(t, false)
	if _, e := u.f.Write(h, 0, []byte("X")); e != 0 {
		t.Fatal(e)
	}
	u.release(t, h)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 1 {
		t.Fatalf("uploads created = %d, want 1", n)
	}
	u.srv.wantState(t, "doc=Xld")
}

func TestUnchangedJoinedByWriterUploadsWritersBytes(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	a := u.open(t, false)
	b := u.open(t, false)
	if _, e := u.f.Write(a, 0, []byte("X")); e != 0 {
		t.Fatal(e)
	}
	u.release(t, b)
	u.release(t, a)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 1 {
		t.Fatalf("uploads created = %d, want 1", n)
	}
	u.srv.wantState(t, "doc=Xld")
}

func TestTruncOpenStillUploadsEmptyFile(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	u.release(t, u.open(t, true))
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 1 {
		t.Fatalf("uploads created = %d, want 1", n)
	}
	u.wantEmptyUpload(t)
}

func TestTruncateHandleOnlyUploadsWhenSizeChanges(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	h := u.open(t, false)
	if e := u.f.TruncateHandle(h, 3); e != 0 {
		t.Fatal(e)
	}
	u.release(t, h)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 0 {
		t.Fatalf("same-size truncate created %d uploads, want 0", n)
	}
	h = u.open(t, false)
	if e := u.f.TruncateHandle(h, 2); e != 0 {
		t.Fatal(e)
	}
	u.release(t, h)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 1 {
		t.Fatalf("shorter truncate created %d uploads, want 1", n)
	}
	u.srv.wantState(t, "doc=ol")
}

func TestTruncateInoSameSizeUploadsNothing(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	if e := u.f.TruncateIno(context.Background(), u.ino, 3); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 0 {
		t.Fatalf("uploads created = %d, want 0", n)
	}
}

// A second handle that joins with O_TRUNC must not lose its truncate when both close.
func TestTruncJoinOfUnchangedSpoolIsNotLost(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	a := u.open(t, false)
	b := u.open(t, true)
	u.release(t, a)
	u.release(t, b)
	waitNoPending(t, u.f)
	if n := u.uploads(); n != 1 {
		t.Fatalf("uploads created = %d, want 1", n)
	}
	u.wantEmptyUpload(t)
}

// The last close of an unchanged spool races an open of the same file: the open always gets a live spool.
func TestUnchangedReleaseRacesJoiningOpen(t *testing.T) {
	opts := uploadTreeOpts()
	opts.SpoolQuiet = time.Hour
	opts.Sleep = blockSpoolUploadUntilClose
	u := unchangedFixture(t, opts)
	ctx := context.Background()
	for i := 0; i < 200; i++ {
		first := u.open(t, false)
		var wg sync.WaitGroup
		var second uint64
		var openErr syscall.Errno
		wg.Add(2)
		go func() { defer wg.Done(); _ = u.f.Release(first) }()
		go func() { defer wg.Done(); second, openErr = u.f.OpenWrite(ctx, u.ino, false) }()
		wg.Wait()
		if openErr != 0 {
			t.Fatalf("round %d: open = %v", i, openErr)
		}
		if _, e := u.f.Write(second, 0, []byte("Z")); e != 0 {
			t.Fatalf("round %d: write = %v", i, e)
		}
		u.release(t, second)
		u.f.mu.Lock()
		s := u.f.spools[u.ino]
		queued := s != nil && s.Closed && s.State == "queued" && s.handles == 0 && !s.Unchanged
		u.f.mu.Unlock()
		if !queued {
			t.Fatalf("round %d: no queued spool after the write and close", i)
		}
		u.f.discardSpool(ctx, u.ino)
	}
}

// A rename of the open file reaches the server as it does for a written file.
func TestRenameOfUnchangedOpenFileReachesServer(t *testing.T) {
	run := func(write bool) ([]MoveTarget, []string, []string) {
		u := unchangedFixture(t, uploadTreeOpts())
		h := u.open(t, false)
		if write {
			if _, e := u.f.Write(h, 0, []byte("old")); e != 0 {
				t.Fatal(e)
			}
		}
		if e := u.f.Rename(context.Background(), u.dir, "doc", u.dir, "doc2", 0); e != 0 {
			t.Fatalf("rename = %v", e)
		}
		u.release(t, h)
		waitNoPending(t, u.f)
		u.api.mu.Lock()
		defer u.api.mu.Unlock()
		var created []string
		for _, c := range u.api.createTargets {
			created = append(created, c.Name+"/"+c.OnConflict)
		}
		moves := append([]MoveTarget(nil), u.api.moveTargets...)
		for i := range moves {
			moves[i].Folder, moves[i].Parent = "", "" // random ids differ between the two runs
		}
		return moves, created, u.srv.state()
	}
	wantMoves, wantCreated, wantState := run(true)
	if len(wantMoves) != 1 || wantMoves[0].Name != "doc2" {
		t.Fatalf("reference run moves = %+v", wantMoves)
	}
	gotMoves, gotCreated, gotState := run(false)
	if !reflect.DeepEqual(gotMoves, wantMoves) || !reflect.DeepEqual(gotCreated, wantCreated) || !reflect.DeepEqual(gotState, wantState) {
		t.Fatalf("unchanged: moves %+v uploads %v state %v; written: moves %+v uploads %v state %v", gotMoves, gotCreated, gotState, wantMoves, wantCreated, wantState)
	}
}

// writeSpoolRecord puts a record and its data in a spool directory the way an earlier mount left them.
func writeSpoolRecord(t *testing.T, dir string, rec spoolRecord, data string) {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, rec.ID+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, rec.ID+".data"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreDropsUnchangedRecords(t *testing.T) {
	for _, tc := range []struct {
		name      string
		unchanged bool
		closed    bool
		uploads   int
	}{
		{"unchanged open", true, false, 0},
		{"unchanged closed", true, true, 0},
		{"no field closed", false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			api.folders = []Folder{folder}
			api.shared = []Node{}
			api.children[folder.ID] = nil
			o := uploadTreeOpts()
			o.CacheDir = t.TempDir()
			o.Identity = "https://drive.test\x00user:usr_test"
			dir := spoolDirectory(o.CacheDir, o.Identity)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			rec := spoolRecord{ID: "0123456789abcdef0123456789abcdef", Folder: folder.ID, ParentRoute: folder.ID, Name: "doc", Size: 3, State: "writing", Closed: tc.closed, Unchanged: tc.unchanged}
			writeSpoolRecord(t, dir, rec, "abc")
			f := testFS(t, api, o)
			if tc.unchanged {
				if files := spoolFiles(t, f); len(files) != 0 {
					t.Fatalf("spool files left: %v", files)
				}
				if p := f.Pending(); len(p) != 0 {
					t.Fatalf("pending = %+v", p)
				}
				time.Sleep(50 * time.Millisecond)
			} else {
				waitNoPending(t, f)
			}
			api.mu.Lock()
			n := len(api.createTargets)
			api.mu.Unlock()
			if n != tc.uploads {
				t.Fatalf("uploads created = %d, want %d", n, tc.uploads)
			}
		})
	}
}

// The first write saves the record as changed before it touches the data: with the data write made to fail, the
// record on disk already says so.
func TestFirstWriteSavesRecordBeforeData(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	h := u.open(t, false)
	u.f.mu.Lock()
	s := u.f.spools[u.ino]
	dp, rp := s.dataPath, s.recordPath
	u.f.mu.Unlock()
	read := func() spoolRecord {
		b, err := os.ReadFile(rp)
		if err != nil {
			t.Fatal(err)
		}
		var rec spoolRecord
		if err = json.Unmarshal(b, &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	if !read().Unchanged {
		t.Fatal("record of a fresh read-write open is not marked unchanged")
	}
	if err := os.Remove(dp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dp, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, e := u.f.Write(h, 0, []byte("X")); e != syscall.EIO {
		t.Fatalf("write = %v, want EIO from the failed data write", e)
	}
	if read().Unchanged {
		t.Fatal("record still says unchanged after a write was attempted")
	}
}

// An open spool that nothing changed never uploads, so Pending does not list it. A write makes it pending.
func TestPendingSkipsUnchangedOpenSpool(t *testing.T) {
	u := unchangedFixture(t, uploadTreeOpts())
	h := u.open(t, false)
	if p := u.f.Pending(); len(p) != 0 {
		t.Fatalf("pending with an unchanged open spool = %v, want none", p)
	}
	if _, e := u.f.Write(h, 0, []byte("X")); e != 0 {
		t.Fatal(e)
	}
	if p := u.f.Pending(); len(p) != 1 {
		t.Fatalf("pending after a write = %v, want the one spool", p)
	}
	u.release(t, h)
	waitNoPending(t, u.f)
}
