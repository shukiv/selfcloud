// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	apispec "github.com/shukiv/selfcloud/api"
	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/sweep"
)

// md builds an Upload-Metadata header from key, value pairs. Values are base64, as tus requires.
func md(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, pairs[i]+" "+base64.StdEncoding.EncodeToString([]byte(pairs[i+1])))
	}
	return strings.Join(parts, ",")
}

// digest is the hex SHA-256 of s, and b64sum is the base64 SHA-256, as Upload-Checksum takes it.
func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func b64sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(h[:])
}

// upCall sends a tus request with a bearer credential. Tus-Resumable is sent unless hdr sets it.
func upCall(t *testing.T, s *Server, method, p, cred string, hdr map[string]string, body io.Reader, length int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, p, body)
	req.ContentLength = length
	if _, ok := hdr["Tus-Resumable"]; !ok {
		req.Header.Set("Tus-Resumable", tusVersion)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if cred != "" {
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// upSession is upCall as a signed-in browser sends it.
func upSession(t *testing.T, s *Server, sess testSession, method, p string, hdr map[string]string, body io.Reader, length int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, p, body)
	req.ContentLength = length
	req.Header.Set("Tus-Resumable", tusVersion)
	req.Header.Set("Origin", s.origin)
	req.Header.Set("X-CSRF-Token", sess.csrf)
	req.AddCookie(sess.cookie)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// createUpload starts an upload of length bytes with the given metadata.
func createUpload(t *testing.T, s *Server, cred string, length int64, metadata string) *httptest.ResponseRecorder {
	t.Helper()
	return upCall(t, s, "POST", "/api/v1/uploads", cred, map[string]string{
		"Upload-Length": strconv.FormatInt(length, 10), "Upload-Metadata": metadata}, nil, 0)
}

// uploadID reads the upload's ID from a creation reply's Location.
func uploadID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	wantStatus(t, rec, 201)
	return path.Base(rec.Header().Get("Location"))
}

// piece sends data at offset, with a checksum when sum is not empty.
func piece(t *testing.T, s *Server, cred, upl string, offset int64, data string, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	hdr := map[string]string{"Content-Type": uploadBodyType, "Upload-Offset": strconv.FormatInt(offset, 10)}
	for k, v := range extra {
		hdr[k] = v
	}
	return upCall(t, s, "PATCH", "/api/v1/uploads/"+upl, cred, hdr, strings.NewReader(data), int64(len(data)))
}

func headUpload(t *testing.T, s *Server, cred, upl string) *httptest.ResponseRecorder {
	t.Helper()
	return upCall(t, s, "HEAD", "/api/v1/uploads/"+upl, cred, nil, nil, 0)
}

// uploadFile is the path of an upload's file on disk.
func uploadFile(s *Server, accID, upl string) string {
	return filepath.Join(s.cfg.DataDir, "uploads", accID, upl)
}

// reopen closes the server's database and opens a new server on the same data directory and
// database: what a restart after a crash looks like.
func reopen(t *testing.T, s *Server) *Server {
	t.Helper()
	cfg := s.cfg
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), store.Options{Path: cfg.Store.Path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s2, err := New(Options{Config: cfg, Store: st, Mailer: &mail.Recorder{}})
	if err != nil {
		t.Fatal(err)
	}
	s2.limitClock = frozenLimitClock
	return s2
}

// fileBody reads a node's contents back.
func fileBody(t *testing.T, s *Server, key, nodeID string) string {
	t.Helper()
	rec := rawCall(t, s, "GET", "/api/v1/nodes/"+nodeID+"/content", key, "", nil)
	wantStatus(t, rec, 200)
	return rec.Body.String()
}

// uploadSetup is an account with a folder and its owner key.
func uploadSetup(t *testing.T, mutate ...func(*config.Config)) (*Server, string, string, folderJSON) {
	t.Helper()
	s := newAuthServer(t, &mail.Recorder{}, mutate...)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	f := newFolder(t, s, key, acc.ID, "Docs")
	return s, key, acc.ID, f
}

func TestUploadHappyPathInChunks(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) { c.Upload.MaxChunkSize = 8 })
	data := "abcdefghijklmnopqrstuvwxyz0123"
	rec := createUpload(t, s, key, int64(len(data)), md("folder", f.ID, "name", "alpha.txt", "sha256", digest(data)))
	upl := uploadID(t, rec)
	if rec.Header().Get("Upload-Offset") != "0" || rec.Header().Get("Upload-Expires") == "" {
		t.Fatalf("creation headers = %v", rec.Header())
	}
	for off := 0; off < len(data); off += 8 {
		end := min(off+8, len(data))
		h := headUpload(t, s, key, upl)
		wantStatus(t, h, 200)
		if h.Header().Get("Upload-Offset") != strconv.Itoa(off) || h.Header().Get("Upload-Length") != "30" {
			t.Fatalf("HEAD before piece at %d = %v", off, h.Header())
		}
		rec := piece(t, s, key, upl, int64(off), data[off:end], nil)
		if end < len(data) {
			wantStatus(t, rec, 204)
			if rec.Header().Get("Upload-Offset") != strconv.Itoa(end) {
				t.Fatalf("offset after piece = %s, want %d", rec.Header().Get("Upload-Offset"), end)
			}
		} else {
			wantStatus(t, rec, 204)
			nodeID := rec.Header().Get(nodeHeader)
			if !strings.HasPrefix(nodeID, "nod_") {
				t.Fatalf("completing piece gave node %q", nodeID)
			}
			if got := fileBody(t, s, key, nodeID); got != data {
				t.Fatalf("contents = %q", got)
			}
			n := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+nodeID, key, nil))
			if got := rec.Header().Get(nodeETagHeader); got != n.ETag {
				t.Errorf("completing piece ETag = %q, GET ETag = %q", got, n.ETag)
			}
			if n.Name != "alpha.txt" || n.SHA256 != digest(data) || n.Size != 30 || n.MimeType != "text/plain" {
				t.Fatalf("node = %+v", n)
			}
		}
	}
	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)
	if u := usageOf(t, s, key, accID); u.UsedBytes != 30 || u.UsedFiles != 1 {
		t.Errorf("usage = %+v", u)
	}
	if _, err := os.Stat(uploadFile(s, accID, upl)); !errors.Is(err, os.ErrNotExist) {
		t.Error("upload file still under uploads/ after completion")
	}
}

