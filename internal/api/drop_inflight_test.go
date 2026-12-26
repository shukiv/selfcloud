// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// sweepServer runs one sweep pass with the options the server itself gives its sweeper.
func (fx *dropFixture) sweepServer(t *testing.T) sweep.Result {
	t.Helper()
	res, err := sweep.New(fx.s.sweepOptions()).Once(context.Background(), store.Now())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A first piece that is still arriving at minute 11 is not swept under its sender: the sweep leaves the upload
// alone, the piece is recorded, the upload goes on under its normal expiry, and the file is made.
func TestDropSlowFirstPieceSurvivesTheSweep(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	tok := fx.visitDrop(t, secret, "")
	upl := uploadID(t, createUpload(t, fx.s, tok, 8, md("name", "slow.bin")))

	pr, pw := io.Pipe()
	req := httptest.NewRequest("PATCH", "/api/v1/uploads/"+upl, pr)
	req.ContentLength = 8
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Content-Type", uploadBodyType)
	req.Header.Set("Upload-Offset", "0")
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); fx.s.Handler().ServeHTTP(rec, req) }()

	if _, err := pw.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !fx.s.uploadSlotHeld(upl) {
		if time.Now().After(deadline) {
			t.Fatal("the piece never took the upload's slot")
		}
		time.Sleep(5 * time.Millisecond)
	}

	fx.backdate(t, dropNoProgressExpiry+time.Minute) // minute 11, piece still in flight
	if res := fx.sweepServer(t); res.Uploads != 0 {
		t.Fatalf("the sweep removed %d uploads while a piece was arriving, want 0", res.Uploads)
	}

	if _, err := pw.Write([]byte("efgh")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	<-done
	wantStatus(t, rec, 204)
	if names := fx.childNames(t, fx.b.ID); !slices.Contains(names, "slow.bin") {
		t.Errorf("the folder holds %v after the slow piece, want slow.bin", names)
	}
}

// An abandoned drop upload (no piece in flight) goes on the first pass after the ten minutes, and its sender then
// gets not_found.
func TestDropAbandonedUploadIsSweptAfterTenMinutes(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	tok := fx.visitDrop(t, secret, "")
	upl := uploadID(t, createUpload(t, fx.s, tok, 8, md("name", "gone.bin")))
	if fx.s.uploadSlotHeld(upl) {
		t.Fatal("an idle upload reports its slot held")
	}
	fx.backdate(t, dropNoProgressExpiry+time.Minute)
	if res := fx.sweepServer(t); res.Uploads != 1 {
		t.Fatalf("the sweep removed %d uploads, want the abandoned one", res.Uploads)
	}
	wantError(t, headUpload(t, fx.s, tok, upl), http.StatusNotFound, apierr.NotFound)
}
