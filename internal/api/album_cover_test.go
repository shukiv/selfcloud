// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// The fixture supplies tag rows itself, so leave uploads unread.
func coverTestConfig(c *config.Config) {
	c.AlbumCovers.Enabled = true
	c.Media.LibraryScan = false
}

// setAudioTags writes a ready audio-tags read for a node, so the cover route sees artist and album without running the
// child.
func setAudioTags(t *testing.T, s *Server, accountID, nodeID, artist, album string) {
	t.Helper()
	ctx := context.Background()
	n, err := s.store.Node(ctx, accountID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	now := s.store.Clock()
	d := &store.Derived{ID: id.New("drv"), AccountID: accountID, BlobID: n.BlobID, Kind: store.AudioTagsKind,
		Converter: s.derivedPool.TagsConverter(), CreatedAt: now}
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		ok, err := tx.InsertDerivedPending(ctx, d)
		if err != nil {
			return err
		}
		if ok {
			if _, err := tx.CompleteDerived(ctx, accountID, d.ID, 0, "", now); err != nil {
				return err
			}
		}
		return tx.UpsertAudioTags(ctx, accountID, n.BlobID, store.AudioTags{Artist: artist, Album: album})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func setCoverRow(t *testing.T, s *Server, accountID, state, artist, album string, retryAt time.Time) *store.AlbumCover {
	t.Helper()
	ctx := context.Background()
	now := s.store.Clock()
	key := covers.Key(artist, album)
	row := &store.AlbumCover{Key: key, AccountID: accountID, Artist: artist, Album: album, CreatedAt: now}
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		ok, err := tx.InsertAlbumCoverPending(ctx, row)
		if err != nil || !ok {
			return err
		}
		switch state {
		case store.AlbumCoverNone:
			_, err = tx.MarkAlbumCoverNone(ctx, row.AccountID, key, retryAt, now)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestAlbumCoverHeadNeverStartsOrReopensWork(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/song.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, song.ID, "Demo Artist", "Demo Album")

	if rec := albumCoverRequest(t, s, "HEAD", key, song.ID, nil); !noCoverAnswer(rec) {
		t.Fatalf("HEAD with no row = %d, length %d, Cache-Control %q; want an empty no-store 204", rec.StatusCode,
			rec.ContentLength, rec.Header.Get("Cache-Control"))
	}
	if coverCount(t, s) != 0 || len(s.limits["cover.enqueue"].buckets) != 0 {
		t.Fatal("HEAD with no row queued a cover or charged the enqueue limiter")
	}

	setCoverRow(t, s, acc.ID, store.AlbumCoverPending, "Demo Artist", "Demo Album", time.Time{})
	if rec := albumCoverRequest(t, s, "HEAD", key, song.ID, nil); rec.StatusCode != http.StatusAccepted ||
		rec.Header.Get("Retry-After") != "5" || rec.ContentLength > 0 {
		t.Fatalf("HEAD with pending row = %d, Retry-After %q, length %d", rec.StatusCode, rec.Header.Get("Retry-After"), rec.ContentLength)
	}

	if err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.MarkAlbumCoverNone(context.Background(), acc.ID, covers.Key("Demo Artist", "Demo Album"),
			s.store.Clock().Add(-time.Minute), s.store.Clock())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rec := albumCoverRequest(t, s, "HEAD", key, song.ID, nil); !noCoverAnswer(rec) {
		t.Fatalf("HEAD with expired none row = %d, want an empty no-store 204", rec.StatusCode)
	}
	row, err := s.store.AlbumCoverByKey(context.Background(), acc.ID, covers.Key("Demo Artist", "Demo Album"))
	if err != nil || row.State != store.AlbumCoverNone {
		t.Fatalf("HEAD reopened an expired miss: row=%+v err=%v", row, err)
	}
}

func TestAlbumCoverAccountQueueCap(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/song.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, song.ID, "Demo Artist", "Demo Album")
	now := s.store.Clock()
	if err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < store.AlbumCoverAccountPendingLimit; i++ {
			_, err := tx.InsertAlbumCoverPending(context.Background(), &store.AlbumCover{Key: fmt.Sprintf("seed-%04d", i),
				AccountID: acc.ID, Artist: "Demo Artist", Album: fmt.Sprintf("Demo Album %d", i), CreatedAt: now})
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := coverCount(t, s)
	rec := albumCoverRequest(t, s, "GET", key, song.ID, nil)
	if rec.StatusCode != http.StatusTooManyRequests || rec.Header.Get("Retry-After") != "300" {
		t.Fatalf("queue cap = %d Retry-After %q body %s", rec.StatusCode, rec.Header.Get("Retry-After"), rec.Body)
	}
	if got := coverCount(t, s); got != before {
		t.Fatalf("queue cap inserted a row: count %d, was %d", got, before)
	}
}

func coverCount(t *testing.T, s *Server) int {
	t.Helper()
	var n int
	if err := s.store.Read(context.Background(), func(q store.Querier) error {
		return q.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM album_covers").Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func albumCoverRequest(t *testing.T, s *Server, method, cred, nodeID string, hdr map[string]string) *http.Response {
	t.Helper()
	rec := rawCall(t, s, method, "/api/v1/nodes/"+nodeID+"/album-cover", cred, "", hdr)
	return rec.Result()
}

// noCoverAnswer reports a "no cover to show" answer: 204 with no body and no content type, and not kept in a cache.
func noCoverAnswer(rec *http.Response) bool {
	body, err := io.ReadAll(rec.Body)
	return err == nil && rec.StatusCode == http.StatusNoContent && len(body) == 0 &&
		rec.Header.Get("Content-Type") == "" && rec.Header.Get("Cache-Control") == "no-store"
}

func TestAlbumCoverOffAndNotAudio(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Media.LibraryScan = false })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/song.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, song.ID, "Demo Artist", "Demo Album")

	wantError(t, rawCall(t, s, "GET", "/api/v1/nodes/"+song.ID+"/album-cover", key, "", nil),
		http.StatusNotFound, apierr.FeatureOff)
}

func TestAlbumCoverRoute(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	_, other := newAccount(t, s, admin, "Other")
	fld := newFolder(t, s, key, acc.ID, "Music")

	// Another account, an image file and an audio file with no tags have no cover.
	song := putImage(t, s, key, fld.ID, "/song.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, song.ID, "Demo Artist", "Demo Album")
	if rec := albumCoverRequest(t, s, "GET", other, song.ID, nil); rec.StatusCode != http.StatusNotFound {
		t.Fatalf("another account: %d", rec.StatusCode)
	}
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", []byte("png"))
	if rec := albumCoverRequest(t, s, "GET", key, pic.ID, nil); rec.StatusCode != http.StatusNotFound {
		t.Fatalf("an image file: %d", rec.StatusCode)
	}
	// An audio file the caller can read with no tags has nothing to show: an empty 204, not an error.
	plain := putImage(t, s, key, fld.ID, "/plain.mp3", "audio/mpeg", []byte("audio"))
	if rec := albumCoverRequest(t, s, "GET", key, plain.ID, nil); !noCoverAnswer(rec) {
		t.Fatalf("an audio file with no tags: %d, want an empty no-store 204", rec.StatusCode)
	}

	// The first ask queues the search; a second ask queues nothing more.
	rec := albumCoverRequest(t, s, "GET", key, song.ID, nil)
	if rec.StatusCode != http.StatusAccepted || rec.Header.Get("Retry-After") != "5" {
		t.Fatalf("first ask: %d, Retry-After %q", rec.StatusCode, rec.Header.Get("Retry-After"))
	}
	if got := coverCount(t, s); got != 1 {
		t.Fatalf("rows after the first ask = %d, want 1", got)
	}
	if rec := albumCoverRequest(t, s, "GET", key, song.ID, nil); rec.StatusCode != http.StatusAccepted {
		t.Fatalf("second ask: %d", rec.StatusCode)
	}
	if got := coverCount(t, s); got != 1 {
		t.Fatalf("rows after the second ask = %d, want 1", got)
	}

	// A ready row is served, with HEAD and If-None-Match.
	img := []byte("a jpeg")
	sum := sha256.Sum256(img)
	sha := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(s.albumCoverDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.albumCoverDir(), sha+".jpg"), img, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.MarkAlbumCoverReady(ctx, acc.ID, covers.Key("Demo Artist", "Demo Album"),
			"11111111-1111-1111-1111-111111111111", sha, int64(len(img)), s.store.Clock())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec = albumCoverRequest(t, s, "GET", key, song.ID, nil)
	if rec.StatusCode != http.StatusOK || rec.Header.Get("Content-Type") != "image/jpeg" ||
		rec.Header.Get("ETag") != `"`+sha+`"` || rec.Header.Get("Cache-Control") != coverCacheControl {
		t.Fatalf("ready: %d %v", rec.StatusCode, rec.Header)
	}
	head := albumCoverRequest(t, s, "HEAD", key, song.ID, nil)
	if head.StatusCode != http.StatusOK || head.ContentLength != int64(len(img)) {
		t.Fatalf("HEAD ready: %d, length %d", head.StatusCode, head.ContentLength)
	}
	if rec := albumCoverRequest(t, s, "GET", key, song.ID, map[string]string{"If-None-Match": `"` + sha + `"`}); rec.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", rec.StatusCode)
	}

	// A miss with time left answers an empty no-store 204; an expired one queues again.
	miss := putImage(t, s, key, fld.ID, "/miss.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, miss.ID, "Demo Artist", "Missing Album")
	setCoverRow(t, s, acc.ID, store.AlbumCoverNone, "Demo Artist", "Missing Album", time.Now().Add(time.Hour))
	if rec := albumCoverRequest(t, s, "GET", key, miss.ID, nil); !noCoverAnswer(rec) {
		t.Fatalf("a fresh miss: %d, want an empty no-store 204", rec.StatusCode)
	}
	// Another account asking for the same miss still gets 404: a 204 is only for a caller who can read the file.
	if rec := albumCoverRequest(t, s, "GET", other, miss.ID, nil); rec.StatusCode != http.StatusNotFound {
		t.Fatalf("another account asking for a miss: %d, want 404", rec.StatusCode)
	}

	expired := putImage(t, s, key, fld.ID, "/expired.mp3", "audio/mpeg", []byte("audio"))
	setAudioTags(t, s, acc.ID, expired.ID, "Demo Artist", "Expired Album")
	setCoverRow(t, s, acc.ID, store.AlbumCoverNone, "Demo Artist", "Expired Album", time.Now().Add(-time.Hour))
	if rec := albumCoverRequest(t, s, "GET", key, expired.ID, nil); rec.StatusCode != http.StatusAccepted {
		t.Fatalf("an expired miss: %d", rec.StatusCode)
	}
	row, err := s.store.AlbumCoverByKey(ctx, acc.ID, covers.Key("Demo Artist", "Expired Album"))
	if err != nil || row.State != store.AlbumCoverPending {
		t.Fatalf("the expired miss was not reopened: %+v %v", row, err)
	}
}

// TestAlbumCoverStateIsPrivatePerAccount fails before per-account keys because account B inherits account A's ready row.
func TestAlbumCoverStateIsPrivatePerAccount(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	accA, keyA := newAccount(t, s, admin, "A")
	accB, keyB := newAccount(t, s, admin, "B")
	folderA := newFolder(t, s, keyA, accA.ID, "Music")
	folderB := newFolder(t, s, keyB, accB.ID, "Music")
	songA := putImage(t, s, keyA, folderA.ID, "/song.mp3", "audio/mpeg", []byte("audio-a"))
	songB := putImage(t, s, keyB, folderB.ID, "/song.mp3", "audio/mpeg", []byte("audio-b"))
	setAudioTags(t, s, accA.ID, songA.ID, "Shared Artist", "Shared Album")
	setAudioTags(t, s, accB.ID, songB.ID, "Shared Artist", "Shared Album")

	if rec := albumCoverRequest(t, s, "GET", keyA, songA.ID, nil); rec.StatusCode != http.StatusAccepted {
		t.Fatalf("account A first ask = %d, want 202", rec.StatusCode)
	}
	key := covers.Key("Shared Artist", "Shared Album")
	img := []byte("shared jpeg")
	sum := sha256.Sum256(img)
	sha := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(s.albumCoverDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.albumCoverDir(), sha+".jpg"), img, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.MarkAlbumCoverReady(context.Background(), accA.ID, key,
			"11111111-1111-1111-1111-111111111111", sha, int64(len(img)), s.store.Clock())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rec := albumCoverRequest(t, s, "GET", keyA, songA.ID, nil); rec.StatusCode != http.StatusOK {
		t.Fatalf("account A ready answer = %d, want 200", rec.StatusCode)
	}
	if rec := albumCoverRequest(t, s, "HEAD", keyB, songB.ID, nil); !noCoverAnswer(rec) {
		t.Fatalf("account B HEAD before lookup = %d, want 204", rec.StatusCode)
	}
	if rec := albumCoverRequest(t, s, "GET", keyB, songB.ID, nil); rec.StatusCode != http.StatusAccepted {
		t.Fatalf("account B first ask = %d, want 202", rec.StatusCode)
	}
	if rec := albumCoverRequest(t, s, "GET", keyB, songB.ID, nil); rec.StatusCode != http.StatusAccepted {
		t.Fatalf("account B pending answer = %d, want 202", rec.StatusCode)
	}
	rowA, errA := s.store.AlbumCoverByKey(context.Background(), accA.ID, key)
	rowB, errB := s.store.AlbumCoverByKey(context.Background(), accB.ID, key)
	if errA != nil || rowA.State != store.AlbumCoverReady || errB != nil || rowB.State != store.AlbumCoverPending {
		t.Fatalf("account rows: A=%+v (%v), B=%+v (%v)", rowA, errA, rowB, errB)
	}
}

func TestAlbumCoverEnqueueIsLimited(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	for i := range 61 {
		node := putImage(t, s, key, fld.ID, fmt.Sprintf("/song%d.mp3", i), "audio/mpeg", []byte("audio"))
		setAudioTags(t, s, acc.ID, node.ID, "Demo Artist", fmt.Sprintf("Demo Album %d", i))
		rec := albumCoverRequest(t, s, "GET", key, node.ID, nil)
		want := http.StatusAccepted
		if i == 60 {
			want = http.StatusTooManyRequests
			if e := decodeError(t, rawCall(t, s, "GET", "/api/v1/nodes/"+node.ID+"/album-cover", key, "", nil)); e.Code != apierr.RateLimited {
				t.Fatalf("the 61st answer's code = %s", e.Code)
			}
		}
		if rec.StatusCode != want {
			t.Fatalf("ask %d: %d, want %d", i+1, rec.StatusCode, want)
		}
	}
}

// A file whose blob is removed between its previous reader's values and their new read (derived.ErrNoBlob) skips that
// read: the folder listing still answers 200 with every file's values and queues the other file's read, and the cover
// route still serves the cover.
func TestStaleTagsOfARemovedBlobAreStillServed(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{}, coverTestConfig)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	gone := putImage(t, s, key, fld.ID, "/gone.flac", "audio/flac", flacWithComments("TITLE=New gone"))
	kept := putImage(t, s, key, fld.ID, "/kept.flac", "audio/flac", flacWithComments("TITLE=New kept"))
	g := withPreviousRead(t, s, acc.ID, gone.ID, "Gone title")
	k := withPreviousRead(t, s, acc.ID, kept.ID, "Kept title")
	ctx := context.Background()
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		return tx.UpsertAudioTags(ctx, acc.ID, g.BlobID, store.AudioTags{Title: "Gone title", Artist: "Demo Artist",
			Album: "Demo Album"})
	}); err != nil {
		t.Fatal(err)
	}
	s.staleTagsHook = func(blobID string) error {
		if blobID == g.BlobID {
			return derived.ErrNoBlob
		}
		return nil
	}

	rec := call(t, s, "GET", "/api/v1/folders/"+fld.ID+"/children", key, nil)
	wantStatus(t, rec, http.StatusOK)
	listed := listedTags(t, rec)
	if listed[gone.ID] == nil || listed[gone.ID].Title != "Gone title" || listed[kept.ID] == nil ||
		listed[kept.ID].Title != "Kept title" {
		t.Fatalf("listing: gone %+v, kept %+v, want both previous titles", listed[gone.ID], listed[kept.ID])
	}
	if ans, err := s.derivedPool.PeekTags(ctx, acc.ID, k.BlobID); err != nil || ans.State != store.DerivedPending {
		t.Fatalf("the kept file's new read: %+v %v, want it queued", ans, err)
	}

	img := []byte("a jpeg")
	sum := sha256.Sum256(img)
	sha := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(s.albumCoverDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.albumCoverDir(), sha+".jpg"), img, 0o600); err != nil {
		t.Fatal(err)
	}
	setCoverRow(t, s, acc.ID, store.AlbumCoverPending, "Demo Artist", "Demo Album", time.Time{})
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.MarkAlbumCoverReady(ctx, acc.ID, covers.Key("Demo Artist", "Demo Album"),
			"11111111-1111-1111-1111-111111111111", sha, int64(len(img)), s.store.Clock())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res := albumCoverRequest(t, s, "GET", key, gone.ID, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("the cover of the file whose blob is gone: %d, want 200", res.StatusCode)
	}
}