func TestUploadResumeAfterTruncatedPiece(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	data := "0123456789"
	upl := uploadID(t, createUpload(t, s, key, 10, md("folder", f.ID, "name", "r.bin")))
	// The connection dies after four bytes of a ten-byte piece.
	body := io.MultiReader(strings.NewReader(data[:4]), &brokenReader{})
	rec := upCall(t, s, "PATCH", "/api/v1/uploads/"+upl, key, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "0"}, body, 10)
	wantError(t, rec, 400, apierr.InvalidRequest)
	h := headUpload(t, s, key, upl)
	if h.Header().Get("Upload-Offset") != "4" {
		t.Fatalf("offset after the dropped connection = %s, want 4", h.Header().Get("Upload-Offset"))
	}
	rec = piece(t, s, key, upl, 4, data[4:], nil)
	wantStatus(t, rec, 204)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != data {
		t.Errorf("resumed contents = %q", got)
	}
}

// brokenReader fails as a connection does when it drops.
type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestUploadCrashAndRestart(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	data := "first-half|second-half"
	upl := uploadID(t, createUpload(t, s, key, int64(len(data)), md("folder", f.ID, "name", "c.txt")))
	wantStatus(t, piece(t, s, key, upl, 0, data[:11], nil), 204)
	// A crash after a write but before its offset was recorded leaves bytes past the offset.
	fh, err := os.OpenFile(uploadFile(s, accID, upl), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.Write([]byte("GARBAGE-NOT-RECORDED")); err != nil {
		t.Fatal(err)
	}
	fh.Close()

	s = reopen(t, s)
	h := headUpload(t, s, key, upl)
	if h.Header().Get("Upload-Offset") != "11" {
		t.Fatalf("offset after restart = %s, want 11", h.Header().Get("Upload-Offset"))
	}
	wantStatus(t, piece(t, s, key, upl, 11, data[11:], nil), 204)
}

// TestUploadCompletionIsIdempotentAcrossCrash makes the commit fail after the file has moved into
// blobs/, then restarts and completes again: one file, one node, correct usage.
func TestUploadCompletionIsIdempotentAcrossCrash(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	data := "crash-me"
	upl := uploadID(t, createUpload(t, s, key, int64(len(data)), md("folder", f.ID, "name", "x.txt")))
	s.beforeCommitUpload = func() error { return errors.New("simulated crash before commit") }
	rec := piece(t, s, key, upl, 0, data, nil)
	if rec.Code == 204 {
		t.Fatal("completion succeeded despite the simulated crash")
	}
	s.beforeCommitUpload = nil

	s = reopen(t, s)
	// The upload is still there, complete, and the file is already a blob.
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "8" {
		t.Fatalf("after crash HEAD = %d %v", h.Code, h.Header())
	}
	rec = piece(t, s, key, upl, 8, "", nil)
	wantStatus(t, rec, 204)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != data {
		t.Errorf("contents = %q", got)
	}
	if u := usageOf(t, s, key, accID); u.UsedFiles != 1 || u.UsedBytes != int64(len(data)) {
		t.Errorf("usage after retry = %+v", u)
	}
	if n := blobFiles(t, s); n != 1 {
		t.Errorf("blob files = %d, want 1", n)
	}
}

func TestUploadPieceChecksum(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 10, md("folder", f.ID, "name", "k.bin")))
	wantStatus(t, piece(t, s, key, upl, 0, "01234", map[string]string{"Upload-Checksum": "sha256 " + b64sum("01234")}), 204)
	before, err := os.Stat(uploadFile(s, accID, upl))
	if err != nil {
		t.Fatal(err)
	}
	// A wrong piece is refused, and nothing it wrote stays.
	rec := piece(t, s, key, upl, 5, "XXXXX", map[string]string{"Upload-Checksum": "sha256 " + b64sum("56789")})
	if rec.Code != apierr.ChecksumMismatch.Status() {
		t.Fatalf("status = %d, want 460: %s", rec.Code, rec.Body)
	}
	if after, _ := os.Stat(uploadFile(s, accID, upl)); after.Size() != before.Size() {
		t.Errorf("file size after refused piece = %d, want %d", after.Size(), before.Size())
	}
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "5" {
		t.Errorf("offset after refused piece = %s", h.Header().Get("Upload-Offset"))
	}
	wantStatus(t, piece(t, s, key, upl, 5, "56789", map[string]string{"Upload-Checksum": "sha1 " + base64.StdEncoding.EncodeToString(sha1Of("56789"))}), 204)
	// A malformed checksum is refused before anything happens.
	wantError(t, piece(t, s, key, upl, 10, "", map[string]string{"Upload-Checksum": "md5 abc"}), 400, apierr.InvalidRequest)
}

