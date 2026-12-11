// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/jobs"
	"github.com/shukiv/selfcloud/internal/store"
)

// archiveUpload starts an upload of an import archive of length bytes, none of them sent, and returns the answer.
func (fx *importFixture) archiveUpload(t *testing.T, length int64, name string) *httptest.ResponseRecorder {
	t.Helper()
	return upSession(t, fx.s, fx.sess, "POST", "/api/v1/uploads", map[string]string{
		"Upload-Length": strconv.FormatInt(length, 10), "Upload-Metadata": md("kind", "import", "name", name)}, nil, 0)
}

// reservedOf is the account's reserved bytes, as the usage route reports them.
func reservedOf(t *testing.T, fx *importFixture) int64 {
	t.Helper()
	return usageOf(t, fx.s, fx.key, fx.acc.ID).ReservedBytes
}

// A member at quota cannot start an import upload of 2 MiB: the archive reserves its length like any upload. The
// length stays far below any test machine's free disk, so the disk check never answers before the quota check.
func TestImportArchiveIsReservedAgainstQuota(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/accounts/"+fx.acc.ID, fx.admin,
		map[string]any{"quota_bytes": 1 << 20}), http.StatusOK)
	rec := fx.archiveUpload(t, 2<<20, "big.zip")
	if rec.Code == http.StatusCreated || !strings.Contains(rec.Body.String(), "quota_exceeded") {
		t.Fatalf("import upload of 2 MiB at a 1 MiB quota = %d %s, want quota_exceeded", rec.Code, rec.Body.String())
	}
}

// The archive's reservation is held from its upload until its import ends, and released once however the import ends
// (done, cancelled, failed, expired). Another upload's reservation in the folder must survive it, so a second release
// would show as 0 instead of the other upload's bytes.
func TestImportArchiveReservationEndsOnce(t *testing.T) {
	parallelUnlessRace(t)
	for _, end := range []string{"done", "cancelled", "failed", "expired"} {
		t.Run(end, func(t *testing.T) {
			fx := newImportFixture(t)
			wantStatus(t, fx.archiveUpload(t, 5, "other.txt"), http.StatusCreated)
			data := zipArchive(t, [][2]string{{"a.txt", "1234567890"}})
			imp := fx.startOK(t, fx.archive(t, "one.zip", data), "")
			if got, want := reservedOf(t, fx), int64(len(data))+5; got != want {
				t.Fatalf("reserved while the archive is held = %d, want %d (the archive and the other upload)", got, want)
			}
			switch end {
			case "done":
				if err := fx.runJob(t); err != nil {
					t.Fatalf("import: %v", err)
				}
			case "cancelled":
				wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/cancel", nil), http.StatusOK)
				_ = fx.runJob(t)
			case "failed":
				fx.s.importFault = func(stage string) error {
					if stage == "stage" {
						return errors.New("the stage failed")
					}
					return nil
				}
				_ = fx.runJob(t)
				fx.s.importFault = nil
			case "expired":
				wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/pause", nil), http.StatusOK)
				if n, err := fx.s.store.ExpirePausedImports(context.Background(), time.Now().Add(time.Hour), 10); err != nil || n != 1 {
					t.Fatalf("expire: %d, %v", n, err)
				}
				_ = fx.runJob(t)
			}
			if got := reservedOf(t, fx); got != 5 {
				t.Fatalf("reserved after the import ended (%s) = %d, want the other upload's 5 only", end, got)
			}
		})
	}
}

// An account holds a limited number of import uploads that no import has claimed (default 3).
func TestImportArchiveUploadsAreCapped(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	for i := 0; i < 3; i++ {
		wantStatus(t, fx.archiveUpload(t, 4, fmt.Sprintf("a%d.zip", i)), http.StatusCreated)
	}
	rec := fx.archiveUpload(t, 4, "a3.zip")
	if rec.Code == http.StatusCreated || !strings.Contains(rec.Body.String(), "too_many_archives") {
		t.Fatalf("fourth unclaimed archive = %d %s, want too_many_archives", rec.Code, rec.Body.String())
	}
}

