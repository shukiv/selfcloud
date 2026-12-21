// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// dirFiles counts the regular files under dir; a missing directory has none.
func dirFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return err
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return n
}

// A completion that fails after the rename leaves nothing behind once the upload is deleted
// or expires.
func TestFailedCompletionLeavesNoFileOnDelete(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "f1.txt")))
	s.beforeCommitUpload = func() error { return errors.New("simulated failure after the rename") }
	if rec := piece(t, s, key, upl, 0, "abcd", nil); rec.Code == http.StatusNoContent {
		t.Fatal("completion succeeded despite the injected failure")
	}
	s.beforeCommitUpload = nil
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "blobs")); n != 1 {
		t.Fatalf("the rename should have left one blob file, found %d", n)
	}
	wantStatus(t, upCall(t, s, "DELETE", "/api/v1/uploads/"+upl, key, nil, nil, 0), 204)
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "blobs")); n != 0 {
		t.Errorf("blob files after DELETE = %d, want 0", n)
	}
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "uploads", accID)); n != 0 {
		t.Errorf("upload files after DELETE = %d, want 0", n)
	}
}

func TestFailedCompletionLeavesNoFileOnExpiry(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) { c.Upload.Expiry = config.Duration(time.Hour) })
	upl := uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "f2.txt")))
	s.beforeCommitUpload = func() error { return errors.New("simulated failure after the rename") }
	_ = piece(t, s, key, upl, 0, "abcd", nil)
	s.beforeCommitUpload = nil
	sw := sweep.New(sweep.Options{Store: s.store, Blobs: s.blobs, DeleteGrace: time.Hour, Interval: time.Hour,
		UploadExpiry: time.Hour})
	if _, err := sw.Once(context.Background(), store.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "blobs")); n != 0 {
		t.Errorf("blob files after expiry = %d, want 0", n)
	}
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "uploads", accID)); n != 0 {
		t.Errorf("upload files after expiry = %d, want 0", n)
	}
}

// Completion runs on a context detached from the request, so a client that disconnects at
// the last byte does not roll back the finished work.
func TestCompletionSurvivesClientDisconnect(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "gone-client.txt")))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("PATCH", "/api/v1/uploads/"+upl, strings.NewReader("abcd")).WithContext(ctx)
	req.ContentLength = 4
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Content-Type", uploadBodyType)
	req.Header.Set("Upload-Offset", "0")
	// The client goes away while the commit is running.
	s.beforeCommitUpload = func() error { cancel(); return nil }
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	s.beforeCommitUpload = nil
	wantStatus(t, rec, 204)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != "abcd" {
		t.Errorf("contents = %q", got)
	}
}

// Open uploads are capped per caller and per account.
func TestUploadOpenCaps(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) { c.Upload.MaxOpenPerPrincipal = 2 })
	for i := 0; i < 2; i++ {
		uploadID(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", fmt.Sprintf("o%d.txt", i))))
	}
	e := wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "o2.txt")), 429, apierr.TooManyUploads)
	if e.Details["scope"] != "caller" {
		t.Errorf("details = %v", e.Details)
	}
	// The account cap counts every caller: a second key of the account cannot exceed it either.
	s2, key2, acc2, f2 := uploadSetup(t, func(c *config.Config) {
		c.Upload.MaxOpenPerPrincipal = 10
		c.Upload.MaxOpenPerAccount = 3
	})
	_ = accID
	second := call(t, s2, "POST", "/api/v1/accounts/"+acc2+"/keys", adminKey(t, s2), map[string]any{"name": "two"})
	wantStatus(t, second, 201)
	key3 := decode[createdKey](t, second).Key
	for i := 0; i < 3; i++ {
		uploadID(t, createUpload(t, s2, key2, 1, md("folder", f2.ID, "name", fmt.Sprintf("a%d.txt", i))))
	}
	e = wantError(t, createUpload(t, s2, key3, 1, md("folder", f2.ID, "name", "x.txt")), 429, apierr.TooManyUploads)
	if e.Details["scope"] != "account" {
		t.Errorf("details = %v", e.Details)
	}
}