func TestUploadWholeFileChecksumMismatchDropsUpload(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "w.txt", "sha256", digest("nope"))))
	rec := piece(t, s, key, upl, 0, "abc", nil)
	if rec.Code != apierr.ChecksumMismatch.Status() {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)
	if _, err := os.Stat(uploadFile(s, accID, upl)); !errors.Is(err, os.ErrNotExist) {
		t.Error("file of a dropped upload remains")
	}
	if u := usageOf(t, s, key, accID); u.UsedFiles != 0 {
		t.Errorf("usage = %+v", u)
	}
}

func TestUploadOffsetMismatch(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 6, md("folder", f.ID, "name", "o.txt")))
	wantStatus(t, piece(t, s, key, upl, 0, "abc", nil), 204)
	rec := piece(t, s, key, upl, 1, "zz", nil)
	e := wantError(t, rec, 409, apierr.UploadOffsetMismatch)
	if e.Details["offset"] != float64(3) {
		t.Errorf("details = %v", e.Details)
	}
}

func TestUploadOwnership(t *testing.T) {
	t.Parallel()
	m := newMemberFixture(t)
	// Another key of the same account, and the member, both get not_found for the owner's upload.
	other := call(t, m.s, "POST", "/api/v1/accounts/"+m.acc.ID+"/keys", adminKey(t, m.s), map[string]any{"name": "other"})
	wantStatus(t, other, 201)
	otherKey := decode[createdKey](t, other).Key
	upl := uploadID(t, createUpload(t, m.s, m.key, 4, md("folder", m.f.ID, "name", "own.txt")))

	wantError(t, headUpload(t, m.s, otherKey, upl), 404, apierr.NotFound)
	wantError(t, piece(t, m.s, otherKey, upl, 0, "abcd", nil), 404, apierr.NotFound)
	wantError(t, upCall(t, m.s, "DELETE", "/api/v1/uploads/"+upl, otherKey, nil, nil, 0), 404, apierr.NotFound)
	wantError(t, upSession(t, m.s, m.sess, "HEAD", "/api/v1/uploads/"+upl, nil, nil, 0), 404, apierr.NotFound)

	// The member's own upload is hers alone, not the owner key's.
	mine := uploadID(t, upSessionCreate(t, m, "mine.txt", 2))
	wantError(t, headUpload(t, m.s, m.key, mine), 404, apierr.NotFound)
	wantStatus(t, upSession(t, m.s, m.sess, "HEAD", "/api/v1/uploads/"+mine, nil, nil, 0), 200)
}

// upSessionCreate starts an upload as the member, with write on its folder.
func upSessionCreate(t *testing.T, m *memberFixture, name string, length int64) *httptest.ResponseRecorder {
	t.Helper()
	return upSession(t, m.s, m.sess, "POST", "/api/v1/uploads", map[string]string{
		"Upload-Length": strconv.FormatInt(length, 10), "Upload-Metadata": md("folder", m.f.ID, "name", name)}, nil, 0)
}

func TestUploadNeedsWriteAccess(t *testing.T) {
	t.Parallel()
	m := newMemberFixture(t)
	// The member's grant on g is read only.
	wantError(t, upSession(t, m.s, m.sess, "POST", "/api/v1/uploads", map[string]string{
		"Upload-Length": "1", "Upload-Metadata": md("folder", m.g.ID, "name", "no.txt")}, nil, 0),
		403, apierr.Forbidden)
	// An installation admin never writes files.
	admin := adminKey(t, m.s)
	wantError(t, upCall(t, m.s, "POST", "/api/v1/uploads", admin, map[string]string{
		"Upload-Length": "1", "Upload-Metadata": md("folder", m.f.ID, "name", "no.txt")}, nil, 0), 403, apierr.Forbidden)
}

func TestUploadGrantRevokedStopsPiece(t *testing.T) {
	t.Parallel()
	m := newMemberFixture(t)
	rec := upSessionCreate(t, m, "long.txt", 6)
	upl := uploadID(t, rec)
	wantStatus(t, upSession(t, m.s, m.sess, "PATCH", "/api/v1/uploads/"+upl, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "0"}, strings.NewReader("abc"), 3), 204)
	m.revoke(t, m.f.ID)
	wantError(t, upSession(t, m.s, m.sess, "PATCH", "/api/v1/uploads/"+upl, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "3"}, strings.NewReader("def"), 3), 404, apierr.NotFound)
	// The grant is gone, so the upload is out of reach for the member too.
	wantError(t, upSession(t, m.s, m.sess, "HEAD", "/api/v1/uploads/"+upl, nil, nil, 0), 404, apierr.NotFound)
}

