// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"github.com/shukiv/selfcloud/internal/id"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func writeTree(t *testing.T, o Options) (*FS, *fakeAPI, uint64) {
	t.Helper()
	a := newFake()
	folder := personalFolder()
	a.folders = []Folder{folder}
	a.shared = []Node{}
	a.children[folder.ID] = nil
	f := testFS(t, a, o)
	entries, e := f.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if entry.Name == personalFolderName {
			return f, a, entry.Attr.Ino
		}
	}
	t.Fatal("personal folder missing")
	return nil, nil, 0
}

func waitNoPending(t *testing.T, f *FS) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		if len(f.Pending()) == 0 {
			return
		}
		time.Sleep(time.Millisecond * 10)
	}
	t.Fatalf("pending did not finish: %#v", f.Pending())
}

func TestSpoolCreateWriteReleaseAndOverlay(t *testing.T) {
	committing := make(chan struct{})
	allow := make(chan struct{})
	var target UploadTarget
	var length int64
	f, a, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a.createUploadFn = func(_ context.Context, tgt UploadTarget, size int64) (string, error) {
		target = tgt
		length = size
		a.uploads["upl_local"] = nil
		return "upl_local", nil
	}
	a.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
		close(committing)
		<-allow
		return "nod_saved", nil
	}
	attr, h, e := f.Create(context.Background(), parent, "draft.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("hello")); e != 0 {
		t.Fatal(e)
	}
	entries, e := f.Readdir(context.Background(), parent)
	if e != 0 {
		t.Fatal(e)
	}
	found := false
	for _, x := range entries {
		if x.Name == "draft.txt" && x.Attr.Size == 5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("spooled file not listed: %#v", entries)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case <-committing:
	case <-time.After(time.Second):
		t.Fatal("upload did not reach commit")
	}
	spoolPath := f.spools[attr.Ino].dataPath
	if length != 5 || target.Name != "draft.txt" {
		t.Fatalf("upload target %#v length %d", target, length)
	}
	if _, err := os.Stat(f.spools[attr.Ino].dataPath); err != nil {
		t.Fatalf("spool removed before commit: %v", err)
	}
	close(allow)
	waitNoPending(t, f)
	if _, err := os.Stat(spoolPath); !os.IsNotExist(err) {
		t.Fatalf("spool kept after commit: %v", err)
	}
}

func TestSpoolListingKeepsCommittedFile(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "visible.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("visible")); e != 0 {
		t.Fatal(e)
	}
	before, e := f.Lookup(context.Background(), parent, "visible.txt")
	if e != 0 || before.Size != 7 {
		t.Fatalf("pre-commit listing attr=%+v errno=%v", before, e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	after, e := f.Lookup(context.Background(), parent, "visible.txt")
	if e != 0 || after.Size != 7 {
		t.Fatalf("post-commit listing attr=%+v errno=%v", after, e)
	}
}

func TestReopenDuringUploadCancelsServerUpload(t *testing.T) {
	entered := make(chan struct{}, 1)
	var mu sync.Mutex
	calls := 0
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	api.createUploadFn = func(_ context.Context, _ UploadTarget, _ int64) (string, error) {
		api.uploads["upl_cancel"] = nil
		return "upl_cancel", nil
	}
	api.uploadPieceFn = func(ctx context.Context, _ string, _ int64, _ io.Reader, _ int64) (int64, string, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			entered <- struct{}{}
			<-ctx.Done()
			return 0, "", ErrTransient
		}
		return 0, "", ErrTransient
	}
	attr, h, e := f.Create(context.Background(), parent, "cancel.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("content")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("upload piece did not start")
	}
	if _, e = f.OpenWrite(context.Background(), attr.Ino, false); e != 0 {
		t.Fatalf("reopen errno %v", e)
	}
	api.mu.Lock()
	deleted := len(api.deleteCalls)
	commits := len(api.commitCalls)
	api.mu.Unlock()
	if deleted != 1 || commits != 0 {
		t.Fatalf("reopen delete calls=%d commits=%d", deleted, commits)
	}
}

func TestOpenWriteCopiesOrTruncates(t *testing.T) {
	for _, trunc := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "truncate"}[trunc], func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			api.folders = []Folder{folder}
			api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "old.txt", Kind: "file", ETag: `"v1"`, Size: 4}}
			api.readFn = func(_ context.Context, _, _ string, off, n int64) ([]byte, error) {
				return []byte("data")[off : off+n], nil
			}
			f := testFS(t, api, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
			root, e := f.Readdir(context.Background(), inoRoot)
			if e != 0 {
				t.Fatal(e)
			}
			var parent uint64
			for _, x := range root {
				if x.Name == personalFolderName {
					parent = x.Attr.Ino
				}
			}
			entries, e := f.Readdir(context.Background(), parent)
			if e != 0 {
				t.Fatal(e)
			}
			ino := entries[0].Attr.Ino
			h, e := f.OpenWrite(context.Background(), ino, trunc)
			if e != 0 {
				t.Fatal(e)
			}
			off := int64(1)
			if trunc {
				off = 0
			}
			if _, e = f.Write(h, off, []byte("X")); e != 0 {
				t.Fatal(e)
			}
			got, readErr := os.ReadFile(f.spools[ino].dataPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			want := "dXta"
			if trunc {
				want = "X"
			}
			if string(got) != want {
				t.Fatalf("spool %q want %q", got, want)
			}
		})
	}
}

