// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// heldFixture is an account on a disk with 100 KiB usable and a share of 50%, so the account may hold 50 KiB.
type heldFixture struct {
	s   *Server
	key string
	acc string
	fld string
}

func newHeldFixture(t *testing.T) *heldFixture {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{})
	minFree := uint64(s.cfg.Storage.MinFree)
	s.freeBytes = func(string) (uint64, error) { return minFree + 100<<10, nil }
	s.cfg.Upload.MaxDiskSharePercent = 50
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	f := newFolder(t, s, key, acc.ID, "Docs")
	return &heldFixture{s: s, key: key, acc: acc.ID, fld: f.ID}
}

func (fx *heldFixture) held(t *testing.T) int64 {
	t.Helper()
	n, err := fx.s.store.HeldBytes(context.Background(), fx.acc)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPurgedContentCountsAgainstTheAccountShare: an account that uploads 30 KiB and purges it still holds those bytes
// on disk until blobs.delete_grace ends. A new 30 KiB upload fits the share only if those bytes are ignored (30 < 50,
// but 60 > 50), so it is refused as storage_full, scope account, with the held bytes in the details.
func TestPurgedContentCountsAgainstTheAccountShare(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	const size = 30 << 10
	n := putNode(t, fx.s, fx.key, fx.fld, "/big.bin", incompressible(size))
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID+"?permanent=true", fx.key, nil), 204)
	if got := fx.held(t); got != size {
		t.Fatalf("held bytes after the purge = %d, want %d", got, size)
	}
	rec := createUpload(t, fx.s, fx.key, size, md("folder", fx.fld, "name", "again.bin"))
	wantError(t, rec, http.StatusInsufficientStorage, "storage_full")
	if d := decodeErrorDetails(t, rec); d["scope"] != "account" || d["held_bytes"] != float64(size) {
		t.Fatalf("details = %v, want scope account and held_bytes %d", d, size)
	}
	// The one-request write is held to the same rule.
	rec = rawCall(t, fx.s, "POST", "/api/v1/folders/"+fx.fld+"/files?"+q("/again.bin"), fx.key, incompressible(size), nil)
	wantError(t, rec, http.StatusInsufficientStorage, "storage_full")
	if d := decodeErrorDetails(t, rec); d["scope"] != "account" || d["held_bytes"] != float64(size) {
		t.Fatalf("one-request details = %v, want scope account and held_bytes %d", d, size)
	}
}