// An import upload that no import claimed expires after a day (imports.unclaimed_expiry_hours), even when uploads
// themselves live longer. Its reservation goes with it.
func TestImportArchiveUploadExpiresAfterADay(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t, func(c *config.Config) { c.Upload.Expiry = config.Duration(72 * time.Hour) })
	upl := fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"a.txt", "1"}}))
	expire := func(at time.Time) bool {
		var gone bool
		err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
			var err error
			gone, err = tx.DeleteExpiredUpload(context.Background(), fx.acc.ID, upl, at, time.Time{})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return gone
	}
	if expire(time.Now().Add(23 * time.Hour)) {
		t.Fatal("an unclaimed archive expired before a day")
	}
	if !expire(time.Now().Add(25 * time.Hour)) {
		t.Fatal("an unclaimed archive did not expire after a day")
	}
	if got := reservedOf(t, fx); got != 0 {
		t.Fatalf("reserved after the archive expired = %d, want 0", got)
	}
}

// A recount, run while an import holds its archive, keeps the archive's reservation on the staging folder; the two
// totals agree.
func TestRecountKeepsTheArchiveReservation(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	data := zipArchive(t, [][2]string{{"a.txt", "1"}})
	fx.startOK(t, fx.archive(t, "one.zip", data), "")
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		_, _, err := tx.RecountAccount(ctx, fx.acc.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := reservedOf(t, fx); got != int64(len(data)) {
		t.Fatalf("reserved after a recount = %d, want the archive's %d", got, len(data))
	}
	var counted, declared int64
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		var err error
		counted, declared, err = tx.ReservationTotals(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if counted != declared {
		t.Fatalf("reservation totals disagree after a recount: counted %d, declared %d", counted, declared)
	}
}

// A drop-link visitor cannot send an import archive, and nothing is reserved for the attempt.
func TestDropVisitorCannotUploadAnArchive(t *testing.T) {
	parallelUnlessRace(t)
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	tok := fx.visitDrop(t, secret, "")
	before := fx.reservedBytes(t)
	rec := createUpload(t, fx.s, tok, 1024, md("name", "x.zip", "kind", "import"))
	if rec.Code == http.StatusCreated || !strings.Contains(rec.Body.String(), "forbidden") {
		t.Fatalf("visitor's import upload = %d %s, want forbidden", rec.Code, rec.Body.String())
	}
	if got := fx.reservedBytes(t); got != before {
		t.Fatalf("reserved after the refused upload = %d, want %d", got, before)
	}
}

// The disk check before an entry counts the entry: an entry larger than the usable space pauses the import with
// storage_full, and no byte of it is written.
func TestImportEntryLargerThanTheDiskPauses(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 1024, nil }
	imp := fx.startOK(t, fx.archive(t, "big.zip", zipArchive(t, [][2]string{{"big.txt", strings.Repeat("0", 10240)}})), "")
	_ = fx.runJob(t)
	got := fx.get(t, imp.ID)
	if got.State != store.ImportPaused || got.PauseReason != string(apierr.StorageFull) || got.Files != 0 {
		t.Fatalf("entry of 10 KiB on 1 KiB usable: %+v, want paused with storage_full and no file", got)
	}
}

// TestImportEntryCheckSeesReservationMadeAfterIt: an entry is refused when a reservation takes the disk between the
// entry's arrival and its reservation's write. The competing upload is made at the before-reserve fault point, which
// runs outside every write, so the upload's own write is not blocked. The check that refuses the entry is the one inside
// the reservation's write, so a check made before the fault point does not see the upload and does not refuse the entry.
func TestImportEntryCheckSeesReservationMadeAfterIt(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 16<<10, nil }
	fx.s.cfg.Upload.MaxDiskSharePercent = 100
	imp := fx.startOK(t, fx.archive(t, "big.zip", zipArchive(t, [][2]string{{"big.txt", strings.Repeat("0", 10240)}})), "")
	taken := false
	fx.s.importFault = func(stage string) error {
		if stage == "before-reserve" && !taken {
			taken = true
			rec := createUpload(t, fx.s, fx.key, 10<<10, md("folder", fx.folder, "name", "competing.bin"))
			if rec.Code != http.StatusCreated {
				t.Errorf("competing upload status %d, want 201", rec.Code)
			}
		}
		return nil
	}
	_ = fx.runJob(t)
	fx.s.importFault = nil
	got := fx.get(t, imp.ID)
	if got.State != store.ImportPaused || got.PauseReason != string(apierr.StorageFull) || got.Files != 0 {
		t.Fatalf("entry admitted beside the competing upload: %+v, want paused with storage_full and no file", got)
	}
}