func TestTruncateReopenClearsExistingSpool(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	attr, h, e := f.Create(context.Background(), parent, "truncate.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("old bytes")); e != 0 {
		t.Fatal(e)
	}
	if _, e = f.OpenWrite(context.Background(), attr.Ino, true); e != 0 {
		t.Fatal(e)
	}
	a, e := f.Getattr(context.Background(), attr.Ino)
	if e != 0 || a.Size != 0 {
		t.Fatalf("truncated attr=%+v errno=%v", a, e)
	}
	got, err := os.ReadFile(f.spools[attr.Ino].dataPath)
	if err != nil || len(got) != 0 {
		t.Fatalf("truncated spool %q, %v", got, err)
	}
}

func TestGuardedUploadFallsBackToConflictCopy(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{{ID: id.New("nod"), ParentID: folder.ID, Name: "report.txt", Kind: "file", ETag: `"v1"`, Size: 0}}
	f := testFS(t, api, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Now: func() time.Time { return time.Date(2026, 12, 8, 9, 5, 0, 0, time.FixedZone("local", -5*3600)) }})
	root, e := f.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	var parent uint64
	for _, x := range root {
		if x.Name == personalFolderName {
			parent = x.Attr.Ino
		}
	}
	entries, e := f.Readdir(context.Background(), parent)
	if e != 0 {
		t.Fatal(e)
	}
	ino := entries[0].Attr.Ino
	h, e := f.OpenWrite(context.Background(), ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("ours")); e != 0 {
		t.Fatal(e)
	}
	api.createUploadFn = func(_ context.Context, target UploadTarget, _ int64) (string, error) {
		api.uploads["upl_conflict"] = nil
		if target.IfMatch != `"v1"` || target.OnConflict != "replace" {
			t.Errorf("upload target %+v", target)
		}
		return "upl_conflict", nil
	}
	calls := 0
	api.commitUploadFn = func(_ context.Context, _, name, on string, match *string) (string, error) {
		calls++
		if calls == 1 {
			return "", ErrPrecondition
		}
		if on != "rename" || match == nil || *match != "" || name != "report (conflict 2026-12-08 0905).txt" {
			t.Errorf("conflict commit name=%q policy=%q match=%v", name, on, match)
		}
		return "nod_copy", nil
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if calls != 2 {
		t.Fatalf("commit calls %d", calls)
	}
}

func TestNewFileNameConflictKeepsCopy(t *testing.T) {
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	var target UploadTarget
	api.createUploadFn = func(_ context.Context, t UploadTarget, _ int64) (string, error) {
		target = t
		api.uploads["upl_newconflict"] = nil
		return "upl_newconflict", nil
	}
	calls := 0
	api.commitUploadFn = func(_ context.Context, _, name, on string, match *string) (string, error) {
		calls++
		if calls == 1 {
			return "", ErrConflict
		}
		if name == "new.txt" || on != "rename" || match == nil || *match != "" {
			t.Errorf("copy target name=%q policy=%q match=%v", name, on, match)
		}
		return "nod_copy", nil
	}
	_, h, e := f.Create(context.Background(), parent, "new.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("data")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	if target.IfMatch != "" || target.OnConflict != "fail" || calls != 2 {
		t.Fatalf("upload target %+v commit calls %d", target, calls)
	}
}

func TestSpoolWriteLimits(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolMax: 4, SpoolReserve: 0, SpoolQuiet: time.Hour, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "limited.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("12345")); e != syscall.ENOSPC {
		t.Fatalf("SpoolMax errno %v", e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}

	f2, _, parent2 := writeTree(t, Options{SpoolReserve: 10, FreeBytes: func(string) (uint64, error) { return 9, nil }})
	_, h2, e := f2.Create(context.Background(), parent2, "reserve.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f2.Write(h2, 0, []byte("x")); e != syscall.ENOSPC {
		t.Fatalf("reserve errno %v", e)
	}
}

