// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// purgeAndAge puts a file of size bytes, purges it, lets one sweep pass mark its blob an orphan, and sets the orphan
// as purged age ago (grace is 7 days). It returns the sweep options the housekeeping uses.
func purgeAndAge(t *testing.T, fx *heldFixture, name string, size int, age time.Duration) sweep.Options {
	t.Helper()
	return purgeAndAgeShare(t, fx, name, size, age, 20)
}

// purgeAndAgeShare is purgeAndAge with the share, in percent of the 100 KiB usable, set after the purge.
func purgeAndAgeShare(t *testing.T, fx *heldFixture, name string, size int, age time.Duration, percent int) sweep.Options {
	t.Helper()
	n := putNode(t, fx.s, fx.key, fx.fld, "/"+name, incompressible(size))
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID+"?permanent=true", fx.key, nil), 204)
	// The share drops after the write, so a purge that fitted the share now puts the account near or over it.
	fx.s.cfg.Upload.MaxDiskSharePercent = percent
	opts := fx.s.sweepOptions()
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	grace := 7 * 24 * time.Hour
	after := time.Now().Add(grace - age).UnixMilli()
	rawExec(t, fx.s, `UPDATE blobs SET delete_after = ? WHERE state = 'orphan' AND account_id = ? AND size = ?`,
		after, fx.acc, size)
	return opts
}

func (fx *heldFixture) blobRows(t *testing.T, where string) int {
	t.Helper()
	db, err := sql.Open("sqlite", fx.s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM blobs WHERE account_id = ? AND `+where, fx.acc).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (fx *heldFixture) tryUpload(t *testing.T, size int64) int {
	t.Helper()
	return createUpload(t, fx.s, fx.key, size, md("folder", fx.fld, "name", "again.bin")).Code
}

// TestSweepFreesAnOverShareAccountsOldPurge: an account whose purged content puts it over its share has the orphan that
// was purged 2 days ago freed by one sweep pass, and can upload again.
func TestSweepFreesAnOverShareAccountsOldPurge(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	opts := purgeAndAge(t, fx, "big.bin", 30<<10, 48*time.Hour)
	if code := fx.tryUpload(t, 10<<10); code != http.StatusInsufficientStorage {
		t.Fatalf("upload before the sweep = %d, want 507", code)
	}
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 0 {
		t.Errorf("orphan rows after the pass = %d, want 0", n)
	}
	if n := blobFiles(t, fx.s); n != 0 {
		t.Errorf("blob files after the pass = %d, want 0", n)
	}
	if code := fx.tryUpload(t, 10<<10); code != http.StatusCreated {
		t.Fatalf("upload after the sweep = %d, want 201", code)
	}
}

// TestSweepKeepsAFreshPurge: content purged 1 hour ago is kept even over the share.
func TestSweepKeepsAFreshPurge(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	opts := purgeAndAge(t, fx, "big.bin", 30<<10, time.Hour)
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 1 {
		t.Errorf("orphan rows after the pass = %d, want 1", n)
	}
	if code := fx.tryUpload(t, 10<<10); code != http.StatusInsufficientStorage {
		t.Fatalf("upload after the sweep = %d, want 507", code)
	}
}

// TestSweepKeepsGraceUnderShare: an account within its share keeps its 2-day-old orphan.
func TestSweepKeepsGraceUnderShare(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	opts := purgeAndAge(t, fx, "small.bin", 10<<10, 48*time.Hour)
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 1 {
		t.Errorf("orphan rows after the pass = %d, want 1", n)
	}
}

// TestSweepReliefKeepsLiveFiles: relief frees the old orphan and touches nothing a node or a version refers to.
func TestSweepReliefKeepsLiveFiles(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	live := putNode(t, fx.s, fx.key, fx.fld, "/live.bin", strings.Repeat("x", 5<<10))
	wantStatus(t, rawCall(t, fx.s, "PUT", "/api/v1/nodes/"+live.ID+"/content", fx.key, strings.Repeat("y", 6<<10),
		map[string]string{"If-Match": live.ETag}), 200)
	liveBefore := fx.blobRows(t, `state = 'live'`)
	if liveBefore != 2 {
		t.Fatalf("live blob rows = %d, want 2 (content and one version)", liveBefore)
	}
	opts := purgeAndAge(t, fx, "big.bin", 30<<10, 48*time.Hour)
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 0 {
		t.Errorf("orphan rows after the pass = %d, want 0", n)
	}
	if n := fx.blobRows(t, `state = 'live'`); n != liveBefore {
		t.Errorf("live blob rows after the pass = %d, want %d", n, liveBefore)
	}
	rec := rawCall(t, fx.s, "GET", "/api/v1/nodes/"+live.ID+"/content", fx.key, "", nil)
	wantStatus(t, rec, 200)
	if rec.Body.Len() != 6<<10 {
		t.Errorf("live file has %d bytes, want %d", rec.Body.Len(), 6<<10)
	}
}

// TestSweepReliefLeavesRoomForTheNextUpload: 24 small old orphans put the account 4 KiB over a 20 KiB share. One pass
// frees them all, not only 4 KiB, so an upload larger than that old excess is accepted.
func TestSweepReliefLeavesRoomForTheNextUpload(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	for i := 0; i < 24; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld, fmt.Sprintf("/small%d.bin", i), incompressible(1024+i))
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID+"?permanent=true", fx.key, nil), 204)
	}
	fx.s.cfg.Upload.MaxDiskSharePercent = 20
	opts := fx.s.sweepOptions()
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	rawExec(t, fx.s, `UPDATE blobs SET delete_after = ? WHERE state = 'orphan' AND account_id = ?`,
		time.Now().Add(7*24*time.Hour-48*time.Hour).UnixMilli(), fx.acc)
	if n := fx.blobRows(t, `state = 'orphan'`); n != 24 {
		t.Fatalf("orphan rows before the pass = %d, want 24", n)
	}
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 0 {
		t.Errorf("orphan rows after the pass = %d, want 0", n)
	}
	if code := fx.tryUpload(t, 10<<10); code != http.StatusCreated {
		t.Fatalf("upload after one pass = %d, want 201", code)
	}
}

// TestSweepRelievesAnAccountNearItsShare: an account at 30 of 31 KiB (97%, not over) has its old orphan freed.
func TestSweepRelievesAnAccountNearItsShare(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	opts := purgeAndAgeShare(t, fx, "big.bin", 30<<10, 48*time.Hour, 31)
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 0 {
		t.Errorf("orphan rows after the pass = %d, want 0", n)
	}
}

// TestSweepKeepsGraceAtNinetyPercent: an account at exactly 90% of its share keeps its old orphan.
func TestSweepKeepsGraceAtNinetyPercent(t *testing.T) {
	t.Parallel()
	fx := newHeldFixture(t)
	opts := purgeAndAge(t, fx, "edge.bin", 18<<10, 48*time.Hour)
	if _, err := sweep.New(opts).Once(context.Background(), store.Now()); err != nil {
		t.Fatal(err)
	}
	if n := fx.blobRows(t, `state = 'orphan'`); n != 1 {
		t.Errorf("orphan rows after the pass = %d, want 1", n)
	}
}
