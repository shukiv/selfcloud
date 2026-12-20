// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

// audioFixture reads one of the audio test files of internal/audio (ffmpeg made, one second of silence with tags).
func audioFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../audio/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// waitTags asks until the tags of a node are no longer being read, and returns that answer's body. It fails the test when
// no answer comes in time.
func waitTags(t *testing.T, s *Server, key, nodeID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		rec := rawCall(t, s, "GET", "/api/v1/nodes/"+nodeID+"/tags", key, "", nil)
		if rec.Code == http.StatusAccepted {
			if time.Now().After(deadline) {
				t.Fatalf("the tags of %s are still pending after 60 seconds", nodeID)
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		wantStatus(t, rec, http.StatusOK)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func TestAudioTagsAreReadServedAndListed(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/tag24.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))

	got := waitTags(t, s, key, song.ID)
	if got["state"] != "ready" || got["title"] != "שלום עולם" || got["artist"] != "Artist One" || got["album"] != "Album X" {
		t.Fatalf("tags: %v", got)
	}
	if d, _ := got["duration_ms"].(float64); d < 1040 || d > 1050 {
		t.Fatalf("duration_ms %v, want about 1044", got["duration_ms"])
	}

	// The listing carries the values of the file once they are read, and the batch route answers the same.
	list := decode[struct {
		Items []nodeJSON `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/folders/"+fld.ID+"/children", key, nil))
	if len(list.Items) != 1 || list.Items[0].Tags == nil || list.Items[0].Tags.Artist != "Artist One" {
		t.Fatalf("listing: %+v", list.Items)
	}
	batch := decode[struct {
		Items map[string]map[string]any `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/media/tags?ids="+song.ID, key, nil))
	if batch.Items[song.ID]["state"] != "ready" || batch.Items[song.ID]["title"] != "שלום עולם" {
		t.Fatalf("batch: %v", batch.Items)
	}

	// The cover is the file's thumbnail: a JPEG, from the thumbnail route, like an image's.
	rec := waitThumb(t, s, key, nil, song.ID, 0)
	wantStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("cover content type %q", rec.Header().Get("Content-Type"))
	}
	imageSize(t, rec.Body.Bytes())
}

func TestAudioWithoutTagsOrCoverSaysSo(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	plain := putImage(t, s, key, fld.ID, "/plain.mp3", "audio/mpeg", audioFixture(t, "v1.mp3"))

	got := waitTags(t, s, key, plain.ID)
	if got["state"] != "ready" || got["title"] != nil {
		t.Fatalf("a file with only the frames has no title: %v", got)
	}
	// No picture: the thumbnail is refused as a file with no thumbnail, after the read fails for want of one.
	if rec := waitThumb(t, s, key, nil, plain.ID, 0); rec.Code != http.StatusNotFound {
		t.Fatalf("cover of a file without one: %d %s", rec.Code, rec.Body)
	}
}

func TestCorruptAudioIsNoneNotAnError(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	junk := []byte(strings.Repeat("not audio at all, just text ", 40))
	bad := putImage(t, s, key, fld.ID, "/bad.flac", "audio/flac", junk)

	if got := waitTags(t, s, key, bad.ID); got["state"] != "none" {
		t.Fatalf("a file the reader refuses: %v", got)
	}
}

func TestTagsAreNotGivenToAnotherAccount(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	_, other := newAccount(t, s, admin, "Other")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/tag.flac", "audio/flac", audioFixture(t, "tag.flac"))
	waitTags(t, s, key, song.ID)

	if rec := rawCall(t, s, "GET", "/api/v1/nodes/"+song.ID+"/tags", other, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another account reads the tags: %d %s", rec.Code, rec.Body)
	}
	// The batch leaves the node out, which is the same answer as a node that does not exist.
	batch := decode[struct {
		Items map[string]any `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/media/tags?ids="+song.ID, other, nil))
	if _, ok := batch.Items[song.ID]; ok {
		t.Fatalf("another account sees the node in the batch: %v", batch.Items)
	}
}

func TestTagsOfAFolderOrAnImageAreNotFound(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 4, 4))

	if rec := rawCall(t, s, "GET", "/api/v1/nodes/"+fld.ID+"/tags", key, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a folder's tags: %d", rec.Code)
	}
	if rec := rawCall(t, s, "GET", "/api/v1/nodes/"+pic.ID+"/tags", key, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("an image's tags: %d", rec.Code)
	}
	batch := decode[struct {
		Items map[string]any `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/media/tags?ids="+fld.ID+","+pic.ID, key, nil))
	if len(batch.Items) != 0 {
		t.Fatalf("a folder and an image in the batch: %v", batch.Items)
	}
}

func TestTagsBatchRefusesBadIDs(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	_, key := newAccount(t, s, admin, "Acme")
	// One more than the batch allows: the count is checked before any ID is read.
	tooMany := strings.Repeat("nod_x,", tagsBatch) + "nod_x"
	for _, q := range []string{"", "nod_x", "nod_a,nod_a", tooMany} {
		if rec := rawCall(t, s, "GET", "/api/v1/media/tags?ids="+q, key, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("ids=%.30q: %d, want 400", q, rec.Code)
		}
	}
}

// A batch whose budget of new reads runs out is answered in part: the file already read is ready, and the one not yet read
// is "pending" for the client to ask again. The batch is not refused with 429 (decision 56).
func TestTagsBatchAnswersInPartWhenTheBudgetRunsOut(t *testing.T) {
	parallelUnlessRace(t)
	// Leave the files unread until the first lazy request.
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Media.LibraryScan = false })
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	read := putImage(t, s, key, fld.ID, "/tag.flac", "audio/flac", audioFixture(t, "tag.flac"))
	unread := putImage(t, s, key, fld.ID, "/tag24.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	// One new read is allowed: the single route spends it on the first file, which then finishes.
	s.limits["tags.enqueue"] = newLimiter(1)
	waitTags(t, s, key, read.ID)

	rec := call(t, s, "GET", "/api/v1/media/tags?ids="+read.ID+","+unread.ID, key, nil)
	wantStatus(t, rec, http.StatusOK)
	batch := decode[struct {
		Items map[string]map[string]any `json:"items"`
	}](t, rec)
	if got := batch.Items[read.ID]["state"]; got != "ready" {
		t.Fatalf("the read file: %v, want ready", batch.Items)
	}
	if got := batch.Items[unread.ID]["state"]; got != "pending" {
		t.Fatalf("the unread file: %v, want pending", batch.Items)
	}
}

// The batch route is limited per caller by its requests, not only by the reads it queues: each request walks up to tagsBatch
// nodes for access, and a caller who repeats the requests is refused with 429 once the budget is spent (decision 56). A caller
// with a budget left is answered as before.
func TestTagsBatchRequestsAreLimitedPerCaller(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	_, key := newAccount(t, s, admin, "Acme")
	s.limits["tags.batch"] = newLimiter(2)
	// A node that does not exist: each request still costs its access walk, which is what the limit counts.
	path := "/api/v1/media/tags?ids=" + id.New("nod")
	for i := 0; i < 2; i++ {
		wantStatus(t, rawCall(t, s, "GET", path, key, "", nil), http.StatusOK)
	}
	wantStatus(t, rawCall(t, s, "GET", path, key, "", nil), http.StatusTooManyRequests)
}

// listedTags returns the tags a listing shows, by node ID. A listing that is refused shows none.
func listedTags(t *testing.T, rec *httptest.ResponseRecorder) map[string]*tagsJSON {
	t.Helper()
	out := map[string]*tagsJSON{}
	if rec.Code != http.StatusOK {
		return out
	}
	list := decode[struct {
		Items []nodeJSON `json:"items"`
	}](t, rec)
	for _, it := range list.Items {
		out[it.ID] = it.Tags
	}
	return out
}

// assertNoTagsFor fails when a listing or a batch shows the tags of a node the caller must not see.
func assertNoTagsFor(t *testing.T, listing map[string]*tagsJSON, nodeID string) {
	t.Helper()
	if tags, ok := listing[nodeID]; ok && tags != nil {
		t.Fatalf("the listing shows tags of %s: %+v", nodeID, tags)
	}
}

// A file the caller cannot reach, and one in the trash, get the same answer as one that is not there: 404 on the single
// route, no item in the batch, and no tags in the listing (decision 56).
func TestTagsAreNotGivenWhereTheFileIsUnreachableOrTrashed(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	runThumbnails(t, fx.s)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.flac", "audio/flac", audioFixture(t, "tag.flac"))
	waitTags(t, fx.s, fx.key, song.ID)
	wantStatus(t, call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", fx.key, nil), http.StatusNotFound)

	// ann has no role on the file; the file is in a folder she cannot see.
	single := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+song.ID+"/tags", nil)
	wantStatus(t, single, http.StatusNotFound)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", nil), http.StatusNotFound)
	batch := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/media/tags?ids="+song.ID, nil)
	wantStatus(t, batch, http.StatusOK)
	if _, ok := decode[struct {
		Items map[string]any `json:"items"`
	}](t, batch).Items[song.ID]; ok {
		t.Fatal("the batch names an unreachable file")
	}
	assertNoTagsFor(t, listedTags(t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/folders/"+fx.fld.ID+"/children", nil)), song.ID)

	// The owner trashes the file: the same answers for the owner, who could read it a moment before.
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+song.ID, fx.key, nil), http.StatusNoContent)
	wantStatus(t, call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/tags", fx.key, nil), http.StatusNotFound)
	batch = call(t, fx.s, "GET", "/api/v1/media/tags?ids="+song.ID, fx.key, nil)
	wantStatus(t, batch, http.StatusOK)
	if _, ok := decode[struct {
		Items map[string]any `json:"items"`
	}](t, batch).Items[song.ID]; ok {
		t.Fatal("the batch names a trashed file")
	}
	assertNoTagsFor(t, listedTags(t, call(t, fx.s, "GET", "/api/v1/folders/"+fx.fld.ID+"/children", fx.key, nil)), song.ID)
}

// A token scoped to another folder reaches none of this folder's audio: the same answers as for a file that is not there.
func TestTagsAreNotGivenThroughAnotherFoldersToken(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	runThumbnails(t, fx.s)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.flac", "audio/flac", audioFixture(t, "tag.flac"))
	waitTags(t, fx.s, fx.key, song.ID)
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	tok := mintToken(t, fx.s, fx.key, fx.acc.ID, other.ID, "")

	wantStatus(t, rawCall(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/tags", tok, "", nil), http.StatusNotFound)
	wantStatus(t, rawCall(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", tok, "", nil), http.StatusNotFound)
	batch := call(t, fx.s, "GET", "/api/v1/media/tags?ids="+song.ID, tok, nil)
	wantStatus(t, batch, http.StatusOK)
	if _, ok := decode[struct {
		Items map[string]any `json:"items"`
	}](t, batch).Items[song.ID]; ok {
		t.Fatal("the batch names a file of another folder")
	}
	assertNoTagsFor(t, listedTags(t, call(t, fx.s, "GET", "/api/v1/folders/"+fx.fld.ID+"/children", tok, nil)), song.ID)
}

// An anyone-link visitor is refused by the tags route, the lyrics route and the batch (link_route, as for a thumbnail). The folder listing is
// refused to a file's link, so it shows no tags either; a folder-level link is not used here because it is not a node.
func TestTagsAreNotGivenToAnAnyoneVisitor(t *testing.T) {
	t.Parallel()
	fx := newAnyoneFixture(t)
	runThumbnails(t, fx.s)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.flac", "audio/flac", audioFixture(t, "tag.flac"))
	waitTags(t, fx.s, fx.key, song.ID)
	_, secret := fx.makeAnyone(t, song.ID, nil)
	vis := fx.visitAnyone(t, secret, "")

	wantError(t, call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/tags", vis, nil), http.StatusForbidden, apierr.Forbidden)
	lyrics := call(t, fx.s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", vis, nil)
	wantError(t, lyrics, http.StatusForbidden, apierr.Forbidden)
	if !strings.Contains(lyrics.Body.String(), "link_route") {
		t.Fatalf("the visitor's lyrics refusal: %s, want the link_route reason the tags route gives", lyrics.Body)
	}
	wantError(t, call(t, fx.s, "GET", "/api/v1/media/tags?ids="+song.ID, vis, nil), http.StatusForbidden, apierr.Forbidden)
	assertNoTagsFor(t, listedTags(t, call(t, fx.s, "GET", "/api/v1/folders/"+fx.fld.ID+"/children", vis, nil)), song.ID)
}

// A viewer whose file may not be downloaded still gets its tags on the route and in the listing: a tags read is viewing,
// not downloading. Whether covers and tags should be refused to such a viewer is for the owner to decide (decision 56).
func TestTagsAreGivenToANoDownloadViewer(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	runThumbnails(t, fx.s)
	song := putImage(t, fx.s, fx.key, fx.fld.ID, "/song.flac", "audio/flac", audioFixture(t, "tag.flac"))
	waitTags(t, fx.s, fx.key, song.ID)
	node, err := fx.s.store.Node(context.Background(), fx.acc.ID, song.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		return tx.UpsertAudioTags(context.Background(), fx.acc.ID, node.BlobID, store.AudioTags{Title: "Flac Title", Lyrics: "<script>plain</script>"})
	}); err != nil {
		t.Fatal(err)
	}
	fx.setPerm(t, fx.rootOf(t, fx.fld.ID), fx.ann.ID, "viewer")
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+song.ID, fx.key, map[string]any{"no_download": true}), 200)

	single := decode[map[string]any](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+song.ID+"/tags", nil))
	if single["state"] != "ready" || single["title"] != "Flac Title" || single["has_lyrics"] != true {
		t.Fatalf("the viewer's single answer: %v", single)
	}
	lyrics := decode[map[string]string](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", nil))
	if lyrics["text"] != "<script>plain</script>" {
		t.Fatalf("the viewer's lyrics: %v", lyrics)
	}
	list := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/folders/"+fx.fld.ID+"/children", nil)
	if got := listedTags(t, list)[song.ID]; got == nil || got.Title != "Flac Title" {
		t.Fatalf("the viewer's listing shows %+v for the file", got)
	}
}

// An administrator who signs in as a member sees what the member sees: the batch and the single route refuse the file the
// member has no role on, and the listing shows no tags for it.
func TestTagsFollowAnImpersonationsReach(t *testing.T) {
	t.Parallel()
	fx := newImpFix(t, true)
	runThumbnails(t, fx.s)
	fld := newFolder(t, fx.s, fx.accKey, fx.acc.ID, "Music")
	mine := putImage(t, fx.s, fx.accKey, fld.ID, "/mine.flac", "audio/flac", audioFixture(t, "tag.flac"))
	private := putImage(t, fx.s, fx.accKey, fld.ID, "/private.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	waitTags(t, fx.s, fx.accKey, mine.ID)
	waitTags(t, fx.s, fx.accKey, private.ID)
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+mine.ID+"/permissions/"+fx.member.ID, fx.accKey,
		map[string]any{"role": "viewer"}), 200)

	rec := fx.signInAs(t, fx.member.ID)
	wantStatus(t, rec, http.StatusOK)
	sess := sessionFrom(t, fx.s, rec)
	wantStatus(t, callSession(t, fx.s, sess, "GET", "/api/v1/nodes/"+mine.ID+"/tags", nil), http.StatusOK)
	wantStatus(t, callSession(t, fx.s, sess, "GET", "/api/v1/nodes/"+private.ID+"/tags", nil), http.StatusNotFound)
	wantStatus(t, callSession(t, fx.s, sess, "GET", "/api/v1/nodes/"+private.ID+"/lyrics", nil), http.StatusNotFound)
	batch := callSession(t, fx.s, sess, "GET", "/api/v1/media/tags?ids="+mine.ID+","+private.ID, nil)
	wantStatus(t, batch, http.StatusOK)
	items := decode[struct {
		Items map[string]map[string]any `json:"items"`
	}](t, batch).Items
	if items[mine.ID]["state"] != "ready" {
		t.Fatalf("the batch for the member's own file: %v", items)
	}
	if _, ok := items[private.ID]; ok {
		t.Fatal("the batch names the file the member cannot reach")
	}
	assertNoTagsFor(t, listedTags(t, callSession(t, fx.s, sess, "GET", "/api/v1/folders/"+fld.ID+"/children", nil)), private.ID)
}

// flacWithComments is a FLAC stream with no audio: STREAMINFO for one second at 44.1 kHz, then a Vorbis comment block with
// the given NAME=value entries.
func flacWithComments(entries ...string) []byte {
	info := make([]byte, 34)
	info[10], info[11], info[12] = 0x0A, 0xC4, 0x40 // 44100 Hz
	binary.BigEndian.PutUint32(info[14:18], 44100)
	block := binary.LittleEndian.AppendUint32(nil, 0)
	block = binary.LittleEndian.AppendUint32(block, uint32(len(entries)))
	for _, e := range entries {
		block = binary.LittleEndian.AppendUint32(block, uint32(len(e)))
		block = append(block, e...)
	}
	b := append([]byte("fLaC\x00\x00\x00\x22"), info...)
	b = append(b, 0x84, byte(len(block)>>16), byte(len(block)>>8), byte(len(block)))
	return append(b, block...)
}

// The newer tags are served by the single route, the batch and the listing, and the lyrics by their own route: plain text
// with their lines, markup kept as text. A file without lyrics says none, and its lyrics are not found.
func TestNewerTagsAndLyricsAreServed(t *testing.T) {
	parallelUnlessRace(t)
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/song.flac", "audio/flac", flacWithComments("TITLE=Song", "ALBUMARTIST=Various",
		"GENRE=Rock", "GENRE=Jazz", "TRACKNUMBER=3/12", "DISCNUMBER=1/2", "DATE=2024-03-02",
		"LYRICS=<script>alert(1)</script>\r\nline\x1btwo\r\n\r\n\r\n\r\nزن\u200cها\x00"))

	got := waitTags(t, s, key, song.ID)
	want := map[string]any{"state": "ready", "title": "Song", "album_artist": "Various", "genres": []any{"Rock", "Jazz"},
		"track": 3.0, "track_total": 12.0, "disc": 1.0, "disc_total": 2.0, "year": 2024.0, "has_lyrics": true, "duration_ms": 1000.0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags: %v\nwant %v", got, want)
	}
	lyrics := decode[map[string]string](t, call(t, s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", key, nil))
	if want := "<script>alert(1)</script>\nline two\n\n\nزن\u200cها"; lyrics["text"] != want {
		t.Fatalf("lyrics %q, want %q", lyrics["text"], want)
	}
	batch := decode[struct {
		Items map[string]map[string]any `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/media/tags?ids="+song.ID, key, nil))
	if b := batch.Items[song.ID]; b["has_lyrics"] != true || b["year"] != 2024.0 || !reflect.DeepEqual(b["genres"], []any{"Rock", "Jazz"}) {
		t.Fatalf("batch: %v", b)
	}
	listed := listedTags(t, call(t, s, "GET", "/api/v1/folders/"+fld.ID+"/children", key, nil))[song.ID]
	if listed == nil || !listed.HasLyrics || listed.AlbumArtist != "Various" || listed.TrackTotal != 12 {
		t.Fatalf("listing: %+v", listed)
	}

	plain := putImage(t, s, key, fld.ID, "/plain.flac", "audio/flac", audioFixture(t, "tag.flac"))
	if got := waitTags(t, s, key, plain.ID); got["has_lyrics"] != nil || got["genres"] != nil || got["year"] != nil {
		t.Fatalf("a file without the newer tags: %v", got)
	}
	wantError(t, call(t, s, "GET", "/api/v1/nodes/"+plain.ID+"/lyrics", key, nil), http.StatusNotFound, apierr.NotFound)
}

// withPreviousRead stores a ready read of the previous tags reader for a node, with the given title, and returns the node.
func withPreviousRead(t *testing.T, s *Server, accountID, nodeID, title string) *store.Node {
	t.Helper()
	ctx := context.Background()
	n, err := s.store.Node(ctx, accountID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	old := id.New("drv")
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.InsertDerivedPending(ctx, &store.Derived{ID: old, AccountID: accountID, BlobID: n.BlobID,
			Kind: store.AudioTagsKind, Converter: "tags-go-1+old", CreatedAt: time.Now()}); err != nil {
			return err
		}
		if _, err := tx.CompleteDerived(ctx, accountID, old, 0, "", time.Now()); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, accountID, n.BlobID, store.AudioTags{Title: title})
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// A spent budget of new reads does not hide the previous reader's values: the single route serves them instead of 429. A
// file with no values is still refused with 429 and nothing is queued for it.
func TestPreviousReadersTagsAreServedWhenTheBudgetIsSpent(t *testing.T) {
	parallelUnlessRace(t)
	// Leave the files unread until the first lazy request.
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Media.LibraryScan = false })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	first := putImage(t, s, key, fld.ID, "/first.flac", "audio/flac", audioFixture(t, "tag.flac"))
	song := putImage(t, s, key, fld.ID, "/song.flac", "audio/flac", flacWithComments("TITLE=New title"))
	unread := putImage(t, s, key, fld.ID, "/unread.mp3", "audio/mpeg", audioFixture(t, "tag24.mp3"))
	n := withPreviousRead(t, s, acc.ID, song.ID, "Previous title")
	s.limits["tags.enqueue"] = newLimiter(1)
	wantStatus(t, call(t, s, "GET", "/api/v1/nodes/"+first.ID+"/tags", key, nil), http.StatusAccepted)

	got := decode[map[string]any](t, call(t, s, "GET", "/api/v1/nodes/"+song.ID+"/tags", key, nil))
	if got["state"] != "ready" || got["title"] != "Previous title" {
		t.Fatalf("with the budget spent: %v, want the previous title", got)
	}
	if ans, err := s.derivedPool.PeekTags(context.Background(), acc.ID, n.BlobID); err != nil || ans.State != "" {
		t.Fatalf("a read was queued past the budget: %+v %v", ans, err)
	}
	wantError(t, call(t, s, "GET", "/api/v1/nodes/"+unread.ID+"/tags", key, nil), http.StatusTooManyRequests, apierr.RateLimited)
}

// Until a file is read by the current reader, the previous reader's values are served by the single route (HEAD too), the
// batch and the listing, and the new read is queued; there are no lyrics until it is done. Then its values are served.
func TestPreviousReadersTagsAreServedUntilTheNewRead(t *testing.T) {
	parallelUnlessRace(t)
	// Leave the files unread until the first lazy request.
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Media.LibraryScan = false })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Music")
	song := putImage(t, s, key, fld.ID, "/song.flac", "audio/flac", flacWithComments("TITLE=New title", "LYRICS=la la"))
	ctx := context.Background()
	n := withPreviousRead(t, s, acc.ID, song.ID, "Previous title")

	tagsPath := "/api/v1/nodes/" + song.ID + "/tags"
	wantStatus(t, rawCall(t, s, "HEAD", tagsPath, key, "", nil), http.StatusOK)
	got := decode[map[string]any](t, call(t, s, "GET", tagsPath, key, nil))
	if got["state"] != "ready" || got["title"] != "Previous title" || got["has_lyrics"] != nil {
		t.Fatalf("before the new read: %v, want the previous title and no lyrics", got)
	}
	if ans, err := s.derivedPool.PeekTags(ctx, acc.ID, n.BlobID); err != nil || ans.State != store.DerivedPending {
		t.Fatalf("the new read: %+v %v, want it queued", ans, err)
	}
	wantError(t, call(t, s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", key, nil), http.StatusNotFound, apierr.NotFound)
	batch := decode[struct {
		Items map[string]map[string]any `json:"items"`
	}](t, call(t, s, "GET", "/api/v1/media/tags?ids="+song.ID, key, nil))
	if b := batch.Items[song.ID]; b["state"] != "ready" || b["title"] != "Previous title" {
		t.Fatalf("batch before the new read: %v", b)
	}
	if listed := listedTags(t, call(t, s, "GET", "/api/v1/folders/"+fld.ID+"/children", key, nil))[song.ID]; listed == nil ||
		listed.Title != "Previous title" {
		t.Fatalf("listing before the new read: %+v", listed)
	}

	runThumbnails(t, s)
	deadline := time.Now().Add(60 * time.Second)
	for {
		got = decode[map[string]any](t, call(t, s, "GET", tagsPath, key, nil))
		if got["title"] == "New title" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new read is not served after 60 seconds: %v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got["has_lyrics"] != true {
		t.Fatalf("after the new read: %v, want lyrics", got)
	}
	if lyrics := decode[map[string]string](t, call(t, s, "GET", "/api/v1/nodes/"+song.ID+"/lyrics", key, nil)); lyrics["text"] != "la la" {
		t.Fatalf("lyrics after the new read: %v", lyrics)
	}
}