func TestSpoolQuotaCheck(t *testing.T) {
	f, a, parent := writeTree(t, Options{SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	a.usageFn = func(context.Context) (Usage, error) { return Usage{Limited: true, Free: 3}, nil }
	_, h, e := f.Create(context.Background(), parent, "quota.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("four")); e != syscall.EDQUOT {
		t.Fatalf("quota errno %v", e)
	}
}

func TestFsyncWaitsForCommit(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	_, h, e := f.Create(context.Background(), parent, "sync.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("saved")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Fsync(h); e != 0 {
		t.Fatalf("Fsync errno %v", e)
	}
	if len(f.Pending()) != 0 {
		t.Fatalf("spool remains after fsync commit: %#v", f.Pending())
	}
}

func TestRestartOpenSpoolBecomesConflictCopy(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.shared = []Node{}
	api.children[folder.ID] = nil
	cache := t.TempDir()
	opts := Options{CacheDir: cache, Identity: "https://example.invalid\x00account-1", SpoolQuiet: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	first := testFS(t, api, opts)
	root, e := first.Readdir(context.Background(), inoRoot)
	if e != 0 {
		t.Fatal(e)
	}
	var parent uint64
	for _, x := range root {
		if x.Name == personalFolderName {
			parent = x.Attr.Ino
		}
	}
	_, h, e := first.Create(context.Background(), parent, "unfinished.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = first.Write(h, 0, []byte("keep me")); e != 0 {
		t.Fatal(e)
	}
	spool := first.spools[first.writeHandles[h]]
	record, err := os.ReadFile(spool.recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), "secret-token") || strings.Contains(string(record), "Authorization") {
		t.Fatal("spool record contains credential material")
	}
	first.Close()
	var target UploadTarget
	api.createUploadFn = func(_ context.Context, tgt UploadTarget, _ int64) (string, error) {
		target = tgt
		api.uploads["upl_restart"] = nil
		return "upl_restart", nil
	}
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) { return "nod_conflict", nil }
	second := testFS(t, api, opts)
	waitNoPending(t, second)
	if target.OnConflict != "rename" || target.IfMatch != "" || !strings.Contains(target.Name, "(conflict ") {
		t.Fatalf("recovery upload was not a guarded conflict copy: %+v", target)
	}
	if _, err := os.Stat(spool.dataPath); !os.IsNotExist(err) {
		t.Fatalf("spool remains after recovered commit: %v", err)
	}
}

func TestUploadQuotaKeepsSpoolAndRetries(t *testing.T) {
	sleeping := make(chan time.Duration, 4)
	resume := make(chan struct{})
	sleep := func(ctx context.Context, d time.Duration) error {
		sleeping <- d
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: sleep})
	attempts := 0
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		if attempts == 0 {
			attempts++
			return 0, "", ErrQuota
		}
		b, e := io.ReadAll(r)
		if e != nil {
			return 0, "", e
		}
		api.uploads[key] = append(api.uploads[key], b...)
		return int64(len(api.uploads[key])), "", nil
	}
	_, h, e := f.Create(context.Background(), parent, "quota-retry.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("keep")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case d := <-sleeping:
		if d != 5*time.Minute {
			t.Fatalf("quota retry delay %s", d)
		}
	case <-time.After(time.Second):
		t.Fatal("quota retry timer did not start")
	}
	p := f.Pending()
	if len(p) != 1 || p[0].State != "quota" || p[0].Size != 4 {
		t.Fatalf("quota spool %#v", p)
	}
	spoolPath := f.spools[func() uint64 {
		for ino := range f.spools {
			return ino
		}
		return 0
	}()].dataPath
	if _, err := os.Stat(spoolPath); err != nil {
		t.Fatalf("quota spool removed: %v", err)
	}
	close(resume)
	waitNoPending(t, f)
}

func TestConflictCopyRefusalKeepsSpoolAndNotes(t *testing.T) {
	sleeping := make(chan time.Duration, 2)
	wait := make(chan struct{})
	sleep := func(ctx context.Context, d time.Duration) error {
		sleeping <- d
		select {
		case <-wait:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var notes bytes.Buffer
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: sleep, Notes: &notes})
	calls := 0
	api.commitUploadFn = func(context.Context, string, string, string, *string) (string, error) {
		calls++
		if calls == 1 {
			return "", ErrConflict
		}
		return "", ErrForbidden
	}
	_, h, e := f.Create(context.Background(), parent, "source.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("retained")); e != 0 {
		t.Fatal(e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	select {
	case d := <-sleeping:
		if d != 5*time.Minute {
			t.Fatalf("retry delay %s", d)
		}
	case <-time.After(time.Second):
		t.Fatal("conflict refusal did not remain pending")
	}
	p := f.Pending()
	if len(p) != 1 || p[0].State != "pending" || p[0].Size != 8 {
		t.Fatalf("pending copy %#v", p)
	}
	if !strings.Contains(notes.String(), "source.txt") || !strings.Contains(notes.String(), "write spool") {
		t.Fatalf("missing pending note: %s", notes.String())
	}
}

func TestReadOnlyDoesNotCreateSpool(t *testing.T) {
	dir := t.TempDir()
	f, _, parent := writeTree(t, Options{CacheDir: dir, ReadOnly: true})
	if _, _, e := f.Create(context.Background(), parent, "blocked"); e != syscall.EROFS {
		t.Fatalf("Create errno %v", e)
	}
	if _, err := os.Stat(filepath.Join(dir, "spool")); !os.IsNotExist(err) {
		t.Fatalf("read-only mount created spool path: %v", err)
	}
}