// Creation is rate limited per caller.
func TestUploadCreationRateLimited(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	// Production allows 60 a minute, refilling at one a second; a test with a slow race build would
	// earn a token mid-loop, so the test uses a bucket of five that cannot refill meanwhile.
	s.limits["upload.create"] = newLimiterRate(5, time.Hour)
	for i := 0; i < 5; i++ {
		// Zero-length files complete at once, so they hold no open slot.
		wantStatus(t, createUpload(t, s, key, 0, md("folder", f.ID, "name", fmt.Sprintf("r%d.txt", i))), 201)
	}
	wantError(t, createUpload(t, s, key, 0, md("folder", f.ID, "name", "r5.txt")), 429, apierr.RateLimited)
}

// The disk check counts every open upload's unwritten bytes, not just the new piece.
func TestDiskCheckCountsReservations(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t, func(c *config.Config) { c.Upload.MaxDiskSharePercent = 100 })
	s.freeBytes = func(string) (uint64, error) { return 100, nil }
	upl := uploadID(t, createUpload(t, s, key, 60, md("folder", f.ID, "name", "d60.bin")))
	wantError(t, createUpload(t, s, key, 50, md("folder", f.ID, "name", "d50.bin")), 507, apierr.StorageFull)
	wantStatus(t, piece(t, s, key, upl, 0, strings.Repeat("x", 60), nil), 204)
	// Written, so the reservation is gone and the second upload fits.
	wantStatus(t, createUpload(t, s, key, 90, md("folder", f.ID, "name", "d90.bin")), 201)
}

// A checksummed piece that is cut short cannot be verified, so it is dropped whole.
func TestCutShortChecksummedPieceIsDropped(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "cut.bin")))
	body := io.MultiReader(strings.NewReader("abc"), brokenReader{})
	rec := upCall(t, s, "PATCH", "/api/v1/uploads/"+upl, key, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "0", "Upload-Checksum": "sha256 " + b64sum("abcdef")}, body, 6)
	wantError(t, rec, 400, apierr.InvalidRequest)
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "0" {
		t.Errorf("offset after cut-short checksummed piece = %s, want 0", h.Header().Get("Upload-Offset"))
	}
	if fi, err := os.Stat(uploadFile(s, accID, upl)); err != nil || fi.Size() != 0 {
		t.Errorf("file after cut-short checksummed piece: %v, %v", fi, err)
	}
}

// A creation-with-upload that fails deletes the upload, row and file.
func TestFailedCreationWithBodyDeletesUpload(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	body := io.MultiReader(strings.NewReader("abc"), brokenReader{})
	rec := upCall(t, s, "POST", "/api/v1/uploads", key, map[string]string{
		"Upload-Length": "10", "Upload-Metadata": md("folder", f.ID, "name", "cwb.bin"),
		"Content-Type": uploadBodyType}, body, 10)
	wantError(t, rec, 400, apierr.InvalidRequest)
	if n := dirFiles(t, filepath.Join(s.cfg.DataDir, "uploads", accID)); n != 0 {
		t.Errorf("upload files after failed creation = %d, want 0", n)
	}
	page, _, err := s.store.AuditLog(context.Background(), accID, "", true, store.Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range page {
		if e.Action == "upload.delete" && e.Details["reason"] == "creation failed" {
			found = true
		}
	}
	if !found {
		t.Error("no audited upload.delete for the failed creation")
	}
}

// A missing file of an upload with nothing recorded is made again, not a 500.
func TestMissingFileWithNothingRecordedIsRecreated(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "re.txt")))
	if err := os.Remove(uploadFile(s, accID, upl)); err != nil {
		t.Fatal(err)
	}
	rec := piece(t, s, key, upl, 0, "hello", nil)
	wantStatus(t, rec, 204)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != "hello" {
		t.Errorf("contents = %q", got)
	}
}

// stopWriter is a response writer whose read deadline can be pulled in, as a server connection's is.
// The first deadline set in the past (what a stop does) closes stopped and records when it happened.
type stopWriter struct {
	*httptest.ResponseRecorder
	stopped chan struct{}
	once    sync.Once
	at      time.Time
}

func (w *stopWriter) SetReadDeadline(t time.Time) error {
	if !t.After(time.Now().Add(time.Second)) {
		w.once.Do(func() {
			w.at = time.Now()
			close(w.stopped)
		})
	}
	return nil
}

