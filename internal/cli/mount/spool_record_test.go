// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func restoreFixture(t *testing.T) (Options, string, Folder, *fakeAPI) {
	t.Helper()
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
	return o, dir, folder, api
}

// A record whose data file is gone is removed at the next mount and restores nothing; a record with its data is
// restored as before.
func TestRestoreRemovesRecordWithoutData(t *testing.T) {
	o, dir, folder, api := restoreFixture(t)
	orphan := spoolRecord{ID: "0123456789abcdef0123456789abcdef", Folder: folder.ID, ParentRoute: folder.ID, Name: "gone", Size: 3, State: "writing", Closed: true}
	writeSpoolRecord(t, dir, orphan, "abc")
	if err := os.Remove(filepath.Join(dir, orphan.ID+".data")); err != nil {
		t.Fatal(err)
	}
	kept := spoolRecord{ID: "fedcba9876543210fedcba9876543210", Folder: folder.ID, ParentRoute: folder.ID, Name: "kept", Size: 3, State: "writing", Closed: true}
	writeSpoolRecord(t, dir, kept, "abc")
	f := testFS(t, api, o)
	waitNoPending(t, f)
	if _, err := os.Stat(filepath.Join(dir, orphan.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("record without data still there: %v", err)
	}
	api.mu.Lock()
	created := len(api.createTargets)
	api.mu.Unlock()
	if created != 1 {
		t.Fatalf("uploads created = %d, want only the record that kept its data", created)
	}
}

// When a record still has its data, the next mount restores the record and uploads its file.
func TestRestoreKeepsRecordWithData(t *testing.T) {
	o, dir, folder, api := restoreFixture(t)
	o.SpoolQuiet = -1
	rec := spoolRecord{ID: "0123456789abcdef0123456789abcdef", Folder: folder.ID, ParentRoute: folder.ID, Name: "doc", Size: 3, State: "writing", Closed: true}
	writeSpoolRecord(t, dir, rec, "abc")
	f := testFS(t, api, o)
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	if got := api.createTargets; len(got) != 1 || got[0].Name != rec.Name || got[0].Folder != rec.Folder {
		t.Fatalf("uploads created = %+v, want one for %q in folder %q", got, rec.Name, rec.Folder)
	}
}

// The upload of a renamed file ends between Rename's unlock and its save of the record: no record is left for it and
// the upload's result stands.
func TestRenameSaveAfterUploadEndedLeavesNoRecord(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	f.lastPieceWait = 50 * time.Millisecond
	parent, dir := subdir(t, f, root)
	srv := newEtagServer(api, dir)
	srv.trackDeletes()
	held := holdAnswer(api)
	putFile(t, f, parent, "s", "source")
	waitEntered(t, held.entered)
	f.beforeRenameSave = func() {
		f.beforeRenameSave = nil
		close(held.release)
		eventually(t, "the upload ending", func() bool { return len(spoolFiles(t, f)) == 0 })
	}
	if e := f.Rename(context.Background(), parent, "s", parent, "t", 0); e != syscall.Errno(0) {
		t.Fatalf("rename = %v", e)
	}
	waitNoPending(t, f)
	noSpoolFiles(t, f)
	if !srv.hasNode("t") || srv.hasNode("s") {
		t.Fatalf("server has t = %v, s = %v; want the upload's file under t only", srv.hasNode("t"), srv.hasNode("s"))
	}
}