func TestUploadOnConflict(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	putNode(t, s, key, f.ID, "/same.txt", "old")

	// fail: the name is taken, so creation is refused.
	wantError(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "same.txt")), 409, apierr.Conflict)

	// rename: the file is saved as "same (1).txt".
	upl := uploadID(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "same.txt", "on_conflict", "rename")))
	wantStatus(t, piece(t, s, key, upl, 0, "new", nil), 204)
	kids := decode[listResponse[nodeJSON]](t, call(t, s, "GET", "/api/v1/folders/"+f.ID+"/children", key, nil))
	if len(kids.Items) != 2 || kids.Items[0].Name != "same (1).txt" && kids.Items[1].Name != "same (1).txt" {
		t.Fatalf("children after rename = %+v", kids.Items)
	}

	// replace: the existing node keeps its ID and takes the new contents.
	old := nodeIn(t, s, key, f.ID, "same.txt")
	upl = uploadID(t, createUpload(t, s, key, 8, md("folder", f.ID, "name", "same.txt", "on_conflict", "replace")))
	rec := piece(t, s, key, upl, 0, "replaced", nil)
	wantStatus(t, rec, 204)
	if rec.Header().Get(nodeHeader) != old {
		t.Errorf("replace gave node %s, want the existing %s", rec.Header().Get(nodeHeader), old)
	}
	newETag := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+old, key, nil)).ETag
	if got := rec.Header().Get(nodeETagHeader); got != newETag {
		t.Errorf("replace ETag = %q, GET ETag = %q", got, newETag)
	}
	if got := fileBody(t, s, key, old); got != "replaced" {
		t.Errorf("contents = %q", got)
	}
}

func TestUploadIfMatch(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	putNode(t, s, key, f.ID, "/x.txt", "old")
	id := nodeIn(t, s, key, f.ID, "x.txt")
	currentETag := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+id, key, nil)).ETag

	// A matching ETag replaces the file and keeps the previous content as a version.
	upl := uploadID(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "x.txt", "on_conflict", "replace", "if_match", currentETag)))
	rec := piece(t, s, key, upl, 0, "new", nil)
	wantStatus(t, rec, 204)
	now := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+id, key, nil))
	if now.ETag == currentETag || fileBody(t, s, key, id) != "new" {
		t.Fatalf("replacement ETag/content = %q/%q; old ETag was %q", now.ETag, fileBody(t, s, key, id), currentETag)
	}
	if got := rec.Header().Get(nodeETagHeader); got != now.ETag || got == currentETag {
		t.Errorf("guarded replace ETag = %q, GET ETag = %q, old ETag = %q", got, now.ETag, currentETag)
	}
	versions := decode[struct {
		Items []versionJSON `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/nodes/"+id+"/versions", key, nil))
	if len(versions.Items) < 2 || versions.Items[1].ETag != currentETag {
		t.Fatalf("versions after guarded replacement = %+v; old ETag %q was not retained", versions.Items, currentETag)
	}

	// A second writer changes the file while the upload is in progress. The final PATCH waits,
	// then the client clears its guard and saves under another name without touching the new file.
	stale := now.ETag
	upl = uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "x.txt", "on_conflict", "replace", "if_match", stale)))
	wantStatus(t, rawCall(t, s, "PUT", "/api/v1/nodes/"+id+"/content", key, "other", map[string]string{"If-Match": stale}), 200)
	failed := piece(t, s, key, upl, 0, "ours", nil)
	wantError(t, failed, 412, apierr.PreconditionFailed)
	if failed.Header().Get(stateHeader) != awaitingState || failed.Header().Get("Location") != "/api/v1/uploads/"+upl {
		t.Fatalf("stale PATCH headers = %v", failed.Header())
	}
	if got := fileBody(t, s, key, id); got != "other" {
		t.Fatalf("newer content = %q, want other", got)
	}
	commit := call(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key, map[string]any{
		"name": "x (conflict).txt", "on_conflict": "rename", "if_match": "",
	})
	wantStatus(t, commit, 201)
	if got := fileBody(t, s, key, id); got != "other" {
		t.Fatalf("original content after conflict commit = %q, want other", got)
	}
	conflictID := nodeIn(t, s, key, f.ID, "x (conflict).txt")
	if got := fileBody(t, s, key, conflictID); got != "ours" {
		t.Fatalf("conflict file content = %q, want ours", got)
	}

	// If the original file disappears, a guarded completion still waits and creates nothing.
	etag := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+id, key, nil)).ETag
	upl = uploadID(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "x.txt", "on_conflict", "replace", "if_match", etag)))
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+id, key, nil), 204)
	failed = piece(t, s, key, upl, 0, "new", nil)
	wantError(t, failed, 412, apierr.PreconditionFailed)
	remaining := decode[listResponse[nodeJSON]](t, call(t, s, "GET", "/api/v1/folders/"+f.ID+"/children", key, nil))
	for _, n := range remaining.Items {
		if n.Name == "x.txt" {
			t.Fatalf("deleted-file completion recreated x.txt: %+v", remaining.Items)
		}
	}
	if failed.Header().Get(stateHeader) != awaitingState {
		t.Fatalf("deleted-file completion headers=%v", failed.Header())
	}
	if got := headUpload(t, s, key, upl).Header().Get(stateHeader); got != awaitingState {
		t.Fatalf("HEAD state = %q, want awaiting_commit", got)
	}

	// A stale guard supplied at commit remains waiting; a new matching ETag can be used on retry.
	putNode(t, s, key, f.ID, "/retry.txt", "base")
	retryID := nodeIn(t, s, key, f.ID, "retry.txt")
	oldETag := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+retryID, key, nil)).ETag
	upl = uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "pending.txt", "on_conflict", "fail")))
	putNode(t, s, key, f.ID, "/pending.txt", "existing")
	wantError(t, piece(t, s, key, upl, 0, "ours", nil), 409, apierr.Conflict)
	wantStatus(t, rawCall(t, s, "PUT", "/api/v1/nodes/"+retryID+"/content", key, "theirs", map[string]string{"If-Match": oldETag}), 200)
	newETag := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+retryID, key, nil)).ETag
	staleCommit := call(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key, map[string]any{
		"name": "retry.txt", "on_conflict": "replace", "if_match": oldETag,
	})
	wantError(t, staleCommit, 412, apierr.PreconditionFailed)
	if got := headUpload(t, s, key, upl).Header().Get(stateHeader); got != awaitingState {
		t.Fatalf("HEAD after stale commit = %q, want awaiting_commit", got)
	}
	goodCommit := call(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key, map[string]any{
		"name": "retry.txt", "on_conflict": "replace", "if_match": newETag,
	})
	wantStatus(t, goodCommit, 201)
	if got := fileBody(t, s, key, retryID); got != "ours" {
		t.Fatalf("content after retry with current ETag = %q, want ours", got)
	}
}

func TestUploadIfMatchValidation(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	for _, etag := range []string{"plain", `"inner"quote"`, `"` + strings.Repeat("a", 99) + `"`} {
		wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "bad.txt", "on_conflict", "replace", "if_match", etag)), 400, apierr.InvalidRequest)
	}
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "bad.txt", "if_match", `"etag"`)), 400, apierr.InvalidRequest)
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "bad.txt", "on_conflict", "rename", "if_match", `"etag"`)), 400, apierr.InvalidRequest)

	upl := uploadID(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "waiting.txt")))
	putNode(t, s, key, f.ID, "/waiting.txt", "existing")
	wantError(t, piece(t, s, key, upl, 0, "x", nil), 409, apierr.Conflict)
	for _, body := range []map[string]any{
		{"if_match": `"etag"`},
		{"on_conflict": "rename", "if_match": `"etag"`},
		{"on_conflict": "replace", "if_match": "plain"},
		{"on_conflict": "replace", "if_match": `"inner"quote"`},
		{"on_conflict": "replace", "if_match": `"` + strings.Repeat("a", 99) + `"`},
	} {
		wantError(t, call(t, s, "POST", "/api/v1/uploads/"+upl+"/commit", key, body), 400, apierr.InvalidRequest)
	}
}