// TestImportEntryCountsPieceBytesInFlight: an import entry's reservation counts the piece bytes still arriving for
// one-request writes, as a zip start does. The disk has 16 KiB usable and 8 KiB of piece bytes are in flight; a 10 KiB
// entry alone would fit, so it is refused only because the in-flight bytes are counted.
func TestImportEntryCountsPieceBytesInFlight(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 16<<10, nil }
	fx.s.cfg.Upload.MaxDiskSharePercent = 100
	fx.s.oneFlight.mu.Lock()
	fx.s.oneFlight.total = 8 << 10
	fx.s.oneFlight.mu.Unlock()
	imp := fx.startOK(t, fx.archive(t, "big.zip", zipArchive(t, [][2]string{{"big.txt", strings.Repeat("0", 10240)}})), "")
	_ = fx.runJob(t)
	got := fx.get(t, imp.ID)
	if got.State != store.ImportPaused || got.PauseReason != string(apierr.StorageFull) || got.Files != 0 {
		t.Fatalf("entry admitted with 8 KiB of piece bytes in flight: %+v, want paused with storage_full and no file", got)
	}
}

// TestImportResumeReleasesItsStaleReservation: an import that stopped with its entry reserved resumes on a tight disk.
// The stale reservation is released before the entry is checked, and the release is saved, so the 10 KiB entry sees
// only its own bytes against 16 KiB usable and is admitted. If the release were not saved, the row would still count the
// stale 10 KiB, and the entry would be refused as the disk's total would be 20 KiB.
func TestImportResumeReleasesItsStaleReservation(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 16<<10, nil }
	fx.s.cfg.Upload.MaxDiskSharePercent = 100
	imp := fx.startOK(t, fx.archive(t, "big.zip", zipArchive(t, [][2]string{{"big.txt", strings.Repeat("0", 10240)}})), "")
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		im, err := tx.Import(ctx, imp.ID)
		if err != nil {
			return err
		}
		im.ReservedBytes = 10 << 10
		if err := tx.AdjustFolders(ctx, im.AccountID, store.FolderChange{FolderID: im.StagingFolderID,
			Change: store.UsageChange{Reserved: im.ReservedBytes}}); err != nil {
			return err
		}
		return tx.SaveImport(ctx, im, store.Now())
	}); err != nil {
		t.Fatal(err)
	}
	_ = fx.runJob(t)
	got := fx.get(t, imp.ID)
	if got.State != store.ImportDone || got.Files != 1 {
		t.Fatalf("resumed import with a stale 10 KiB reservation: %+v, want done with its one file", got)
	}
}

