// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// backdate moves every upload row d into the past: its creation and its expiry, so the row is as old as d says.
func (fx *dropFixture) backdate(t *testing.T, d time.Duration) {
	t.Helper()
	ms := d.Milliseconds()
	fx.dbExec(t, "UPDATE uploads SET created_at = created_at - ?, expires_at = expires_at - ?", ms, ms)
}

// expiresHeader reads Upload-Expires from a reply.
func expiresHeader(t *testing.T, h http.Header) time.Time {
	t.Helper()
	at, err := http.ParseTime(h.Get("Upload-Expires"))
	if err != nil {
		t.Fatalf("Upload-Expires = %q: %v", h.Get("Upload-Expires"), err)
	}
	return at
}

func near(t *testing.T, what string, got time.Time, want time.Duration) {
	t.Helper()
	if d := time.Until(got) - want; d < -5*time.Second || d > 5*time.Second {
		t.Errorf("%s expires in %v, want about %v", what, time.Until(got).Round(time.Second), want)
	}
}

func (fx *dropFixture) sweepAt(t *testing.T, at time.Time) sweep.Result {
	t.Helper()
	sw := sweep.New(sweep.Options{Store: fx.s.store, Blobs: fx.s.blobs, DeleteGrace: time.Hour, Interval: time.Hour,
		UploadExpiry: fx.s.cfg.Upload.Expiry.D(), UploadMaxLifetime: fx.s.cfg.Upload.MaxLifetime.D()})
	res, err := sw.Once(context.Background(), at)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A drop upload with no byte lives ten minutes; once a piece is recorded the normal expiry runs from that write.
func TestDropEmptyUploadExpiresAfterTenMinutes(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	tok := fx.visitDrop(t, secret, "")

	rec := createUpload(t, fx.s, tok, 8, md("name", "idle"))
	idle := uploadID(t, rec)
	near(t, "an empty drop upload", expiresHeader(t, rec.Header()), dropNoProgressExpiry)

	started := createUpload(t, fx.s, tok, 8, md("name", "started"))
	upl := uploadID(t, started)
	wantStatus(t, piece(t, fx.s, tok, upl, 0, "ab", nil), 204)
	head := headUpload(t, fx.s, tok, upl)
	wantStatus(t, head, 200)
	near(t, "a drop upload with a piece", expiresHeader(t, head.Header()), fx.s.cfg.Upload.Expiry.D())

	fx.backdate(t, dropNoProgressExpiry+time.Minute)
	wantError(t, headUpload(t, fx.s, tok, idle), 410, apierr.UploadExpired)
	wantError(t, piece(t, fx.s, tok, idle, 0, "ab", nil), 410, apierr.UploadExpired)
	wantStatus(t, headUpload(t, fx.s, tok, upl), 200) // the one with a piece is untouched
	if res := fx.sweepAt(t, store.Now()); res.Uploads != 1 {
		t.Errorf("the sweep removed %d uploads, want the one empty upload", res.Uploads)
	}
	wantError(t, headUpload(t, fx.s, tok, idle), 404, apierr.NotFound)
}

// Twenty empty uploads fill the link, and stop doing so ten minutes later.
func TestDropEmptyUploadsStopBlockingTheLink(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	for v := range 4 {
		tok := fx.visitDrop(t, secret, "")
		for i := range 5 {
			uploadID(t, createUpload(t, fx.s, tok, 8, md("name", "f"+strconv.Itoa(v)+"-"+strconv.Itoa(i))))
		}
	}
	fresh := fx.visitDrop(t, secret, "")
	wantError(t, createUpload(t, fx.s, fresh, 8, md("name", "blocked")), 429, apierr.TooManyUploads)
	fx.sweepAt(t, time.Now().Add(dropNoProgressExpiry+time.Minute))
	uploadID(t, createUpload(t, fx.s, fresh, 8, md("name", "free")))
}

// A visitor holds six unfinished uploads; another visitor is not affected; the link still holds twenty.
func TestDropVisitorCapAndLinkCap(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	a := fx.visitDrop(t, secret, "")
	for i := range dropMaxOpenPerVisitor {
		uploadID(t, createUpload(t, fx.s, a, 8, md("name", "a"+strconv.Itoa(i))))
	}
	e := wantError(t, createUpload(t, fx.s, a, 8, md("name", "a-7th")), 429, apierr.TooManyUploads)
	if e.Details["scope"] != "visitor" || e.Details["limit"] != float64(dropMaxOpenPerVisitor) {
		t.Errorf("details = %v; want scope visitor, limit %d", e.Details, dropMaxOpenPerVisitor)
	}
	// Three more visitors take 6, 6 and 2: the link holds 20, and the 21st is the link's refusal, not the visitor's.
	for v, n := range []int{6, 6, 2} {
		tok := fx.visitDrop(t, secret, "")
		for i := range n {
			uploadID(t, createUpload(t, fx.s, tok, 8, md("name", "v"+strconv.Itoa(v)+"-"+strconv.Itoa(i))))
		}
		if v == 2 {
			e := wantError(t, createUpload(t, fx.s, tok, 8, md("name", "21st")), 429, apierr.TooManyUploads)
			if e.Details["scope"] != "link" || e.Details["limit"] != float64(dropMaxOpen) {
				t.Errorf("details = %v; want scope link, limit %d", e.Details, dropMaxOpen)
			}
		}
	}
}

// A signed-in user's empty upload keeps upload.expiry, and so does an import archive's deadline.
func TestEmptyUploadsOutsideDropsKeepTheNormalExpiry(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	rec := createUpload(t, s, key, 8, md("folder", f.ID, "name", "mine.txt"))
	uploadID(t, rec)
	near(t, "a signed-in user's empty upload", expiresHeader(t, rec.Header()), s.cfg.Upload.Expiry.D())

	now := time.Now()
	archive := &store.Upload{CreatedAt: now, Length: 8, Purpose: store.UploadPurposeImport}
	want := now.Add(time.Duration(s.cfg.Imports.UnclaimedExpiryHours) * time.Hour)
	if got := s.uploadDeadlineFor(archive, now); !got.Equal(want) {
		t.Errorf("an empty import archive expires at %v, want %v", got, want)
	}
}

// A declared 0-byte drop upload is finished by its creation, so it holds no slot: more of them than the visitor's cap
// (and the link's) all succeed, and none is left open to wait out an expiry.
func TestDropZeroLengthUploadHoldsNoSlot(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	tok := fx.visitDrop(t, secret, "")
	for i := range dropMaxOpenPerVisitor + 2 {
		rec := createUpload(t, fx.s, tok, 0, md("name", "empty"+strconv.Itoa(i)+".txt"))
		wantError(t, headUpload(t, fx.s, tok, uploadID(t, rec)), 404, apierr.NotFound)
	}
	if got := fx.openUploads(t); got != 0 {
		t.Errorf("%d uploads are left open after the 0-byte creations, want 0", got)
	}
}

// An open 0-length visitor upload row (what a failed completion leaves behind) gets the ten-minute expiry too.
func TestDropOpenZeroLengthRowExpiresAfterTenMinutes(t *testing.T) {
	t.Parallel()
	s, _, _, _ := uploadSetup(t)
	now := time.Now()
	row := &store.Upload{CreatedAt: now, Length: 0, VisitorID: "vis_x"}
	want := now.Add(dropNoProgressExpiry)
	if got := s.uploadDeadlineFor(row, now); !got.Equal(want) {
		t.Errorf("an open 0-length visitor upload expires at %v, want %v", got, want)
	}
}

func (fx *dropFixture) openUploads(t *testing.T) int {
	t.Helper()
	var n int
	err := fx.s.store.Write(t.Context(), func(tx *store.Tx) error {
		var err error
		n, err = tx.CountAccountUploads(t.Context(), fx.acc.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
