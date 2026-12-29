// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// eioFixture mounts doc with a held-open upload queue and a Notes buffer, so a note can be read back.
func eioFixture(t *testing.T) (*unchangedTree, *lockedBuffer) {
	t.Helper()
	notes := &lockedBuffer{}
	o := Options{SpoolQuiet: time.Hour, SpoolReserve: 0, MetaTimeout: 5 * time.Second, Notes: notes,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
	return bigDocFixture(t, o), notes
}

func removeSpoolData(t *testing.T, u *unchangedTree) {
	t.Helper()
	spool, ok := snapshotSpool(u.f, u.ino)
	if !ok {
		t.Fatal("no spool")
	}
	if err := os.Remove(spool.dataPath); err != nil {
		t.Fatal(err)
	}
}

func TestGetattrEndedRequestNotesWhy(t *testing.T) {
	u, notes := eioFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := u.f.Getattr(ctx, u.ino); e != syscall.EIO {
		t.Fatalf("Getattr = %v, want EIO", e)
	}
	if got := notes.String(); !strings.Contains(got, "file details not read") || !strings.Contains(got, "context canceled") {
		t.Fatalf("notes = %q, want the step and \"context canceled\"", got)
	}
}

func TestTruncateHandleLostDataFileNotesStep(t *testing.T) {
	u, notes := eioFixture(t)
	h := u.open(t, false)
	removeSpoolData(t, u)
	if e := u.f.TruncateHandle(h, 100); e != syscall.EIO {
		t.Fatalf("TruncateHandle = %v, want EIO", e)
	}
	if got := notes.String(); !strings.Contains(got, "truncating spool data file") || !strings.Contains(got, "no such file") {
		t.Fatalf("notes = %q, want the truncate step and its OS error", got)
	}
}

func TestReleaseLostDataFileNotesStep(t *testing.T) {
	u, notes := eioFixture(t)
	h := u.open(t, false)
	if e := u.f.TruncateHandle(h, 100); e != 0 {
		t.Fatal(e)
	}
	removeSpoolData(t, u)
	if e := u.f.Release(h); e != syscall.EIO {
		t.Fatalf("Release = %v, want EIO", e)
	}
	if got := notes.String(); !strings.Contains(got, "syncing spool data file") || !strings.Contains(got, "no such file") {
		t.Fatalf("notes = %q, want the sync step and its OS error", got)
	}
}

func TestNormalGetattrTruncateReleaseWriteNoNote(t *testing.T) {
	u, notes := eioFixture(t)
	if _, e := u.f.Getattr(context.Background(), u.ino); e != 0 {
		t.Fatalf("Getattr = %v", e)
	}
	h := u.open(t, false)
	if e := u.f.TruncateHandle(h, 100); e != 0 {
		t.Fatalf("TruncateHandle = %v", e)
	}
	u.release(t, h)
	if got := notes.String(); got != "" {
		t.Fatalf("notes = %q, want none", got)
	}
}
