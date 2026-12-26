// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// busyFixture holds three expired uploads: an empty drop upload, a signed-in user's upload, and a drop upload past
// upload.max_lifetime.
type busyFixture struct {
	st                *store.Store
	blobs             blob.Store
	drop, plain, aged string
	now               time.Time
}

func newBusyFixture(t *testing.T) *busyFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	fx := &busyFixture{st: st, blobs: blobs, now: store.Now()}
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: fx.now, UpdatedAt: fx.now}
	fo := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Docs", NameKey: "docs", CreatedAt: fx.now, UpdatedAt: fx.now}
	add := func(tx *store.Tx, visitor string, created time.Time) string {
		u := &store.Upload{ID: id.New("upl"), AccountID: acc.ID, FolderID: fo.ID, Name: "f", NameKey: "f", OnConflict: "fail",
			Length: 5, BlobID: id.New("blb"), CreatedBy: "usr_test", CreatedKind: "user", VisitorID: visitor,
			CreatedAt: created, UpdatedAt: created, ExpiresAt: fx.now.Add(-time.Minute)}
		if err := tx.InsertUpload(ctx, u); err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	err = st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		if err := tx.InsertFolder(ctx, fo, "usr_test"); err != nil {
			return err
		}
		if err := tx.AdjustUsage(ctx, acc.ID, fo.ID, store.UsageChange{Reserved: 5}); err != nil {
			return err
		}
		fx.drop = add(tx, "vis_1", fx.now.Add(-11*time.Minute))
		fx.plain = add(tx, "", fx.now.Add(-time.Hour))
		fx.aged = add(tx, "vis_2", fx.now.Add(-8*24*time.Hour))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *busyFixture) sweep(t *testing.T, busy func(string) bool) int {
	t.Helper()
	sw := New(Options{Store: fx.st, Blobs: fx.blobs, DeleteGrace: time.Hour, Interval: time.Hour, UploadBusy: busy})
	res, err := sw.Once(context.Background(), fx.now)
	if err != nil {
		t.Fatal(err)
	}
	return res.Uploads
}

func (fx *busyFixture) exists(t *testing.T, uplID string) bool {
	t.Helper()
	var found bool
	err := fx.st.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Upload(context.Background(), fx.accountID(t), uplID)
		found = err == nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func (fx *busyFixture) accountID(t *testing.T) string {
	t.Helper()
	due, err := fx.st.ExpiredUploads(context.Background(), fx.now, fx.now.Add(-100*24*time.Hour), 1)
	if err != nil || len(due) == 0 {
		t.Fatalf("no upload row: %v", err)
	}
	return due[0].AccountID
}

// A nil hook sweeps every expired upload, as before: the drop upload, the user's upload and the one past its lifetime.
func TestSweepWithoutUploadBusyRemovesEveryExpiredUpload(t *testing.T) {
	fx := newBusyFixture(t)
	if n := fx.sweep(t, nil); n != 3 {
		t.Fatalf("the sweep removed %d uploads, want 3", n)
	}
}

// An upload with a piece in flight is left for the next pass, except one past upload.max_lifetime, which still goes.
func TestSweepSkipsBusyUploadsButNotPastMaxLifetime(t *testing.T) {
	fx := newBusyFixture(t)
	if n := fx.sweep(t, func(string) bool { return true }); n != 1 {
		t.Fatalf("the sweep removed %d uploads while all were busy, want only the one past max_lifetime", n)
	}
	if !fx.exists(t, fx.drop) || !fx.exists(t, fx.plain) || fx.exists(t, fx.aged) {
		t.Errorf("drop kept=%v plain kept=%v aged kept=%v; want true true false",
			fx.exists(t, fx.drop), fx.exists(t, fx.plain), fx.exists(t, fx.aged))
	}
	// The piece ends: the next pass takes what is still expired.
	if n := fx.sweep(t, func(string) bool { return false }); n != 2 {
		t.Fatalf("the next pass removed %d uploads, want 2", n)
	}
}