func TestUploadParentsAndPathAreCreatedOnCompletion(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	// The directory does not exist, so creation without parents is refused.
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "a.txt", "path", "/x/y")), 404, apierr.NotFound)
	upl := uploadID(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "a.txt", "path", "/x/y", "parents", "true")))
	wantStatus(t, piece(t, s, key, upl, 0, "z", nil), 204)
	in := decode[listResponse[nodeJSON]](t, call(t, s, "GET", "/api/v1/folders/"+f.ID+"/children?"+q("/x/y"), key, nil))
	if len(in.Items) != 1 || in.Items[0].Name != "a.txt" {
		t.Errorf("children of /x/y = %+v", in.Items)
	}
}

func TestUploadLimits(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t, func(c *config.Config) {
		c.Upload.MaxChunkSize = 4
		c.Upload.MaxFileSize = 16
		c.Upload.MaxSmallFileSize = 16
	})
	// Declared length above upload.max_file_size.
	e := wantError(t, createUpload(t, s, key, 17, md("folder", f.ID, "name", "big")), 413, apierr.TooLarge)
	if e.Details["limit_bytes"] != float64(16) {
		t.Errorf("details = %v", e.Details)
	}
	upl := uploadID(t, createUpload(t, s, key, 10, md("folder", f.ID, "name", "lim.bin")))
	// A piece over upload.max_chunk_size is refused whole.
	rec := piece(t, s, key, upl, 0, "12345", nil)
	wantError(t, rec, 413, apierr.ChunkTooLarge)
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "0" {
		t.Errorf("refused pieces moved the offset to %s", h.Header().Get("Upload-Offset"))
	}
	// A piece that would pass the declared length is refused.
	wantStatus(t, piece(t, s, key, upl, 0, "1234", nil), 204)
	wantStatus(t, piece(t, s, key, upl, 4, "5678", nil), 204)
	wantError(t, piece(t, s, key, upl, 8, "1234", nil), 413, apierr.TooLarge)
	// A creation whose body is over the cap is refused before anything is made.
	wantError(t, upCall(t, s, "POST", "/api/v1/uploads", key, map[string]string{
		"Upload-Length": "10", "Upload-Metadata": md("folder", f.ID, "name", "c.bin"),
		"Content-Type": uploadBodyType}, strings.NewReader("123456789"), 9), 413, apierr.ChunkTooLarge)
	// Declared max chunk is advertised.
	opt := upCall(t, s, "OPTIONS", "/api/v1/uploads", "", nil, nil, 0)
	wantStatus(t, opt, 204)
	if opt.Header().Get("Selfcloud-Max-Chunk-Size") != "4" || opt.Header().Get("Tus-Max-Size") != "16" ||
		!strings.Contains(opt.Header().Get("Tus-Extension"), "termination") {
		t.Errorf("OPTIONS = %v", opt.Header())
	}
}

// TestUploadCreateRateLimit: creation is limited per caller by upload.create_per_minute, and another caller is not
// affected.
func TestUploadCreateRateLimit(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t, func(c *config.Config) { c.Upload.CreatePerMinute = 2 })
	for i := 0; i < 2; i++ {
		uploadID(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "f"+strconv.Itoa(i)+".txt")))
	}
	rec := createUpload(t, s, key, 1, md("folder", f.ID, "name", "third.txt"))
	wantError(t, rec, 429, apierr.RateLimited)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the refused creation has no Retry-After")
	}
	admin := adminKey(t, s)
	otherAcc, otherKey := newAccount(t, s, admin, "Other")
	otherFld := newFolder(t, s, otherKey, otherAcc.ID, "Docs")
	uploadID(t, createUpload(t, s, otherKey, 1, md("folder", otherFld.ID, "name", "o.txt")))
}

