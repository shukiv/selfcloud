// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

func TestEmbeddedSubtitleMappingSkipsPictureTrack(t *testing.T) {
	probe, err := thumb.ParseMediaProbe([]byte(`{"streams":[{"codec_type":"video"},{"codec_type":"subtitle","codec_name":"subrip"},{"codec_type":"subtitle","codec_name":"hdmv_pgs_subtitle"},{"codec_type":"subtitle","codec_name":"ass"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(probe.Tracks) != 3 || !probe.Tracks[0].Supported || probe.Tracks[1].Supported || !probe.Tracks[2].Supported {
		t.Fatalf("probe tracks = %+v", probe.Tracks)
	}
	indices, containerIndex := embeddedSubtitleMapping(probe.Tracks, 2)
	if !reflect.DeepEqual(indices, []int{0, 2}) || containerIndex != 1 {
		t.Fatalf("mapping = %v, %d; want [0 2], 1", indices, containerIndex)
	}
}

func TestEmbeddedTrackRoutesOffAndRejectNonFiles(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	setNodeMIME(t, fx, fx.deep.ID, "video/mp4")
	cfg := *fx.s.snap.Load()
	cfg.Media.EmbeddedTracks = false
	fx.s.snap.Store(&cfg)

	path := "/api/v1/nodes/" + fx.deep.ID
	got := decode[struct {
		Items    []subtitleJSON     `json:"items"`
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, callSession(t, fx.s, fx.annSess, "GET", path+"/subtitles", nil))
	if got.Embedded.State != "off" || len(got.Embedded.Tracks) != 0 {
		t.Fatalf("embedded listing = %+v, want off and empty", got.Embedded)
	}
	var chapters struct {
		State    string `json:"state"`
		Chapters []any  `json:"chapters"`
	}
	chapters = decode[struct {
		State    string `json:"state"`
		Chapters []any  `json:"chapters"`
	}](t, callSession(t, fx.s, fx.annSess, "GET", path+"/chapters", nil))
	if chapters.State != "off" || len(chapters.Chapters) != 0 {
		t.Fatalf("chapters = %+v, want off and empty", chapters)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", path+"/subtitles/embedded/0", nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+fx.b.ID+"/subtitles/embedded/0", nil), 404, apierr.NotFound)
}

func TestListSubtitlesKeepsSidecarsWhenProbeRateLimited(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	setNodeMIME(t, fx, fx.deep.ID, "video/mp4")
	sidecar := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/file.srt", "sidecar")
	if sidecar.ID == "" {
		t.Fatal("sidecar was not created")
	}
	cfg := *fx.s.snap.Load()
	cfg.Media.EmbeddedTracks = true
	fx.s.snap.Store(&cfg)
	fx.s.derivedPool = derived.NewPool(derived.Options{Store: fx.s.store, Blobs: fx.s.blobs,
		Cache: fx.s.derivedPool.Cache(), Queue: 16, FFmpegAvailable: true, FFmpegVersion: "media-test"})
	fx.s.limits["media.tracks"] = newLimiter(0)

	resp := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+fx.deep.ID+"/subtitles", nil)
	wantStatus(t, resp, 200)
	var body struct {
		Items    []subtitleJSON     `json:"items"`
		Embedded embeddedTracksJSON `json:"embedded"`
	}
	body = decode[struct {
		Items    []subtitleJSON     `json:"items"`
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, resp)
	if body.Embedded.State != "pending" || resp.Header().Get("Retry-After") != "2" {
		t.Fatalf("embedded result = %+v, Retry-After %q", body.Embedded, resp.Header().Get("Retry-After"))
	}
	if len(body.Items) != 1 || body.Items[0].ID != sidecar.ID || body.Items[0].Format != "srt" {
		t.Fatalf("sidecar items = %+v", body.Items)
	}
}

func setNodeMIME(t *testing.T, fx *sharingFixture, nodeID, mime string) {
	t.Helper()
	n, err := fx.s.store.Node(context.Background(), fx.acc.ID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	n.MimeType = mime
	n.ModifiedAt = time.Now()
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error { return tx.UpdateNode(context.Background(), n) }); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedTrackAPITransitionsAndOutputCap(t *testing.T) {
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	setNodeMIME(t, fx, fx.deep.ID, "video/mp4")
	cfg := *fx.s.snap.Load()
	cfg.Media.EmbeddedTracks = true
	fx.s.snap.Store(&cfg)
	fx.s.derivedPool = derived.NewPool(derived.Options{Store: fx.s.store, Blobs: fx.s.blobs,
		Cache: fx.s.derivedPool.Cache(), Queue: 16, FFmpegAvailable: true, FFmpegVersion: "media-test"})
	pool := fx.s.derivedPool
	base := "/api/v1/nodes/" + fx.deep.ID

	listing := callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles", nil)
	wantStatus(t, listing, 200)
	var body struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}
	body = decode[struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, listing)
	if body.Embedded.State != "pending" || listing.Header().Get("Retry-After") != "2" {
		t.Fatalf("first list state/header = %+v / %q", body.Embedded, listing.Header().Get("Retry-After"))
	}
	probeRow := derivedRow(t, fx, "media_probe", pool.MediaConverter(), fx.deep.ID)
	probeData := []byte("{\"streams\":[{\"codec_type\":\"video\"},{\"codec_type\":\"subtitle\",\"codec_name\":\"subrip\",\"tags\":{\"language\":\"eng\",\"title\":\"English\"}}],\"chapters\":[{\"start_time\":\"1.5\",\"end_time\":\"4\",\"tags\":{\"title\":\"Start\"}}]}")
	completeMediaRow(t, fx, probeRow.ID, fx.deep.ID, probeData)
	listing = callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles", nil)
	body = decode[struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, listing)
	if body.Embedded.State != "ready" || len(body.Embedded.Tracks) != 1 || !body.Embedded.Tracks[0].Supported {
		t.Fatalf("ready listing = %+v", body.Embedded)
	}
	var chapterBody struct {
		State    string          `json:"state"`
		Chapters []thumb.Chapter `json:"chapters"`
	}
	chapterBody = decode[struct {
		State    string          `json:"state"`
		Chapters []thumb.Chapter `json:"chapters"`
	}](t, callSession(t, fx.s, fx.annSess, "GET", base+"/chapters", nil))
	if chapterBody.State != "ready" || len(chapterBody.Chapters) != 1 || chapterBody.Chapters[0].Title != "Start" {
		t.Fatalf("ready chapters = %+v", chapterBody)
	}
	first := callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles/embedded/0", nil)
	wantStatus(t, first, 202)
	containerRow := derivedRow(t, fx, "media_subtitles", pool.MediaConverter(), fx.deep.ID)
	completeMediaRow(t, fx, containerRow.ID, fx.deep.ID, []byte("small container"))
	second := callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles/embedded/0", nil)
	wantStatus(t, second, 202)
	deepNode, err := fx.s.store.Node(context.Background(), fx.acc.ID, fx.deep.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ans, err := pool.PeekMediaContainer(context.Background(), fx.acc.ID, deepNode.BlobID); err != nil || ans.State != store.DerivedReady {
		t.Fatalf("container after completion = %+v, %v", ans, err)
	}
	subtitleRow, err := fx.s.store.DerivedFor(context.Background(), fx.acc.ID, deepNode.BlobID, "media_subtitle_0", pool.MediaConverter())
	if err != nil {
		t.Fatalf("subtitle row missing after %q: %v", second.Body.String(), err)
	}
	vtt := []byte("WEBVTT\n\n00:00:01.500 --> 00:00:04.000\nHello\n")
	completeMediaRow(t, fx, subtitleRow.ID, fx.deep.ID, vtt)
	ready := callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles/embedded/0", nil)
	wantStatus(t, ready, 200)
	if ready.Header().Get("Content-Type") != "text/vtt; charset=utf-8" || ready.Header().Get("X-Content-Type-Options") != "nosniff" || ready.Body.String() != string(vtt) {
		t.Fatalf("ready VTT response = %q, nosniff %q, %q", ready.Header().Get("Content-Type"), ready.Header().Get("X-Content-Type-Options"), ready.Body.String())
	}
	maxVTT := append([]byte("WEBVTT\n"), make([]byte, (4<<20)-len("WEBVTT\n"))...)
	if err := os.WriteFile(derivedPath(t, fx, subtitleRow.ID), maxVTT, 0o600); err != nil {
		t.Fatal(err)
	}
	ready = callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles/embedded/0", nil)
	wantStatus(t, ready, 200)
	if ready.Body.Len() != 4<<20 {
		t.Fatalf("4 MiB VTT length = %d", ready.Body.Len())
	}
	tooLarge := append(maxVTT, 'x')
	if err := os.WriteFile(derivedPath(t, fx, subtitleRow.ID), tooLarge, 0o600); err != nil {
		t.Fatal(err)
	}
	ready = callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles/embedded/0", nil)
	wantStatus(t, ready, 422)

	failedNode := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/failed.mp4", "video")
	setNodeMIME(t, fx, failedNode.ID, "video/mp4")
	failedList := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+failedNode.ID+"/subtitles", nil)
	wantStatus(t, failedList, 200)
	var initialFailedBody struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}
	initialFailedBody = decode[struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, failedList)
	if initialFailedBody.Embedded.State != "pending" {
		t.Fatalf("initial failed-file state = %+v", initialFailedBody.Embedded)
	}
	failedRow := derivedRow(t, fx, "media_probe", pool.MediaConverter(), failedNode.ID)
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.FailDerived(context.Background(), fx.acc.ID, failedRow.ID, "probe failed", time.Now(), 1, time.Time{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	failedList = callSession(t, fx.s, fx.annSess, "GET", "/api/v1/nodes/"+failedNode.ID+"/subtitles", nil)
	wantStatus(t, failedList, 200)
	var failedBody struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}
	failedBody = decode[struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, failedList)
	if failedBody.Embedded.State != "failed" {
		t.Fatalf("failed listing state = %+v", failedBody.Embedded)
	}
	n, err := fx.s.store.Node(context.Background(), fx.acc.ID, fx.deep.ID)
	if err != nil {
		t.Fatal(err)
	}
	n.NoDownload = true
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error { return tx.UpdateNode(context.Background(), n) }); err != nil {
		t.Fatal(err)
	}
	listing = callSession(t, fx.s, fx.annSess, "GET", base+"/subtitles", nil)
	body = decode[struct {
		Embedded embeddedTracksJSON `json:"embedded"`
	}](t, listing)
	if body.Embedded.State != "off" || len(body.Embedded.Tracks) != 0 {
		t.Fatalf("no-download state = %+v", body.Embedded)
	}
}

func derivedRow(t *testing.T, fx *sharingFixture, kind, converter, nodeID string) *store.Derived {
	t.Helper()
	n, err := fx.s.store.Node(context.Background(), fx.acc.ID, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	row, err := fx.s.store.DerivedFor(context.Background(), fx.acc.ID, n.BlobID, kind, converter)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func completeMediaRow(t *testing.T, fx *sharingFixture, rowID, nodeID string, data []byte) {
	t.Helper()
	path := derivedPath(t, fx, rowID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	hash := sha256.Sum256(data)
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.CompleteDerived(context.Background(), fx.acc.ID, rowID, int64(len(data)), fmt.Sprintf("%x", hash), now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func derivedPath(t *testing.T, fx *sharingFixture, rowID string) string {
	t.Helper()
	path, err := fx.s.derivedPool.Cache().Files().Path(fx.acc.ID, rowID)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