// startPiece starts a PATCH in a goroutine, writing with w, and closes done when it ends.
func startPiece(t *testing.T, s *Server, key, upl string, offset, length int64, body io.Reader, w http.ResponseWriter) <-chan struct{} {
	t.Helper()
	req := httptest.NewRequest("PATCH", "/api/v1/uploads/"+upl, body)
	req.ContentLength = length
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Content-Type", uploadBodyType)
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(w, req)
	}()
	return done
}

// stallBody sends some bytes and then stalls, as a half-open connection does, until stopped or
// released. Then it fails the way a dropped connection does.
type stallBody struct {
	head     io.Reader
	stopped  <-chan struct{}
	released <-chan struct{}
}

func (b *stallBody) Read(p []byte) (int, error) {
	if b.head != nil {
		n, err := b.head.Read(p)
		if err == io.EOF {
			b.head = nil
			if n > 0 {
				return n, nil
			}
		} else {
			return n, err
		}
	}
	select {
	case <-b.stopped:
	case <-b.released:
	}
	return 0, io.ErrUnexpectedEOF
}

// waitForStall waits until the slot's holder has sent no body byte for uploadSlotStall.
func waitForStall(t *testing.T, s *Server, upl string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.uploadSlotMu.Lock()
		slot := s.uploadSlots[upl]
		stalled := slot != nil && slot.stalled(s.uploadSlotStall)
		s.uploadSlotMu.Unlock()
		if stalled {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the slot's holder never stalled")
		}
		time.Sleep(time.Millisecond)
	}
}

// A half-open holder's bytes still become durable when it is stopped, and the next piece goes on from
// the new offset rather than sending them again.
func TestStoppedHolderKeepsItsBytesForTheNextPiece(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = time.Second
	s.uploadSlotStall = 50 * time.Millisecond
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "stall.bin")))
	stopped := make(chan struct{})
	released := make(chan struct{})
	defer close(released)
	holder := &stopWriter{ResponseRecorder: httptest.NewRecorder(), stopped: stopped}
	done := startPiece(t, s, key, upl, 0, 6, &stallBody{
		head: strings.NewReader("abc"), stopped: stopped, released: released}, holder)
	waitForSlot(t, s, upl)
	waitForStall(t, s, upl)

	// A retry at the durable offset stops the stalled holder; its three bytes then become durable, so
	// the retry is refused and the next piece starts at the new offset.
	e := wantError(t, piece(t, s, key, upl, 0, "zzz", nil), 409, apierr.UploadOffsetMismatch)
	if e.Details["offset"] != float64(3) {
		t.Errorf("the mismatch names offset %v, want 3", e.Details["offset"])
	}
	<-done
	if holder.Code != 400 {
		t.Errorf("holder answered %d, want 400 for the cut-short piece", holder.Code)
	}
	rec := piece(t, s, key, upl, 3, "def", nil)
	wantStatus(t, rec, 204)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != "abcdef" {
		t.Errorf("contents = %q", got)
	}
}

// A live piece is not stopped by a stale request at an older offset: the stale one is refused before
// it reaches the slot, and the live one finishes with its new offset.
func TestLivePieceIsNotStoppedByAStaleOffset(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 100 * time.Millisecond
	s.uploadSlotStall = time.Second
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "live.bin")))
	wantStatus(t, piece(t, s, key, upl, 0, "abc", nil), 204)

	pr, pw := io.Pipe()
	holder := &stopWriter{ResponseRecorder: httptest.NewRecorder(), stopped: make(chan struct{})}
	done := startPiece(t, s, key, upl, 3, 3, pr, holder)
	if _, err := pw.Write([]byte("d")); err != nil {
		t.Fatal(err)
	}
	waitForSlot(t, s, upl)
	e := wantError(t, piece(t, s, key, upl, 0, "zz", nil), 409, apierr.UploadOffsetMismatch)
	if e.Details["offset"] != float64(3) {
		t.Errorf("the mismatch names offset %v, want 3", e.Details["offset"])
	}
	select {
	case <-holder.stopped:
		t.Error("the stale piece stopped the live holder")
	default:
	}
	if _, err := pw.Write([]byte("ef")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	<-done
	wantStatus(t, holder.ResponseRecorder, 204)
	if got := holder.Header().Get("Upload-Offset"); got != "6" {
		t.Errorf("the live piece ended at offset %s, want 6", got)
	}
}