func TestUploadExpiresAndSweepRemovesIt(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) { c.Upload.Expiry = config.Duration(time.Hour) })
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "e.txt")))
	wantStatus(t, piece(t, s, key, upl, 0, "ab", nil), 204)
	// An upload file with no row, old enough to be abandoned.
	orphan := uploadFile(s, accID, "upl_"+strings.Repeat("a", 26))
	if err := os.WriteFile(orphan, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, past, past); err != nil {
		t.Fatal(err)
	}
	sw := sweep.New(sweep.Options{Store: s.store, Blobs: s.blobs, DeleteGrace: time.Hour, Interval: time.Hour,
		UploadExpiry: time.Hour})
	// The abandoned file is older than the expiry, so the first pass removes it; the upload is not
	// expired yet.
	res, err := sw.Once(context.Background(), store.Now())
	if err != nil || res.Uploads != 0 || res.UploadFiles != 1 {
		t.Fatalf("pass before expiry = %+v, %v", res, err)
	}
	res, err = sw.Once(context.Background(), store.Now().Add(2*time.Hour))
	if err != nil || res.Uploads != 1 || res.UploadFiles != 0 {
		t.Fatalf("pass after expiry = %+v, %v", res, err)
	}
	if _, err := os.Stat(uploadFile(s, accID, upl)); !errors.Is(err, os.ErrNotExist) {
		t.Error("expired upload's file remains")
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Error("orphan upload file remains")
	}
	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)
}

func TestUploadExpiredIsGone(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t, func(c *config.Config) { c.Upload.Expiry = config.Duration(time.Millisecond) })
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "gone.txt")))
	time.Sleep(5 * time.Millisecond)
	wantError(t, piece(t, s, key, upl, 0, "abcde", nil), 410, apierr.UploadExpired)
}

func TestUploadTermination(t *testing.T) {
	t.Parallel()
	s, key, accID, f := uploadSetup(t)
	upl := uploadID(t, createUpload(t, s, key, 5, md("folder", f.ID, "name", "t.txt")))
	wantStatus(t, piece(t, s, key, upl, 0, "ab", nil), 204)
	wantStatus(t, upCall(t, s, "DELETE", "/api/v1/uploads/"+upl, key, nil, nil, 0), 204)
	wantError(t, headUpload(t, s, key, upl), 404, apierr.NotFound)
	if _, err := os.Stat(uploadFile(s, accID, upl)); !errors.Is(err, os.ErrNotExist) {
		t.Error("terminated upload's file remains")
	}
	wantError(t, upCall(t, s, "DELETE", "/api/v1/uploads/"+upl, key, nil, nil, 0), 404, apierr.NotFound)
}

func startUserUpload(t *testing.T, fx *sharingFixture, sess testSession, folder, parent, name string) string {
	t.Helper()
	return uploadID(t, upSession(t, fx.s, sess, "POST", "/api/v1/uploads", map[string]string{
		"Upload-Length": "5", "Upload-Metadata": md("folder", folder, "parent", parent, "name", name),
		"Content-Type": uploadBodyType}, strings.NewReader("ab"), 2))
}

func wantUploadRemoved(t *testing.T, fx *sharingFixture, upl string) {
	t.Helper()
	if _, err := fx.s.store.Upload(t.Context(), fx.acc.ID, upl); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("upload %s after deletion: got %v, want ErrNotFound", upl, err)
	}
	if _, err := os.Stat(uploadFile(fx.s, fx.acc.ID, upl)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("upload file %s after deletion: got %v, want os.ErrNotExist", upl, err)
	}
}

func TestDeleteUserEndsUploads(t *testing.T) {
	for _, mode := range []string{"transfer", "delete_files"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			fx := newSharingFixture(t)
			folder := fx.personalFolder(t, fx.annSess)
			dir := fx.sessionDir(t, fx.annSess, folder, "/notes")
			fx.grant(t, fx.a.ID, fx.ann.ID, store.RoleContributor)
			uploads := []string{
				startUserUpload(t, fx, fx.annSess, folder, fx.rootOf(t, folder), "root.txt"),
				startUserUpload(t, fx, fx.annSess, folder, dir.ID, "nested.txt"),
				startUserUpload(t, fx, fx.annSess, fx.fld.ID, fx.a.ID, "team.txt"),
			}
			if got := fx.usage(t).reserved; got != 15 {
				t.Fatalf("reserved before deletion = %d, want 15", got)
			}
			query := "?delete_files=true"
			if mode == "transfer" {
				query = "?transfer_to=" + fx.bob.ID
			}
			wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.ann.ID+query, fx.key, nil), 204)
			if got := fx.usage(t).reserved; got != 0 {
				t.Errorf("reserved after deletion = %d, want 0", got)
			}
			for _, upl := range uploads {
				wantUploadRemoved(t, fx, upl)
				// Deletion ends the session before either request can look up the upload.
				url := "/api/v1/uploads/" + upl
				wantError(t, upSession(t, fx.s, fx.annSess, "HEAD", url, nil, nil, 0), 401, apierr.Unauthenticated)
				wantError(t, upSession(t, fx.s, fx.annSess, "PATCH", url, map[string]string{
					"Content-Type": uploadBodyType, "Upload-Offset": "2"}, strings.NewReader("cd"), 2), 401, apierr.Unauthenticated)
			}
		})
	}
}

