// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// headCompleted is a HEAD that asks for the completed answer.
func headCompleted(t *testing.T, s *Server, cred, upl string) *httptest.ResponseRecorder {
	t.Helper()
	return upCall(t, s, "HEAD", "/api/v1/uploads/"+upl, cred, map[string]string{"Selfcloud-Upload-Completed": "1"}, nil, 0)
}

// completeUploadOf makes and completes an upload; the test never reads the completing answer, as a client that lost it.
// It returns the upload's ID and the ID of the file it made.
func completeUploadOf(t *testing.T, s *Server, key, folder, name, body string) (string, string) {
	t.Helper()
	upl := uploadID(t, createUpload(t, s, key, int64(len(body)), md("folder", folder, "name", name, "on_conflict", "rename")))
	rec := piece(t, s, key, upl, 0, body, nil)
	wantStatus(t, rec, 204)
	return upl, rec.Header().Get(nodeHeader)
}

func execTestDB(t *testing.T, s *Server, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", s.cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// A finished upload answers a HEAD that opts in with the file it made; without the header it is 404 as before.
func TestHeadCompletedUploadNamesTheFile(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl, nodeID := completeUploadOf(t, s, key, f.ID, "done.txt", "hello")

	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)

	rec := headCompleted(t, s, key, upl)
	wantStatus(t, rec, 200)
	h := rec.Header()
	if h.Get("Upload-Offset") != "5" || h.Get("Upload-Length") != "5" {
		t.Errorf("offset/length = %q/%q, want 5/5", h.Get("Upload-Offset"), h.Get("Upload-Length"))
	}
	if h.Get(stateHeader) != "completed" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("state %q, cache %q", h.Get(stateHeader), h.Get("Cache-Control"))
	}
	if h.Get(nodeHeader) != nodeID || nodeID == "" {
		t.Errorf("node header %q, want %q", h.Get(nodeHeader), nodeID)
	}
	if h.Get(nodeETagHeader) == "" {
		t.Error("no node ETag header")
	}
}

// Another key of the account, a drop visitor and the upload of someone else all get the same 404.
func TestHeadCompletedUploadIsPrivateToItsMaker(t *testing.T) {
	t.Parallel()
	fx := newDropFixture(t)
	upl, _ := completeUploadOf(t, fx.s, fx.key, fx.fld.ID, "mine.txt", "hello")
	_, other := newKey(t, fx.s, adminKey(t, fx.s), fx.acc.ID)
	wantError(t, headCompleted(t, fx.s, other, upl), 404, apierr.NotFound)

	_, secret := fx.makeDrop(t, fx.b.ID, nil)
	a, b := fx.visitDrop(t, secret, ""), fx.visitDrop(t, secret, "")
	wantError(t, headCompleted(t, fx.s, a, upl), 404, apierr.NotFound)

	// A visitor's own finished upload answers that visitor, without a node header, and not another visitor.
	vupl := uploadID(t, createUpload(t, fx.s, a, 5, md("name", "v.txt")))
	wantStatus(t, piece(t, fx.s, a, vupl, 0, "hello", nil), 204)
	rec := headCompleted(t, fx.s, a, vupl)
	wantStatus(t, rec, 200)
	if rec.Header().Get(stateHeader) != "completed" {
		t.Errorf("state = %q", rec.Header().Get(stateHeader))
	}
	if rec.Header().Get(nodeHeader) != "" || rec.Header().Get(nodeETagHeader) != "" {
		t.Errorf("a drop visitor learned the file: %v", rec.Header())
	}
	wantError(t, headCompleted(t, fx.s, b, vupl), 404, apierr.NotFound)
	wantError(t, headCompleted(t, fx.s, fx.key, vupl), 404, apierr.NotFound)
}

