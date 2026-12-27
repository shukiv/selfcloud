// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/mail"
)

const (
	wantRevalidate = "private, no-cache"
	wantVersioned  = "private, max-age=86400, immutable"
)

func thumbWithV(nodeID, v string) string { return thumbPath(nodeID, 0) + "?v=" + v }

// thumbV asks for the default-size thumbnail with the query v appended (size is absent, so v opens the query).
func thumbV(t *testing.T, s *Server, key, nodeID, v string) *httptest.ResponseRecorder {
	t.Helper()
	return rawCall(t, s, http.MethodGet, thumbWithV(nodeID, v), key, "", nil)
}

// A thumbnail asked for with the file's own checksum as v may be kept for a day; any other v, or none, is revalidated.
func TestThumbnailVersionedCacheHeader(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	waitThumb(t, s, key, nil, pic.ID, 0)
	if pic.SHA256 == "" {
		t.Fatal("the node has no sha256")
	}

	// (a) the node's sha256 as v.
	rec := thumbV(t, s, key, pic.ID, pic.SHA256)
	wantStatus(t, rec, http.StatusOK)
	if got := rec.Header().Get("Cache-Control"); got != wantVersioned {
		t.Errorf("v = sha256: Cache-Control %q, want %q", got, wantVersioned)
	}
	head := rawCall(t, s, http.MethodHead, thumbWithV(pic.ID, pic.SHA256), key, "", nil)
	if got := head.Header().Get("Cache-Control"); got != wantVersioned {
		t.Errorf("HEAD with v = sha256: Cache-Control %q, want %q", got, wantVersioned)
	}

	// (b) absent, empty and wrong.
	for name, path := range map[string]string{
		"absent": thumbPath(pic.ID, 0),
		"empty":  thumbWithV(pic.ID, ""),
		"wrong":  thumbWithV(pic.ID, "deadbeef"),
	} {
		rec := rawCall(t, s, http.MethodGet, path, key, "", nil)
		wantStatus(t, rec, http.StatusOK)
		if got := rec.Header().Get("Cache-Control"); got != wantRevalidate {
			t.Errorf("v %s: Cache-Control %q, want %q", name, got, wantRevalidate)
		}
	}

	// (d) the ETag still gives a 304, with the right v.
	etag := rec.Header().Get("ETag")
	cond := rawCall(t, s, http.MethodGet, thumbWithV(pic.ID, pic.SHA256), key, "", map[string]string{"If-None-Match": etag})
	wantStatus(t, cond, http.StatusNotModified)
}

// (c) After the content is replaced, the old checksum is a stale name and is revalidated; the new one is cached.
func TestThumbnailVersionFollowsTheContent(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	waitThumb(t, s, key, nil, pic.ID, 0)

	rec := rawCall(t, s, "PUT", "/api/v1/nodes/"+pic.ID+"/content", key, string(pngBytes(t, 200, 100)),
		map[string]string{"Content-Type": "image/png", "If-Match": pic.ETag})
	wantStatus(t, rec, http.StatusOK)
	next := decode[nodeJSON](t, rec)
	if next.SHA256 == "" || next.SHA256 == pic.SHA256 {
		t.Fatalf("the new content has sha256 %q, old %q", next.SHA256, pic.SHA256)
	}
	waitThumb(t, s, key, nil, pic.ID, 0)

	old := thumbV(t, s, key, pic.ID, pic.SHA256)
	wantStatus(t, old, http.StatusOK)
	if got := old.Header().Get("Cache-Control"); got != wantRevalidate {
		t.Errorf("old sha256: Cache-Control %q, want %q", got, wantRevalidate)
	}
	cur := thumbV(t, s, key, pic.ID, next.SHA256)
	wantStatus(t, cur, http.StatusOK)
	if got := cur.Header().Get("Cache-Control"); got != wantVersioned {
		t.Errorf("new sha256: Cache-Control %q, want %q", got, wantVersioned)
	}
}

// (e) A job that ends within the wait is answered by the first GET.
func TestThumbnailFirstGetWaitsForTheJob(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	s.thumbWait = 20 * time.Second // the first GET waits for a job that ends; a loaded runner must not turn it into 202
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	rec := thumbAs(t, s, key, nil, pic.ID, 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("first GET: %d, want 200 (the job ends within the wait)", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("Content-Type %q", rec.Header().Get("Content-Type"))
	}
}

// (f) A job that does not end within the wait is a 202 with Retry-After 1, after the wait.
func TestThumbnailStillPendingAfterTheWait(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{}) // no workers run: the job never ends
	s.thumbWait = 300 * time.Millisecond
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	start := time.Now()
	rec := thumbAs(t, s, key, nil, pic.ID, 0)
	took := time.Since(start)
	wantStatus(t, rec, http.StatusAccepted)
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After %q, want 1", got)
	}
	if took < s.thumbWait {
		t.Errorf("answered after %v, before the %v wait", took, s.thumbWait)
	}
}

// (g) A request that ends during the wait returns at once.
func TestThumbnailWaitStopsWhenTheRequestEnds(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	s.thumbWait = 20 * time.Second
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, thumbPath(pic.ID, 0), nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+key)
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-done:
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("returned after %v", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler kept waiting after its request ended")
	}
}

// (h) A pending video frame answers 202 at once: no wait, and the longer Retry-After.
func TestPendingVideoThumbnailDoesNotWait(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("SKIP: ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("SKIP: ffprobe is not installed")
	}
	t.Parallel()
	ensureVideoSandboxProbed(t)
	s := newAuthServer(t, &mail.Recorder{}) // no workers run: the job never ends
	s.thumbWait = 20 * time.Second
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Media")
	video := putImage(t, s, key, fld.ID, "/clip.mp4", "video/mp4", []byte("not a video"))
	start := time.Now()
	rec := thumbAs(t, s, key, nil, video.ID, 0)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a pending video answered after %v: it waited", took)
	}
	wantStatus(t, rec, http.StatusAccepted)
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After %q, want 2", got)
	}
}