func TestDeleteUserTransferOtherUploads(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	folder := fx.personalFolder(t, fx.annSess)
	dest := fx.personalFolder(t, fx.bobSess)
	dir := fx.sessionDir(t, fx.annSess, folder, "/notes")
	fx.grant(t, dir.ID, fx.bob.ID, store.RoleContributor)
	nested := startUserUpload(t, fx, fx.bobSess, folder, dir.ID, "nested.txt")
	root := uploadID(t, createUpload(t, fx.s, fx.key, 7, md("folder", folder, "parent", fx.rootOf(t, folder), "name", "root.txt")))
	wantStatus(t, piece(t, fx.s, fx.key, root, 0, "ab", nil), 204)
	if got := fx.usage(t).reserved; got != 12 {
		t.Fatalf("reserved before transfer = %d, want 12", got)
	}

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.ann.ID+"?transfer_to="+fx.bob.ID, fx.key, nil), 204)
	wantUploadRemoved(t, fx, root)
	wantError(t, headUpload(t, fx.s, fx.key, root), 404, apierr.NotFound)
	wantError(t, piece(t, fx.s, fx.key, root, 2, "cd", nil), 404, apierr.NotFound)
	usage, err := fx.s.store.FolderUsage(t.Context(), fx.acc.ID, dest)
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.usage(t).reserved; got != 5 || usage.Reserved != 5 {
		t.Errorf("reserved after transfer: account %d, recipient folder %d, want 5 each", got, usage.Reserved)
	}
	rec := upSession(t, fx.s, fx.bobSess, "PATCH", "/api/v1/uploads/"+nested, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "2"}, strings.NewReader("cd"), 2)
	wantStatus(t, rec, 204)
	if got := rec.Header().Get("Upload-Offset"); got != "4" {
		t.Errorf("offset after transfer and next piece = %q, want 4", got)
	}
}

func TestDeleteUserDeleteFilesOtherUploads(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	folder := fx.personalFolder(t, fx.annSess)
	dir := fx.sessionDir(t, fx.annSess, folder, "/notes")
	fx.grant(t, dir.ID, fx.bob.ID, store.RoleContributor)
	nested := startUserUpload(t, fx, fx.bobSess, folder, dir.ID, "nested.txt")
	root := uploadID(t, createUpload(t, fx.s, fx.key, 7, md("folder", folder, "parent", fx.rootOf(t, folder), "name", "root.txt")))
	wantStatus(t, piece(t, fx.s, fx.key, root, 0, "ab", nil), 204)
	for _, upl := range []string{nested, root} {
		if _, err := os.Stat(uploadFile(fx.s, fx.acc.ID, upl)); err != nil {
			t.Fatalf("upload file before deletion: %v", err)
		}
	}

	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.ann.ID+"?delete_files=true", fx.key, nil), 204)
	entries, _, err := fx.s.store.AuditLog(t.Context(), fx.acc.ID, "", true, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	audited := map[string]bool{}
	for _, e := range entries {
		if e.Action == "upload.delete" && e.Details["reason"] == "user.delete" {
			audited[e.Target] = true
		}
	}
	for _, upl := range []string{nested, root} {
		wantUploadRemoved(t, fx, upl)
		wantError(t, headUpload(t, fx.s, fx.key, upl), 404, apierr.NotFound)
		wantError(t, piece(t, fx.s, fx.key, upl, 2, "cd", nil), 404, apierr.NotFound)
		if !audited[upl] {
			t.Errorf("no upload.delete audit entry for %s", upl)
		}
	}
}

func TestDeleteUserRefusedKeepsUpload(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	folder := fx.personalFolder(t, fx.annSess)
	dir := fx.sessionDir(t, fx.annSess, folder, "/notes")
	upl := startUserUpload(t, fx, fx.annSess, folder, dir.ID, "notes.txt")

	// A nonempty personal folder requires a decision about its contents.
	wantError(t, call(t, fx.s, "DELETE", "/api/v1/accounts/"+fx.acc.ID+"/users/"+fx.ann.ID, fx.key, nil), 409, apierr.Conflict)
	if got := fx.usage(t).reserved; got != 5 {
		t.Errorf("reserved after refused deletion = %d, want 5", got)
	}
	wantStatus(t, upSession(t, fx.s, fx.annSess, "PATCH", "/api/v1/uploads/"+upl, map[string]string{
		"Content-Type": uploadBodyType, "Upload-Offset": "2"}, strings.NewReader("cde"), 3), 204)
}

func TestUploadDiskSpace(t *testing.T) {
	t.Parallel()
	// One account alone: its share is set to the whole pool, so this tests the install-wide rule.
	s, key, _, f := uploadSetup(t, func(c *config.Config) { c.Storage.MinFree = 50; c.Upload.MaxDiskSharePercent = 100 })
	free := uint64(100)
	s.freeBytes = func(string) (uint64, error) { return free, nil }
	// 100 bytes free, 50 kept back: a 60-byte file does not fit, a 50-byte one does.
	wantError(t, createUpload(t, s, key, 60, md("folder", f.ID, "name", "big.bin")), 507, apierr.StorageFull)
	upl := uploadID(t, createUpload(t, s, key, 50, md("folder", f.ID, "name", "ok.bin")))
	free = 55
	wantError(t, piece(t, s, key, upl, 0, strings.Repeat("x", 10), nil), 507, apierr.StorageFull)
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "0" {
		t.Errorf("offset after refused piece = %s", h.Header().Get("Upload-Offset"))
	}
}