// A live holder with no body bytes for uploadSlotStall is stopped: a retry at the durable offset takes
// the slot within uploadSlotWait and finishes the upload.
func TestHalfOpenHolderIsRetriedAtTheDurableOffset(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 2 * time.Second
	s.uploadSlotStall = 150 * time.Millisecond
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "half.bin")))
	stopped := make(chan struct{})
	released := make(chan struct{})
	defer close(released)
	holder := &stopWriter{ResponseRecorder: httptest.NewRecorder(), stopped: stopped}
	done := startPiece(t, s, key, upl, 0, 6, &stallBody{stopped: stopped, released: released}, holder)
	waitForSlot(t, s, upl)

	started := time.Now()
	rec := piece(t, s, key, upl, 0, "abcdef", nil)
	wantStatus(t, rec, 204)
	<-done
	if holder.at.IsZero() || holder.at.Sub(started) < s.uploadSlotStall-20*time.Millisecond {
		t.Errorf("the holder was stopped %v after the retry began, want at least %v", holder.at.Sub(started),
			s.uploadSlotStall)
	}
	if holder.Code != 400 {
		t.Errorf("holder answered %d, want 400 for the cut-short piece", holder.Code)
	}
}

// A newcomer at the same offset as a live holder waits for it and gets locked; it never stops the live
// piece, which goes on to finish.
func TestLiveHolderIsNotStoppedByASameOffsetNewcomer(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 100 * time.Millisecond
	s.uploadSlotStall = time.Second
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "same.bin")))
	pr, pw := io.Pipe()
	holder := &stopWriter{ResponseRecorder: httptest.NewRecorder(), stopped: make(chan struct{})}
	done := startPiece(t, s, key, upl, 0, 6, pr, holder)
	if _, err := pw.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	waitForSlot(t, s, upl)
	wantError(t, piece(t, s, key, upl, 0, "zz", nil), 409, apierr.Locked)
	select {
	case <-holder.stopped:
		t.Error("the newcomer stopped the live holder")
	default:
	}
	if _, err := pw.Write([]byte("cdef")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	<-done
	wantStatus(t, holder.ResponseRecorder, 204)
}

// A commit that meets a live piece waits its turn without stopping it, so the live piece is never cut
// off with 499, and the commit gets locked.
func TestCommitWaitsForALivePieceWithoutStoppingIt(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 100 * time.Millisecond
	s.uploadSlotStall = time.Second
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "commitlive.bin")))
	pr, pw := io.Pipe()
	holder := &stopWriter{ResponseRecorder: httptest.NewRecorder(), stopped: make(chan struct{})}
	done := startPiece(t, s, key, upl, 0, 6, pr, holder)
	if _, err := pw.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	waitForSlot(t, s, upl)
	rec := upCall(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key,
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(`{}`), 2)
	wantError(t, rec, 409, apierr.Locked)
	select {
	case <-holder.stopped:
		t.Error("the commit stopped the live piece")
	default:
	}
	if _, err := pw.Write([]byte("cdef")); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	<-done
	wantStatus(t, holder.ResponseRecorder, 204)
}

// A holder that does not let go in time keeps the slot, and the new request gets 409 locked.
func TestSlotHolderThatStaysGivesLocked(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 100 * time.Millisecond
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "stuck.bin")))
	stopped := make(chan struct{})
	released := make(chan struct{})
	defer close(released)
	// The holder ignores the stop: its writer does not implement deadlines.
	holder := httptest.NewRecorder()
	done := startPiece(t, s, key, upl, 0, 6, &stallBody{stopped: stopped, released: released}, holder)
	waitForSlot(t, s, upl)
	wantError(t, piece(t, s, key, upl, 0, "zz", nil), 409, apierr.Locked)
	_ = done
}