// TestImportPanicReleasesTheFlightLock: a panic inside an import's reservation does not leave the flight lock held, so
// the next one-request write is served. The fault point at before-reserve panics. Without a deferred release the lock
// stays held and the write waits forever; the timeout turns that into a failure.
func TestImportPanicReleasesTheFlightLock(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	minFree := uint64(fx.s.cfg.Storage.MinFree)
	fx.s.freeBytes = func(string) (uint64, error) { return minFree + 1<<20, nil }
	fx.startOK(t, fx.archive(t, "a.zip", zipArchive(t, [][2]string{{"a.txt", "x"}})), "")
	panicked := false
	fx.s.importFault = func(stage string) error {
		if stage == "before-reserve" && !panicked {
			panicked = true
			panic("the fault point panics")
		}
		return nil
	}
	_ = fx.runJob(t)
	fx.s.importFault = nil
	if !panicked {
		t.Fatal("the fault point was not reached")
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- rawCall(t, fx.s, "POST", "/api/v1/folders/"+fx.folder+"/files?"+q("/after.txt"), fx.key, "after", nil)
	}()
	select {
	case rec := <-done:
		wantStatus(t, rec, http.StatusCreated)
	case <-time.After(10 * time.Second):
		t.Fatal("a one-request write hangs after a panic in the reservation: the flight lock is still held")
	}
}

// A publish that writes one audit row per file floods the webhooks; the folder is reported once, as a copy reports a
// large tree.
func TestImportPublishDoesNotFloodWebhooks(t *testing.T) {
	t.Parallel()
	if store.WebhookFolderThreshold != 1000 {
		t.Fatalf("production webhook folder threshold = %d, want 1000", store.WebhookFolderThreshold)
	}
	wf := newWebhookFixtureWithStoreOptions(t, store.Options{WebhookFolderThreshold: 3})
	wf.create(t, map[string]any{"url": "https://hooks.example.com/in", "events": []string{"file.created"}})
	u, sess := verifiedUser(t, wf.s, wf.key, wf.acc.ID, "ann@example.com")
	pf, err := wf.s.store.PersonalFolder(context.Background(), wf.acc.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	fx := &importFixture{s: wf.s, key: wf.key, acc: wf.acc, user: u, sess: sess, folder: pf.ID}
	var entries [][2]string
	for i := 0; i < 4; i++ {
		entries = append(entries, [2]string{fmt.Sprintf("f%04d.txt", i), "x"})
	}
	seen := len(outboxOf(t, fx.s, fx.acc.ID))
	fx.startOK(t, fx.archive(t, "many.zip", zipArchive(t, entries)), "")
	// A run may yield after importYieldAfter, so keep running the job until it ends. The events are counted over all turns.
	for turn := 1; ; turn++ {
		err := fx.runJob(t)
		if errors.Is(err, jobs.ErrYield) && turn < 100 {
			continue
		}
		if err != nil {
			t.Fatalf("import, turn %d: %v", turn, err)
		}
		break
	}
	files := 0
	summaries := 0
	for _, ev := range outboxOf(t, fx.s, fx.acc.ID)[seen:] {
		if ev.Type == "file.created" {
			files++
			if strings.Contains(ev.Payload, `"subtree":true`) {
				summaries++
			}
		}
	}
	if files > 1 {
		t.Fatalf("%d file.created events, %d summaries for 4 files; want at most one folder summary", files, summaries)
	}
}

// An import whose job ended without finishing its cleanup gets a job again from the store's requeue.
func TestAbandonedImportIsQueuedAgain(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	imp := fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"a.txt", "1"}})), "")
	wantStatus(t, callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports/"+imp.ID+"/cancel", nil), http.StatusOK)
	ctx := context.Background()
	job, err := fx.s.store.ClaimJobOf(ctx, jobImport)
	if err != nil {
		t.Fatal(err)
	}
	// The job ends without its cleanup: the import is cancelled and has no job.
	if err := fx.s.store.FinishJob(ctx, job.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.s.store.ClaimJobOf(ctx, jobImport); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a job is queued for the lost import: %v", err)
	}
	if n, err := fx.s.requeueImports(ctx); err != nil || n != 1 {
		t.Fatalf("requeue: %d, %v; want one import queued again", n, err)
	}
	if err := fx.runJob(t); err != nil {
		t.Fatalf("the requeued cleanup: %v", err)
	}
	if n, err := fx.s.requeueImports(ctx); err != nil || n != 0 {
		t.Fatalf("after the cleanup: %d, %v; want nothing to queue", n, err)
	}
}