func TestUploadOnePieceAtATime(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	s.uploadSlotWait = 100 * time.Millisecond
	upl := uploadID(t, createUpload(t, s, key, 4, md("folder", f.ID, "name", "busy.txt")))
	pr, pw := io.Pipe()
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- upCall(t, s, "PATCH", "/api/v1/uploads/"+upl, key, map[string]string{
			"Content-Type": uploadBodyType, "Upload-Offset": "0"}, pr, 4)
	}()
	_, _ = pw.Write([]byte("ab")) // the first piece is now in progress
	// Wait until the first piece holds the slot.
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.uploadSlotMu.Lock()
		_, busy := s.uploadSlots[upl]
		s.uploadSlotMu.Unlock()
		if busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first piece never took the slot")
		}
		time.Sleep(time.Millisecond)
	}
	wantError(t, piece(t, s, key, upl, 0, "zz", nil), 409, apierr.Locked)
	_, _ = pw.Write([]byte("cd"))
	_ = pw.Close()
	wantStatus(t, <-done, 204)
}

func TestUploadProtocolHeaders(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	// Without Tus-Resumable 1.0.0 the request is refused, with the version the server speaks.
	rec := upCall(t, s, "POST", "/api/v1/uploads", key, map[string]string{"Tus-Resumable": "0.2.2",
		"Upload-Length": "1", "Upload-Metadata": md("folder", f.ID, "name", "v.txt")}, nil, 0)
	wantError(t, rec, 412, apierr.PreconditionFailed)
	if rec.Header().Get("Tus-Version") != tusVersion {
		t.Errorf("Tus-Version = %q", rec.Header().Get("Tus-Version"))
	}
	upl := uploadID(t, createUpload(t, s, key, 3, md("folder", f.ID, "name", "h.txt")))
	// A piece must be an offset octet stream.
	wantError(t, upCall(t, s, "PATCH", "/api/v1/uploads/"+upl, key, map[string]string{
		"Content-Type": "text/plain", "Upload-Offset": "0"}, strings.NewReader("abc"), 3), 415, apierr.UnsupportedMedia)
	// Bad metadata is refused with the name rules.
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "bad/name")), 400, apierr.InvalidName)
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "a.txt", "on_conflict", "nope")), 400, apierr.InvalidRequest)
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "a.txt", "path", "/a/../b")), 400, apierr.InvalidPath)
	wantError(t, createUpload(t, s, key, 1, md("folder", f.ID, "name", "a.txt", "sha256", "xyz")), 400, apierr.InvalidRequest)
	// A declared length is required.
	wantError(t, upCall(t, s, "POST", "/api/v1/uploads", key, map[string]string{
		"Upload-Metadata": md("folder", f.ID, "name", "a.txt")}, nil, 0), 400, apierr.InvalidRequest)
	// tus-js-client and Uppy send filename; it is accepted in place of name.
	rec = createUpload(t, s, key, 1, md("folder", f.ID, "filename", "fn.txt"))
	wantStatus(t, rec, 201)
}

func TestUploadCreationWithBody(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	rec := upCall(t, s, "POST", "/api/v1/uploads", key, map[string]string{
		"Upload-Length": "5", "Upload-Metadata": md("folder", f.ID, "name", "cb.txt"),
		"Content-Type": uploadBodyType}, strings.NewReader("hello"), 5)
	wantStatus(t, rec, 201)
	if got := fileBody(t, s, key, rec.Header().Get(nodeHeader)); got != "hello" {
		t.Errorf("contents = %q", got)
	}
	n := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+rec.Header().Get(nodeHeader), key, nil))
	if got := rec.Header().Get(nodeETagHeader); got != n.ETag {
		t.Errorf("creation ETag = %q, GET ETag = %q", got, n.ETag)
	}
}

func TestUploadZeroLengthCreateReturnsNodeETag(t *testing.T) {
	t.Parallel()
	s, key, _, f := uploadSetup(t)
	rec := createUpload(t, s, key, 0, md("folder", f.ID, "name", "empty.txt"))
	wantStatus(t, rec, http.StatusCreated)
	nodeID := rec.Header().Get(nodeHeader)
	n := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+nodeID, key, nil))
	if got := rec.Header().Get(nodeETagHeader); got == "" || got != n.ETag {
		t.Errorf("zero-length create ETag = %q, GET ETag = %q", got, n.ETag)
	}
}

func TestUploadSpecDocumentsTusHeaders(t *testing.T) {
	t.Parallel()
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(apispec.Spec, &doc); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, p := range []string{"/api/v1/uploads", "/api/v1/uploads/{upl}"} {
		b, err := yaml.Marshal(doc.Paths[p])
		if err != nil {
			t.Fatal(err)
		}
		text.Write(b)
	}
	// The components hold the header definitions, so check those too.
	all := text.String()
	for _, h := range tusHeaders {
		if !strings.Contains(all, h) {
			t.Errorf("api/openapi.yaml does not mention the header %s on the upload routes", h)
		}
	}
}

// sha1Of is the SHA-1 digest of s, for the sha1 checksum test.
func sha1Of(s string) []byte {
	sum := sha1.Sum([]byte(s))
	return sum[:]
}
