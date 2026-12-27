// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLookupSeesFileCommittedAfterListingWasRead forces the order of a race: Lookup reads the folder listing, then this
// mount's own upload of the file commits (dropping the spool and the cached listing), then Lookup takes the lock. The
// create with O_TRUNC must still land on the committed file, never on a second new file of the same name.
func TestLookupSeesFileCommittedAfterListingWasRead(t *testing.T) {
	f, _, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil },
		ReadTimeout: 30 * time.Second, MetaTimeout: 5 * time.Second})
	a, h, e := f.Create(context.Background(), parent, "flags.txt")
	if e != 0 {
		t.Fatal(e)
	}
	if _, e = f.Write(h, 0, []byte("keep")); e != 0 {
		t.Fatal(e)
	}
	fired := 0
	lookupAfterListing = func() {
		lookupAfterListing = nil
		fired++
		if e := f.Release(h); e != 0 {
			t.Error(e)
		}
		waitNoPending(t, f)
	}
	t.Cleanup(func() { lookupAfterListing = nil })
	attr, _, e := f.CreateFlags(context.Background(), parent, "flags.txt", uint32(syscall.O_TRUNC))
	if e != 0 {
		t.Fatal(e)
	}
	if fired != 1 {
		t.Fatalf("hook fired %d times", fired)
	}
	if attr.Ino != a.Ino {
		t.Fatalf("create returned inode %d, want the committed file %d", attr.Ino, a.Ino)
	}
	if spool, ok := snapshotSpool(f, a.Ino); !ok || spool.size != 0 {
		t.Fatalf("O_TRUNC kept %d bytes", spool.size)
	}
}

// TestConflictNameFallbackWritesOneNote: a new file whose name the server has taken is saved as a conflict copy, and
// the mount says so once, naming both names.
func TestConflictNameFallbackWritesOneNote(t *testing.T) {
	var noted lockedBuffer
	f, api, parent := writeTree(t, Options{SpoolQuiet: 0, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Notes: &noted})
	var last UploadTarget
	api.createUploadFn = func(_ context.Context, tg UploadTarget, _ int64) (string, error) {
		last = tg
		if tg.Name == "new.txt" {
			return "", ErrNameTaken
		}
		api.uploads["upl_newconflict"] = nil
		return "upl_newconflict", nil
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
	if last.Name == "new.txt" || last.OnConflict != "rename" {
		t.Fatalf("upload target %+v", last)
	}
	out := notesOf(&noted)
	if got := countNotes(out, "was saved as"); got != 1 {
		t.Fatalf("notes = %q, want one conflict note", out)
	}
	want := "new.txt was saved as " + last.Name + " because new.txt already exists on the server"
	if !strings.Contains(out, want) {
		t.Fatalf("notes = %q, want %q", out, want)
	}
}