// The record lasts as long as the upload would have: after expires_at it is 404.
func TestHeadCompletedUploadExpires(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl, _ := completeUploadOf(t, s, key, f.ID, "late.txt", "hello")
	wantStatus(t, headCompleted(t, s, key, upl), 200)
	c, err := s.store.CompletedUpload(context.Background(), accID, upl)
	if err != nil {
		t.Fatal(err)
	}
	if d := c.ExpiresAt.Sub(c.CompletedAt) - s.cfg.Upload.Expiry.D(); d < -time.Second || d > time.Second {
		t.Errorf("the record lives %v, want upload.expiry %v", c.ExpiresAt.Sub(c.CompletedAt), s.cfg.Upload.Expiry.D())
	}
	execTestDB(t, s, "UPDATE completed_uploads SET expires_at = ?", store.Now().Add(-time.Minute).UnixMilli())
	wantError(t, headCompleted(t, s, key, upl), 404, apierr.NotFound)
}

// A file that was trashed is no longer named, but the upload still says it completed.
func TestHeadCompletedUploadWithTrashedFileNamesNothing(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl, nodeID := completeUploadOf(t, s, key, f.ID, "gone.txt", "hello")
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+nodeID, key, nil), 204)
	rec := headCompleted(t, s, key, upl)
	wantStatus(t, rec, 200)
	if rec.Header().Get(stateHeader) != "completed" {
		t.Errorf("state = %q", rec.Header().Get(stateHeader))
	}
	if rec.Header().Get(nodeHeader) != "" || rec.Header().Get(nodeETagHeader) != "" {
		t.Errorf("a trashed file is still named: %v", rec.Header())
	}
}

// A live upload answers as before, with or without the header; an unknown ID is 404 with it.
func TestHeadCompletedHeaderLeavesLiveUploadsAlone(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "live.txt")))
	wantStatus(t, piece(t, s, key, upl, 0, "ab", nil), 204)
	for _, rec := range []*httptest.ResponseRecorder{headUpload(t, s, key, upl), headCompleted(t, s, key, upl)} {
		wantStatus(t, rec, 200)
		if rec.Header().Get("Upload-Offset") != "2" || rec.Header().Get(stateHeader) != "" {
			t.Errorf("live answer: offset %q, state %q", rec.Header().Get("Upload-Offset"), rec.Header().Get(stateHeader))
		}
	}
	wantError(t, headCompleted(t, s, key, "upl_"+"a"+"0000000000000000000000000"), 404, apierr.NotFound)
}

// The sweep deletes records past their expiry and keeps the others.
func TestSweepDeletesExpiredCompletedUploads(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	old, _ := completeUploadOf(t, s, key, f.ID, "old.txt", "hello")
	live, _ := completeUploadOf(t, s, key, f.ID, "live.txt", "hello")
	execTestDB(t, s, "UPDATE completed_uploads SET expires_at = ? WHERE id = ?", store.Now().Add(-time.Minute).UnixMilli(), old)
	sw := sweep.New(sweep.Options{Store: s.store, Blobs: s.blobs, DeleteGrace: time.Hour, Interval: time.Hour,
		UploadExpiry: s.cfg.Upload.Expiry.D(), UploadMaxLifetime: s.cfg.Upload.MaxLifetime.D()})
	res, err := sw.Once(context.Background(), store.Now())
	if err != nil || res.UploadRecords != 1 {
		t.Fatalf("sweep = %+v, %v; want one record removed", res, err)
	}
	wantStatus(t, headCompleted(t, s, key, live), 200)
	wantError(t, headCompleted(t, s, key, old), 404, apierr.NotFound)
}