// TestUploadWithoutAPurgeFitsTheShare is the control: the same sequence without the purge is allowed, since the 30 KiB
// that the account still has are counted by its usage, not as held bytes.
func TestUploadWithoutAPurgeFitsTheShare(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	const size = 30 << 10
	putNode(t, fx.s, fx.key, fx.fld, "/big.bin", incompressible(size))
	if got := fx.held(t); got != 0 {
		t.Fatalf("held bytes with the file in place = %d, want 0", got)
	}
	rec := createUpload(t, fx.s, fx.key, size, md("folder", fx.fld, "name", "again.bin"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload without a purge = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

// TestCopiesHoldNothingBeyondTheirUsage: a file copied several times shares one blob while usage counts each copy, so the
// difference is negative: the held bytes are 0 and an upload of 30 KiB is not refused for them.
func TestCopiesHoldNothingBeyondTheirUsage(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	const size = 10 << 10
	n := putNode(t, fx.s, fx.key, fx.fld, "/one.bin", incompressible(size))
	for _, name := range []string{"c1.bin", "c2.bin", "c3.bin"} {
		wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+n.ID+"/copy", fx.key, map[string]any{"name": name}), 201)
	}
	if got := fx.held(t); got != 0 {
		t.Fatalf("held bytes of a file and its copies = %d, want 0", got)
	}
	rec := createUpload(t, fx.s, fx.key, 30<<10, md("folder", fx.fld, "name", "more.bin"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload beside copies = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func newImportShareFixture(t *testing.T) *importFixture {
	t.Helper()
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 100<<10, nil }
	fx.s.cfg.Upload.MaxDiskSharePercent = 50
	return fx
}

// The second entry fits the 50 KiB share exactly, even with the archive and first file still on disk.
func TestImportShareExcludesOwnArchiveAndStagedFiles(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportShareFixture(t)
	entries := [][2]string{
		{"first.bin", strings.Repeat(incompressible(5<<10), 4)},
		{"second.bin", strings.Repeat(incompressible(10<<10), 5)},
	}
	imp := fx.startOK(t, fx.archive(t, "files.zip", zipArchive(t, entries)), "")
	if err := fx.runJob(t); err != nil {
		t.Fatal(err)
	}
	got := fx.get(t, imp.ID)
	if got.State != store.ImportDone || got.Files != 2 {
		t.Fatalf("import state = %s, reason = %s, files = %d, want done with 2 files", got.State, got.PauseReason, got.Files)
	}
	top := fx.children(t)
	for _, e := range entries {
		if n := top[e[0]]; n.Kind != store.KindFile || n.Size != int64(len(e[1])) {
			t.Errorf("published %s = %+v, want a file of %d bytes", e[0], n, len(e[1]))
		}
	}
}

// A 20 KiB upload fits alongside either the archive or its staged file, but together they exceed the share.
func TestUploadShareCountsImportArchiveAndStagedFiles(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportShareFixture(t)
	const size = 20 << 10
	data := zipArchive(t, [][2]string{{"first.bin", incompressible(size)}})
	fx.startOK(t, fx.archive(t, "files.zip", data), "")
	checked := false
	fx.s.importFault = func(stage string) error {
		if stage == "publish" {
			checked = true
			rec := createUpload(t, fx.s, fx.key, size, md("folder", fx.folder, "name", "other.bin"))
			wantError(t, rec, http.StatusInsufficientStorage, "storage_full")
			want := len(data) + size
			if d := decodeErrorDetails(t, rec); d["scope"] != "account" || d["held_bytes"] != float64(want) {
				t.Fatalf("details = %v, want scope account and held_bytes %d", d, want)
			}
		}
		return nil
	}
	if err := fx.runJob(t); err != nil {
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("import did not reach publish")
	}
}

// The entry alone exceeds the 50 KiB share but fits on the 100 KiB disk.
func TestImportEntryLargerThanSharePauses(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportShareFixture(t)
	data := zipArchive(t, [][2]string{{"big.bin", strings.Repeat(incompressible(10<<10), 6)}})
	imp := fx.startOK(t, fx.archive(t, "big.zip", data), "")
	if err := fx.runJob(t); err != nil {
		t.Fatal(err)
	}
	got := fx.get(t, imp.ID)
	if got.State != store.ImportPaused || got.PauseReason != "storage_full" || got.Files != 0 {
		t.Fatalf("entry over share: %+v, want paused with storage_full and no file", got)
	}
}

// TestImportEntryCountsHeldBytesAgainstTheShare: the entry reservation holds the account to its 50 KiB share with the bytes
// it keeps on disk beyond its usage. A 20 KiB entry alone fits; with 40 KiB held (purged content) it does not, so the
// import pauses with storage_full and writes nothing.
func TestImportEntryCountsHeldBytesAgainstTheShare(t *testing.T) {
	t.Parallel()
	fx := newImportShareFixture(t)
	imp := fx.startOK(t, fx.archive(t, "big.zip", zipArchive(t, [][2]string{{"big.txt", strings.Repeat("0", 20<<10)}})), "")
	held, err := fx.s.store.HeldBytes(context.Background(), fx.acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if extra := int64(40<<10) - held; extra > 0 {
		updateRow(t, fx, `INSERT INTO blobs (id, account_id, size, sha256, state, delete_after, created_at)
			VALUES ('blb_held', ?, ?, '00', 'orphan', 1, 0)`, fx.acc.ID, extra)
	}
	if got, err := fx.s.store.HeldBytes(context.Background(), fx.acc.ID); err != nil || got != 40<<10 {
		t.Fatalf("held bytes = %d, %v; want %d", got, err, 40<<10)
	}
	_ = fx.runJob(t)
	got := fx.get(t, imp.ID)
	if got.State != store.ImportPaused || got.PauseReason != "storage_full" || got.Files != 0 {
		t.Fatalf("entry beside held bytes: %+v, want paused with storage_full and no file", got)
	}
}