// The archive's digest is read or the import is refused: an empty hash would make different archives dedupe against
// each other.
func TestArchiveDigestErrorIsRefused(t *testing.T) {
	parallelUnlessRace(t)
	if _, err := importDigest(&store.Upload{HashState: []byte("not a hash state"), Length: 3}); err == nil {
		t.Fatal("a digest that cannot be read was accepted")
	}
}

// A job's error names no server path and no SQL text: the user sees the code.
func TestImportFailureLeaksNoServerText(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	fx.s.importFault = func(stage string) error {
		if stage == "stage" {
			return errors.New("write /srv/selfcloud/blobs/blb_1: no such file or directory")
		}
		return nil
	}
	imp := fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"a.txt", "1"}})), "")
	_ = fx.runJob(t)
	fx.s.importFault = nil
	if got := fx.get(t, imp.ID); got.State != store.ImportFailed {
		t.Fatalf("state = %s, want failed", got.State)
	}
	rec := callSession(t, fx.s, fx.sess, "GET", "/api/v1/jobs/"+imp.Job, nil)
	wantStatus(t, rec, http.StatusOK)
	for _, leak := range []string{"/srv/selfcloud", "no such file"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("the job names %q: %s", leak, rec.Body.String())
		}
	}
}

// A cleanup that has not ended keeps its import's record: retention does not purge it.
func TestRetentionKeepsAnImportWhoseCleanupDidNotEnd(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	fx.s.importFault = func(stage string) error {
		switch stage {
		case "stage":
			return errors.New("the stage failed")
		case "cleanup":
			return errors.New("the store went away")
		}
		return nil
	}
	fx.startOK(t, fx.archive(t, "one.zip", zipArchive(t, [][2]string{{"a.txt", "1"}})), "")
	_ = fx.runJob(t)
	fx.s.importFault = nil
	n, err := fx.s.store.PurgeImports(context.Background(), time.Now().Add(time.Hour), 100)
	if err != nil || n != 0 {
		t.Fatalf("purge removed %d records of an import whose cleanup did not end (%v)", n, err)
	}
}

// The target directory is checked again at publish: moved to another folder between staging and publish, the import
// fails and writes nothing into the moved directory.
func TestImportTargetMovedBeforePublishFails(t *testing.T) {
	parallelUnlessRace(t)
	fx := newImportFixture(t)
	first := fx.startOK(t, fx.archive(t, "dir.zip", zipArchive(t, [][2]string{{"t/", ""}, {"t/a.txt", "1"}})), "")
	if err := fx.runJob(t); err != nil {
		t.Fatalf("first import: %v", err)
	}
	_ = first
	dir := fx.children(t)["t"]
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	// The user may write in both folders, so the role check alone does not refuse the moved directory.
	otherRoot, err := fx.s.store.RootNode(context.Background(), fx.acc.ID, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+otherRoot.ID+"/permissions/"+fx.user.ID, fx.key,
		map[string]any{"role": store.RoleEditor}), http.StatusOK)
	yielded := false
	fx.s.importFault = func(stage string) error {
		if stage == "publish" && !yielded {
			yielded = true
			return jobs.ErrYield
		}
		return nil
	}
	body := map[string]any{"source": "archive", "folder": fx.folder, "parent": dir.ID,
		"upload": fx.archive(t, "b.zip", zipArchive(t, [][2]string{{"b.txt", "2"}}))}
	rec := callSession(t, fx.s, fx.sess, "POST", "/api/v1/imports", body)
	wantStatus(t, rec, http.StatusAccepted)
	imp := decode[importJSON](t, rec)
	_ = fx.runJob(t) // yields at publish
	wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+dir.ID+"/move", fx.key,
		map[string]any{"folder": other.ID}), http.StatusOK)
	_ = fx.runJob(t)
	fx.s.importFault = nil
	got := fx.get(t, imp.ID)
	if got.State != store.ImportFailed || got.ErrorCode != string(apierr.Conflict) {
		t.Fatalf("after the move: %+v, want failed with conflict", got)
	}
}