// sessionUp is an upload request made with a signed-in user's session.
func sessionUp(t *testing.T, fx *sharingFixture, sess testSession, method, p string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, p, strings.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Tus-Resumable", tusVersion)
	req.AddCookie(sess.cookie)
	if method != http.MethodHead {
		req.Header.Set("Origin", fx.s.origin)
		req.Header.Set("X-CSRF-Token", sess.csrf)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	fx.s.Handler().ServeHTTP(rec, req)
	return rec
}

// A member's finished upload answers that member, not another member of the account; and once the member can no
// longer read the file, the answer still says completed but names nothing.
func TestHeadCompletedUploadOfAMember(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "contributor")
	fx.setPerm(t, fx.b.ID, fx.bob.ID, "contributor")
	create := sessionUp(t, fx, fx.annSess, "POST", "/api/v1/uploads", map[string]string{"Upload-Length": strconv.Itoa(5),
		"Upload-Metadata": md("folder", fx.fld.ID, "parent", fx.b.ID, "name", "ann.txt")}, "")
	upl := uploadID(t, create)
	done := sessionUp(t, fx, fx.annSess, "PATCH", "/api/v1/uploads/"+upl, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "0"}, "hello")
	wantStatus(t, done, 204)
	head := map[string]string{"Selfcloud-Upload-Completed": "1"}

	rec := sessionUp(t, fx, fx.annSess, "HEAD", "/api/v1/uploads/"+upl, head, "")
	wantStatus(t, rec, 200)
	if rec.Header().Get(nodeHeader) != done.Header().Get(nodeHeader) || rec.Header().Get(nodeETagHeader) == "" {
		t.Errorf("the member's answer names %q, want %q", rec.Header().Get(nodeHeader), done.Header().Get(nodeHeader))
	}
	other := sessionUp(t, fx, fx.bobSess, "HEAD", "/api/v1/uploads/"+upl, head, "")
	wantError(t, other, 404, apierr.NotFound)

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.b.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	rec = sessionUp(t, fx, fx.annSess, "HEAD", "/api/v1/uploads/"+upl, head, "")
	wantStatus(t, rec, 200)
	if rec.Header().Get(stateHeader) != "completed" || rec.Header().Get(nodeHeader) != "" || rec.Header().Get(nodeETagHeader) != "" {
		t.Errorf("after the access ended: state %q, node %q, etag %q", rec.Header().Get(stateHeader),
			rec.Header().Get(nodeHeader), rec.Header().Get(nodeETagHeader))
	}
}

// The completed answer sends the ETag the commit made, not the file's current one: a later save does not change it, so
// a delete by that tag meets 412 once the file has changed. A record made before the tag was stored names the file and
// sends no ETag.
func TestHeadCompletedUploadSendsTheCommitETag(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "v.txt", "on_conflict", "rename")))
	done := piece(t, s, key, upl, 0, "hello", nil)
	wantStatus(t, done, 204)
	nodeID, e1 := done.Header().Get(nodeHeader), done.Header().Get(nodeETagHeader)
	if e1 == "" {
		t.Fatal("the commit answer carries no ETag")
	}
	nodes := "/api/v1/nodes/" + nodeID + "/content"
	put := rawCall(t, s, "PUT", nodes, key, "version two", map[string]string{"If-Match": e1})
	wantStatus(t, put, 200)
	if e2 := decode[nodeJSON](t, put).ETag; e2 == e1 {
		t.Fatal("a save kept the ETag")
	}

	rec := headCompleted(t, s, key, upl)
	wantStatus(t, rec, 200)
	if rec.Header().Get(nodeHeader) != nodeID || rec.Header().Get(nodeETagHeader) != e1 {
		t.Fatalf("answer names %q at %q, want %q at %q", rec.Header().Get(nodeHeader), rec.Header().Get(nodeETagHeader), nodeID, e1)
	}
	wantError(t, rawCall(t, s, "DELETE", "/api/v1/nodes/"+nodeID, key, "", map[string]string{"If-Match": e1}), 412, apierr.PreconditionFailed)

	execTestDB(t, s, "UPDATE completed_uploads SET node_etag = NULL")
	rec = headCompleted(t, s, key, upl)
	wantStatus(t, rec, 200)
	if rec.Header().Get(nodeHeader) != nodeID || rec.Header().Get(nodeETagHeader) != "" {
		t.Fatalf("a record without a tag answers %q at %q, want the node and no ETag", rec.Header().Get(nodeHeader), rec.Header().Get(nodeETagHeader))
	}
}