// waitForSlot waits until a request holds the upload's PATCH slot.
func waitForSlot(t *testing.T, s *Server, upl string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.uploadSlotMu.Lock()
		_, busy := s.uploadSlots[upl]
		s.uploadSlotMu.Unlock()
		if busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no request took the slot")
		}
		time.Sleep(time.Millisecond)
	}
}

// Creating, terminating and expiring uploads are audited, expiry as the system.
func TestUploadsAreAudited(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) { c.Upload.Expiry = config.Duration(time.Hour) })
	gone := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "a1.txt")))
	wantStatus(t, upCall(t, s, "DELETE", "/api/v1/uploads/"+gone, key, nil, nil, 0), 204)
	expired := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "a2.txt")))
	sw := sweep.New(sweep.Options{Store: s.store, Blobs: s.blobs, DeleteGrace: time.Hour, Interval: time.Hour,
		UploadExpiry: time.Hour})
	if _, err := sw.Once(context.Background(), store.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	entries, _, err := s.store.AuditLog(context.Background(), accID, "", true, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]*store.AuditEntry{}
	for _, e := range entries {
		seen[e.Action+" "+e.Target] = e
	}
	if seen["upload.create "+gone] == nil || seen["upload.delete "+gone] == nil {
		t.Errorf("create/delete not audited: %v", seen)
	}
	if e := seen["upload.expire "+expired]; e == nil || e.ActorKind != "system" {
		t.Errorf("expiry not audited as system: %+v", e)
	}
}

// A completion that meets a taken name waits for a commit, the file stays where it is, and
// the owner commits it under another name.
func TestAwaitingCommitAndCommit(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 2, md("folder", f.ID, "name", "y.txt")))
	putNode(t, s, key, f.ID, "/y.txt", "taken")
	blobsBefore := dirFiles(t, filepath.Join(s.cfg.DataDir, "blobs"))

	rec := piece(t, s, key, upl, 0, "ab", nil)
	e := wantError(t, rec, 409, apierr.Conflict)
	if e.Details == nil {
		t.Fatal("no details")
	}
	if rec.Header().Get(stateHeader) != awaitingState || rec.Header().Get("Location") == "" {
		t.Errorf("awaiting headers = %v", rec.Header())
	}
	if h := headUpload(t, s, key, upl); h.Header().Get(stateHeader) != awaitingState || h.Header().Get("Upload-Offset") != "2" {
		t.Errorf("HEAD while waiting = %v", h.Header())
	}
	if dirFiles(t, filepath.Join(s.cfg.DataDir, "blobs")) != blobsBefore {
		t.Error("a waiting upload moved its file into blobs/")
	}
	if dirFiles(t, filepath.Join(s.cfg.DataDir, "uploads", accID)) != 1 {
		t.Error("the waiting upload's file is not under uploads/")
	}

	// Only the owner may commit: another key of the account gets not_found.
	other := call(t, s, "POST", "/api/v1/accounts/"+accID+"/keys", adminKey(t, s), map[string]any{"name": "o"})
	wantStatus(t, other, 201)
	otherKey := decode[createdKey](t, other).Key
	wantError(t, upCall(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", otherKey,
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(`{"name":"y2.txt"}`), 17), 404, apierr.NotFound)

	// Commit under a free name: 201 with the node, and the upload is gone.
	rec2 := upCall(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key,
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(`{"name":"y2.txt"}`), 17)
	wantStatus(t, rec2, 201)
	n := decode[nodeJSON](t, rec2)
	if n.Name != "y2.txt" || fileBody(t, s, key, n.ID) != "ab" {
		t.Errorf("committed node = %+v", n)
	}
	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)
	if dirFiles(t, filepath.Join(s.cfg.DataDir, "uploads", accID)) != 0 {
		t.Error("committed upload's file is still under uploads/")
	}
}

// Committing an upload that is not waiting for a name is a conflict.
func TestCommitOnlyWhileAwaiting(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "nw.txt")))
	wantError(t, upCall(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key,
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(`{}`), 2), 409, apierr.Conflict)
	// Unknown fields are refused, as in the rest of the API.
	wantError(t, upCall(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key,
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(`{"x":1}`), 7), 400, apierr.InvalidRequest)
	_ = strconv.Itoa
}
