// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// runThumbnails runs the server's derived workers for the test, and stops them when it ends. The decoder runs as this
// test binary's thumb subcommand (TestMain).
func runThumbnails(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.derivedPool.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{uint8(x), uint8(y), 160, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// bombPNG claims 30000 by 30000 pixels with no pixel data: a valid header, far over the pixel cap.
func bombPNG() []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], 30000)
	binary.BigEndian.PutUint32(ihdr[4:], 30000)
	ihdr[8], ihdr[9] = 8, 6
	chunk := func(typ string, data []byte) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(data)))
		b.Write(n[:])
		b.WriteString(typ)
		b.Write(data)
		var c [4]byte
		binary.BigEndian.PutUint32(c[:], crc32.ChecksumIEEE(append([]byte(typ), data...)))
		b.Write(c[:])
	}
	chunk("IHDR", ihdr)
	chunk("IEND", nil)
	return b.Bytes()
}

// putImage writes a file of the given stored type, which the thumbnail route decides on.
func putImage(t *testing.T, s *Server, cred, fld, p, mimeType string, data []byte) nodeJSON {
	t.Helper()
	rec := rawCall(t, s, "POST", "/api/v1/folders/"+fld+"/files?"+q(p), cred, string(data),
		map[string]string{"Content-Type": mimeType})
	wantStatus(t, rec, 201)
	return decode[nodeJSON](t, rec)
}

func thumbPath(nodeID string, size int) string {
	if size == 0 {
		return "/api/v1/nodes/" + nodeID + "/thumbnail"
	}
	return fmt.Sprintf("/api/v1/nodes/%s/thumbnail?size=%d", nodeID, size)
}

// thumbAs asks for a thumbnail with a credential (a key or a session cookie).
func thumbAs(t *testing.T, s *Server, cred string, sess *testSession, nodeID string, size int) *httptest.ResponseRecorder {
	t.Helper()
	if sess != nil {
		return rawSession(t, s, *sess, "GET", thumbPath(nodeID, size), "", nil)
	}
	return rawCall(t, s, "GET", thumbPath(nodeID, size), cred, "", nil)
}

// waitThumb asks until the thumbnail is no longer being made, and returns that answer. A 202 is waited for; any other
// status is returned as it is. It fails the test when no answer comes in time.
func waitThumb(t *testing.T, s *Server, cred string, sess *testSession, nodeID string, size int) *httptest.ResponseRecorder {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		rec := thumbAs(t, s, cred, sess, nodeID, size)
		if rec.Code != http.StatusAccepted {
			return rec
		}
		if time.Now().After(deadline) {
			t.Fatalf("the thumbnail of %s is still pending after 60 seconds", nodeID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func imageSize(t *testing.T, body []byte) image.Point {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the thumbnail is not a JPEG: %v", err)
	}
	return image.Pt(img.Bounds().Dx(), img.Bounds().Dy())
}

func TestThumbnailIsMadeOnceAndServed(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	s.thumbWait = 0 // the pending answer is the subject here; the wait has its own tests
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 800, 600))

	// Before any request nothing is made, and the node says so.
	if rec := thumbAs(t, s, key, nil, pic.ID, 0); rec.Code != http.StatusAccepted || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("first request: %d %s, want 202 with Retry-After", rec.Code, rec.Body)
	}
	stat := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+pic.ID, key, nil))
	if stat.HasThumbnail == nil || *stat.HasThumbnail {
		t.Fatalf("has_thumbnail before the thumbnail is ready: %v", stat.HasThumbnail)
	}

	rec := waitThumb(t, s, key, nil, pic.ID, 0)
	wantStatus(t, rec, http.StatusOK)
	h := rec.Header()
	if h.Get("Content-Type") != "image/jpeg" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Security-Policy") != "sandbox; default-src 'none'" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("headers: %v", h)
	}
	etag := h.Get("ETag")
	if len(etag) != 66 || !strings.HasPrefix(etag, `"`) {
		t.Errorf("ETag %q is not a quoted SHA-256", etag)
	}
	if got := imageSize(t, rec.Body.Bytes()); got != image.Pt(256, 192) {
		t.Errorf("256 thumbnail is %v, want 256x192", got)
	}

	// A conditional request for the same version is a 304, and HEAD has no body.
	cond := rawCall(t, s, "GET", thumbPath(pic.ID, 0), key, "", map[string]string{"If-None-Match": etag})
	wantStatus(t, cond, http.StatusNotModified)
	head := rawCall(t, s, "HEAD", thumbPath(pic.ID, 0), key, "", nil)
	wantStatus(t, head, http.StatusOK)
	if head.Body.Len() != 0 {
		t.Errorf("HEAD carried %d bytes", head.Body.Len())
	}

	// The stat now says the thumbnail is ready, and a listing says so too.
	stat = decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+pic.ID, key, nil))
	if stat.HasThumbnail == nil || !*stat.HasThumbnail {
		t.Errorf("has_thumbnail after ready: %v", stat.HasThumbnail)
	}
	list := decode[listResponse[nodeJSON]](t, call(t, s, "GET", "/api/v1/folders/"+fld.ID+"/children", key, nil))
	if len(list.Items) != 1 || list.Items[0].HasThumbnail == nil || !*list.Items[0].HasThumbnail {
		t.Errorf("listing has_thumbnail: %+v", list.Items)
	}

	// Another size is made on its own.
	big := waitThumb(t, s, key, nil, pic.ID, 1024)
	wantStatus(t, big, http.StatusOK)
	// The source is 800 by 600, smaller than 1024, so it is not enlarged.
	if got := imageSize(t, big.Body.Bytes()); got != image.Pt(800, 600) {
		t.Errorf("1024 thumbnail is %v, want 800x600 (no enlargement)", got)
	}
	wantStatus(t, thumbAs(t, s, key, nil, pic.ID, 77), http.StatusBadRequest)
}

func TestExistingImageThumbnailConverterRowIsServed(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 32, 16))

	var jpegBytes bytes.Buffer
	if err := jpeg.Encode(&jpegBytes, image.NewNRGBA(image.Rect(0, 0, 8, 4)), nil); err != nil {
		t.Fatal(err)
	}
	node, err := s.store.Node(context.Background(), acc.ID, pic.ID)
	if err != nil {
		t.Fatal(err)
	}
	const previousConverter = "thumb-go-2+bcb6529e4c1c"
	rowID, now := id.New("drv"), time.Now()
	if err := s.store.Write(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.InsertDerivedPending(context.Background(), &store.Derived{ID: rowID, AccountID: acc.ID, BlobID: node.BlobID,
			Kind: "thumb_256", Converter: previousConverter, CreatedAt: now}); err != nil {
			return err
		}
		if _, err := tx.CompleteDerived(context.Background(), acc.ID, rowID, int64(jpegBytes.Len()), fmt.Sprintf("%x", sha256.Sum256(jpegBytes.Bytes())), now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path, err := s.derivedPool.Cache().Files().Path(acc.ID, rowID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, jpegBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := thumbAs(t, s, key, nil, pic.ID, 0)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), jpegBytes.Bytes()) {
		t.Fatalf("previous image thumbnail answered %d with %d bytes; it was not served from its existing row", rec.Code, rec.Body.Len())
	}
}

func TestThumbnailRefusals(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Mixed")
	dir := mkdirs(t, s, key, fld.ID, "/dir")
	note := putNode(t, s, key, fld.ID, "/note.txt", "text")
	svg := putImage(t, s, key, fld.ID, "/drawing.svg", "image/svg+xml",
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	corrupt := putImage(t, s, key, fld.ID, "/broken.png", "image/png", []byte("\x89PNG\r\n\x1a\nnot a png"))
	bomb := putImage(t, s, key, fld.ID, "/bomb.png", "image/png", bombPNG())
	pic := putImage(t, s, key, fld.ID, "/pic.jpg", "image/jpeg", pngBytes(t, 40, 40))

	// Things that are not images get no thumbnail, and no work is queued for them.
	for name, id := range map[string]string{"folder": dir.ID, "text": note.ID, "svg": svg.ID} {
		if rec := thumbAs(t, s, key, nil, id, 0); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, rec.Code)
		}
	}
	// A shortcut to a picture has no thumbnail of its own.
	sc := decode[nodeJSON](t, call(t, s, "POST", "/api/v1/nodes/"+dir.ID+"/shortcuts", key, map[string]any{"target": pic.ID}))
	if rec := thumbAs(t, s, key, nil, sc.ID, 0); rec.Code != http.StatusNotFound {
		t.Errorf("shortcut: %d, want 404", rec.Code)
	}
	// Sources that cannot be decoded fail once and answer 404 from then on.
	for name, id := range map[string]string{"corrupt": corrupt.ID, "bomb": bomb.ID} {
		if rec := waitThumb(t, s, key, nil, id, 0); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", name, rec.Code, rec.Body)
		}
		if rec := thumbAs(t, s, key, nil, id, 0); rec.Code != http.StatusNotFound {
			t.Errorf("%s again: %d, want 404 without a retry", name, rec.Code)
		}
	}
	// A small JPEG declared as image/jpeg is decoded by its bytes, so it is thumbnailed.
	wantStatus(t, waitThumb(t, s, key, nil, pic.ID, 0), http.StatusOK)
}

// ensureVideoSandboxProbed makes sure the sandbox probe the next server will read from its cache did not time out
// on a loaded host: a missing or timed-out entry is replaced by one run with a long timeout. It writes no package variable.
func ensureVideoSandboxProbed(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := config.Defaults().Derived
	ffmpeg, ffprobe := resolveVideoBinary(d.FFmpeg, "ffmpeg"), resolveVideoBinary(d.FFprobe, "ffprobe")
	if ffmpeg == "" || ffprobe == "" || videoBinariesSafe(ffmpeg, ffprobe) != nil {
		return // newDerivedPool does not probe in these cases
	}
	ensureVideoSandboxProbedWith(t, exe, ffmpeg, ffprobe, int64(d.VideoMemoryBytes), int64(d.VideoCPUSeconds), time.Minute)
}

func ensureVideoSandboxProbedWith(t *testing.T, exe, ffmpeg, ffprobe string, memory, cpu int64, timeout time.Duration) {
	t.Helper()
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", exe, ffmpeg, ffprobe, memory, cpu)
	if cached, ok := videoSandboxProbeCache.Load(key); ok {
		if cached.(videoSandboxProbeResult).expires.IsZero() {
			return
		}
		videoSandboxProbeCache.CompareAndDelete(key, cached)
	}
	netns, available, detail, timedOut := runVideoSandboxProbe(exe, ffmpeg, ffprobe, memory, cpu, timeout)
	if timedOut {
		t.Fatalf("video sandbox probe timed out even after %v: %s", timeout, detail)
	}
	videoSandboxProbeCache.LoadOrStore(key, videoSandboxProbeResult{netns: netns, available: available, detail: detail})
}

func logVideoProbe(t *testing.T, s *Server) {
	t.Helper()
	t.Logf("video pool: available=%t unavailable_reason=%q now=%v",
		s.derivedPool.VideoAvailable(), s.derivedPool.VideoUnavailableReason(), time.Now())
	exe, err := os.Executable()
	if err != nil {
		t.Logf("cannot look up the sandbox probe executable: %v", err)
		return
	}
	// Match newDerivedPool and the cache key in probeVideoSandbox without running another probe.
	d := s.cfg.Derived
	ffmpeg := resolveVideoBinary(d.FFmpeg, "ffmpeg")
	ffprobe := resolveVideoBinary(d.FFprobe, "ffprobe")
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", exe, ffmpeg, ffprobe, int64(d.VideoMemoryBytes), int64(d.VideoCPUSeconds))
	if c, ok := videoCapabilityCache.Load(ffmpeg + "\x00" + ffprobe); ok {
		r := c.(videoCapabilityResult)
		t.Logf("video capability cache: version=%q available=%t detail=%q expires=%v", r.version, r.available, r.detail, r.expires)
	} else {
		t.Log("video capability cache: no capability cache entry")
	}
	cached, ok := videoSandboxProbeCache.Load(key)
	if !ok {
		t.Log("video sandbox probe: no cache entry")
		return
	}
	probe := cached.(videoSandboxProbeResult)
	t.Logf("video sandbox probe: netns=%t available=%t detail=%q cached_timeout=%t expires=%v",
		probe.netns, probe.available, probe.detail, !probe.expires.IsZero(), probe.expires)
}

// stubVideoInspection swaps the inspection and clock seams and returns the cache key it uses.
func stubVideoInspection(t *testing.T, name string, inspect func() (bool, string)) (key string, calls *atomic.Int32, clock *atomic.Int64) {
	t.Helper()
	ffmpeg, ffprobe := "/fake/"+name+"/ffmpeg", "/fake/"+name+"/ffprobe"
	key = ffmpeg + "\x00" + ffprobe
	calls, clock = new(atomic.Int32), new(atomic.Int64)
	clock.Store(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	oldInspect, oldNow := inspectVideo, videoCapabilityNow
	inspectVideo = func(string, string) (string, bool, bool, string) {
		calls.Add(1)
		ok, detail := inspect()
		return "stub", false, ok, detail
	}
	videoCapabilityNow = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	videoCapabilityCache.Delete(key)
	t.Cleanup(func() {
		inspectVideo, videoCapabilityNow = oldInspect, oldNow
		videoCapabilityCache.Delete(key)
	})
	return key, calls, clock
}

func TestVideoCapabilitiesFailureIsRetriedAfterTheTTL(t *testing.T) {
	var ok atomic.Bool
	_, calls, clock := stubVideoInspection(t, "retry", func() (bool, string) { return ok.Load(), "stub detail" })
	ffmpeg, ffprobe := "/fake/retry/ffmpeg", "/fake/retry/ffprobe"
	if _, _, available, _ := videoCapabilities(ffmpeg, ffprobe); available {
		t.Fatal("first inspection failed but videoCapabilities reports available")
	}
	clock.Add(int64(videoCapabilityRetry - time.Second))
	if _, _, available, _ := videoCapabilities(ffmpeg, ffprobe); available || calls.Load() != 1 {
		t.Fatalf("inside the retry window: available=%t calls=%d, want unavailable and 1 call", available, calls.Load())
	}
	ok.Store(true)
	clock.Add(int64(2 * time.Second))
	if _, _, available, _ := videoCapabilities(ffmpeg, ffprobe); !available || calls.Load() != 2 {
		t.Fatalf("after the retry window: available=%t calls=%d, want available and 2 calls", available, calls.Load())
	}
	clock.Add(int64(24 * time.Hour))
	for i := 0; i < 5; i++ {
		if _, _, available, _ := videoCapabilities(ffmpeg, ffprobe); !available {
			t.Fatal("a successful inspection stopped being available")
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2: a success is cached for good", calls.Load())
	}
}

func TestVideoCapabilitiesSuccessIsInspectedOnce(t *testing.T) {
	_, calls, clock := stubVideoInspection(t, "once", func() (bool, string) { return true, "stub detail" })
	for i := 0; i < 10; i++ {
		clock.Add(int64(time.Hour))
		if _, _, available, _ := videoCapabilities("/fake/once/ffmpeg", "/fake/once/ffprobe"); !available {
			t.Fatal("want available")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestVideoCapabilitiesConcurrentCalls(t *testing.T) {
	_, calls, clock := stubVideoInspection(t, "concurrent", func() (bool, string) { return false, "stub detail" })
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%5 == 0 {
				clock.Add(int64(videoCapabilityRetry + time.Second))
			}
			videoCapabilities("/fake/concurrent/ffmpeg", "/fake/concurrent/ffprobe")
		}(i)
	}
	wg.Wait()
	if calls.Load() < 1 {
		t.Fatal("the inspection never ran")
	}
}

func TestVideoThumbnailOffAndMissingFFmpegDoNotQueue(t *testing.T) {
	parallelUnlessRace(t)
	// The off case leaves derived.ffmpeg and derived.ffprobe unset, so the server finds them itself, as in production.
	offUnavailable, offReason := thumb.LandlockABI() == 0, map[bool]string{true: "no_landlock", false: ""}[thumb.LandlockABI() == 0]
	ffmpeg, ffprobe := resolveVideoBinary("", "ffmpeg"), resolveVideoBinary("", "ffprobe")
	switch {
	// A host with no usable ffmpeg: the isolated off check runs where a root-owned ffmpeg exists (CI and the test host).
	case ffmpeg == "" || ffprobe == "":
		offUnavailable, offReason = true, "ffmpeg_missing"
	case videoBinariesSafe(ffmpeg, ffprobe) != nil:
		offUnavailable, offReason = true, map[bool]string{true: "the server runs as root", false: "probe_failed"}[os.Geteuid() == 0]
	}
	for _, tc := range []struct {
		name        string
		off         bool
		ffmpeg      string
		unavailable bool
		reason      string
	}{
		{"off", true, "", offUnavailable, offReason},
		{"missing ffmpeg", false, "/not/a/real/ffmpeg", true, "ffmpeg_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ensureVideoSandboxProbed(t)
			s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Derived.VideoThumbnails = !tc.off; c.Derived.FFmpeg = tc.ffmpeg })
			admin := adminKey(t, s)
			acc, key := newAccount(t, s, admin, "Acme")
			fld := newFolder(t, s, key, acc.ID, "Media")
			video := putImage(t, s, key, fld.ID, "/clip.mp4", "video/mp4", []byte("not a video"))
			if rec := thumbAs(t, s, key, nil, video.ID, 0); rec.Code != http.StatusNotFound {
				t.Fatalf("video thumbnail: %d, want 404", rec.Code)
			}
			stat := decode[nodeJSON](t, call(t, s, "GET", "/api/v1/nodes/"+video.ID, key, nil))
			if stat.HasThumbnail != nil {
				t.Errorf("video has_thumbnail = %v while disabled or unavailable, want absent", *stat.HasThumbnail)
			}
			if n, err := s.store.DerivedCount(context.Background(), store.DerivedPending); err != nil || n != 0 {
				t.Fatalf("pending rows = %d, err %v; want none", n, err)
			}
			got := getSettings(t, s, admin).get(t, "derived.video_thumbnails")
			if got.Unavailable != tc.unavailable || got.UnavailableReason != tc.reason {
				logVideoProbe(t, s)
			}
			if got.Unavailable != tc.unavailable {
				t.Errorf("unavailable = %t, want %t", got.Unavailable, tc.unavailable)
			}
			if got.UnavailableReason != tc.reason {
				t.Errorf("unavailable_reason = %q, want %q", got.UnavailableReason, tc.reason)
			}
		})
	}
}

func TestVideoThumbnailUnavailableReasons(t *testing.T) {
	parallelUnlessRace(t)
	for _, tc := range []struct {
		name, ffmpeg, ffprobe, want string
		abi                         int
		available                   bool
	}{
		{"missing binary", "", "/usr/bin/ffprobe", "ffmpeg_missing", 6, false},
		{"no landlock", "/usr/bin/ffmpeg", "/usr/bin/ffprobe", "no_landlock", 0, false},
		{"sandbox probe", "/usr/bin/ffmpeg", "/usr/bin/ffprobe", "probe_failed", 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := videoUnavailableReason(tc.ffmpeg, tc.ffprobe, tc.abi, tc.available); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVideoSandboxProbeFallbackContract(t *testing.T) {
	parallelUnlessRace(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "probe.sh")
	script := "#!/bin/sh\ncase \"$*\" in *-netns=true*) echo namespace-refused >&2; exit " + fmt.Sprint(thumb.ExitNoNamespace) + ";; *) echo available >&2; exit 0;; esac\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	netns, available, detail, timedOut := runVideoSandboxProbe(exe, "/ffmpeg", "/ffprobe", 1<<30, 30, 10*time.Second)
	if netns || !available || timedOut || !strings.Contains(detail, "namespace-refused") || !strings.Contains(detail, "netns=false: available") {
		t.Fatalf("probe result = netns %t available %t timeout %t detail %q", netns, available, timedOut, detail)
	}
	if len(detail) > 300 {
		t.Fatalf("probe detail is %d bytes, want at most 300", len(detail))
	}
}

// It changes the package's probe timeout and cache TTL, so it does not run in parallel.
func TestVideoSandboxProbeTimeoutCacheExpiresAfterOneMinute(t *testing.T) {
	oldTimeout, oldTTL := videoSandboxProbeTimeout, videoSandboxProbeCacheTTL
	// Long enough for the fake probe to write its marker on a loaded machine.
	videoSandboxProbeTimeout, videoSandboxProbeCacheTTL = 2*time.Second, time.Minute
	t.Cleanup(func() {
		videoSandboxProbeTimeout, videoSandboxProbeCacheTTL = oldTimeout, oldTTL
	})
	dir := t.TempDir()
	marker := filepath.Join(dir, "calls")
	exe := filepath.Join(dir, "probe.sh")
	// exec makes the sleep the probe process itself, so the timeout's kill leaves no child behind.
	script := fmt.Sprintf("#!/bin/sh\nprintf x >> %q\nexec sleep 30\n", marker)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("%s\x00/ffmpeg\x00/ffprobe\x00%d\x00%d", exe, 1<<30, 30)
	videoSandboxProbeCache.Delete(key)
	defer videoSandboxProbeCache.Delete(key)
	for i := 0; i < 2; i++ {
		_, available, detail := probeVideoSandbox(exe, "/ffmpeg", "/ffprobe", 1<<30, 30)
		if available || !strings.Contains(detail, "timeout") {
			t.Fatalf("timeout probe %d = available %t detail %q", i, available, detail)
		}
	}
	calls, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("timeout probe ran %d times before its one-minute cache expired", len(calls))
	}
}

// It sets the package's probe timeout, so it does not run in parallel.
func TestEnsureVideoSandboxProbedReplacesATimeoutEntry(t *testing.T) {
	oldTimeout := videoSandboxProbeTimeout
	videoSandboxProbeTimeout = 2 * time.Second
	t.Cleanup(func() { videoSandboxProbeTimeout = oldTimeout })
	dir := t.TempDir()
	fast := filepath.Join(dir, "fast")
	exe := filepath.Join(dir, "probe.sh")
	// exec makes the sleep the probe process itself, so the timeout's kill leaves no child behind.
	script := fmt.Sprintf("#!/bin/sh\n[ -e %q ] && exit 0\nexec sleep 30\n", fast)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("%s\x00/ffmpeg\x00/ffprobe\x00%d\x00%d", exe, 1<<30, 30)
	videoSandboxProbeCache.Delete(key)
	t.Cleanup(func() { videoSandboxProbeCache.Delete(key) })
	if _, available, detail := probeVideoSandbox(exe, "/ffmpeg", "/ffprobe", 1<<30, 30); available || !strings.Contains(detail, "timeout") {
		t.Fatalf("slow probe = available %t detail %q, want a timeout", available, detail)
	}
	if err := os.WriteFile(fast, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ensureVideoSandboxProbedWith(t, exe, "/ffmpeg", "/ffprobe", 1<<30, 30, 30*time.Second)
	cached, ok := videoSandboxProbeCache.Load(key)
	if !ok {
		t.Fatal("no cache entry after the helper")
	}
	if got := cached.(videoSandboxProbeResult); !got.available || !got.expires.IsZero() {
		t.Fatalf("entry = %+v, want a kept success", got)
	}
	// A real result, even an unavailable one, is never replaced and no probe runs.
	ran := filepath.Join(dir, "ran")
	exe2 := filepath.Join(dir, "probe2.sh")
	if err := os.WriteFile(exe2, []byte(fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 0\n", ran)), 0o700); err != nil {
		t.Fatal(err)
	}
	key2 := fmt.Sprintf("%s\x00/ffmpeg\x00/ffprobe\x00%d\x00%d", exe2, 1<<30, 30)
	want := videoSandboxProbeResult{detail: "netns=false: refused"}
	videoSandboxProbeCache.Store(key2, want)
	t.Cleanup(func() { videoSandboxProbeCache.Delete(key2) })
	ensureVideoSandboxProbedWith(t, exe2, "/ffmpeg", "/ffprobe", 1<<30, 30, 30*time.Second)
	if got, _ := videoSandboxProbeCache.Load(key2); got != want {
		t.Fatalf("entry = %+v, want it unchanged %+v", got, want)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the helper ran a probe although a real result was cached")
	}
}

func TestBrokenVideoThumbnailFailsAsNotFound(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("SKIP: ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("SKIP: ffprobe is not installed")
	}
	t.Parallel()
	ensureVideoSandboxProbed(t)
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Media")
	video := putImage(t, s, key, fld.ID, "/broken.mp4", "video/mp4", []byte("not a video"))
	if rec := thumbAs(t, s, key, nil, video.ID, 0); rec.Code != http.StatusAccepted {
		logVideoProbe(t, s)
		t.Fatalf("first broken video request answered %d, want queued 202: %s", rec.Code, rec.Body.String())
	}
	if rec := waitThumb(t, s, key, nil, video.ID, 0); rec.Code != http.StatusNotFound {
		t.Fatalf("failed video thumbnail answered %d, want 404: %s", rec.Code, rec.Body.String())
	}
	node, err := s.store.Node(context.Background(), acc.ID, video.ID)
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.store.DerivedFor(context.Background(), acc.ID, node.BlobID, "thumb_256", s.derivedPool.VideoConverter())
	if err != nil || row.State != store.DerivedFailed {
		t.Fatalf("broken video row = %+v, err %v; want failed", row, err)
	}
}

func TestThumbnailFollowsAccessAndTheFile(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	runThumbnails(t, fx.s)
	s := fx.s
	pic := putImage(t, s, fx.key, fx.fld.ID, "/pic.png", "image/png", pngBytes(t, 300, 200))
	other := newFolder(t, s, fx.key, fx.acc.ID, "Elsewhere")
	ann := fx.annSess

	// Ann has no role on the picture: it is not found, as for a file that does not exist.
	if rec := thumbAs(t, s, "", &ann, pic.ID, 0); rec.Code != http.StatusNotFound {
		t.Fatalf("a user with no role: %d, want 404", rec.Code)
	}
	// With a viewer role she reads it, and viewing is not refused by the no-download rule.
	fx.setPerm(t, pic.ID, fx.ann.ID, "viewer")
	wantStatus(t, call(t, s, "PATCH", "/api/v1/nodes/"+pic.ID, fx.key, map[string]any{"no_download": true}), 200)
	wantStatus(t, waitThumb(t, s, "", &ann, pic.ID, 0), http.StatusOK)

	// The thumbnail is of the file, so a move keeps it: the same answer, with no new work.
	moved := call(t, s, "POST", "/api/v1/nodes/"+pic.ID+"/move", fx.key, map[string]any{"folder": other.ID})
	wantStatus(t, moved, http.StatusOK)
	wantStatus(t, thumbAs(t, s, "", &ann, pic.ID, 0), http.StatusOK)

	// Revoked access stops the thumbnail at once, on the next call.
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+pic.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	if rec := thumbAs(t, s, "", &ann, pic.ID, 0); rec.Code != http.StatusNotFound {
		t.Errorf("after revoking: %d, want 404", rec.Code)
	}

	// A trashed picture is not found, and comes back when restored.
	wantStatus(t, call(t, s, "DELETE", "/api/v1/nodes/"+pic.ID, fx.key, nil), 204)
	if rec := thumbAs(t, s, fx.key, nil, pic.ID, 0); rec.Code != http.StatusNotFound {
		t.Errorf("a trashed picture: %d, want 404", rec.Code)
	}

	// Another account holds no path to the picture.
	admin := fx.admin
	_, otherKey := newAccount(t, s, admin, "Other")
	if rec := thumbAs(t, s, otherKey, nil, pic.ID, 0); rec.Code != http.StatusNotFound {
		t.Errorf("another account: %d, want 404", rec.Code)
	}
}

func TestThumbnailIsSharedByCopiesAndRenewedByNewVersions(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/first.png", "image/png", pngBytes(t, 120, 90))
	first := waitThumb(t, s, key, nil, pic.ID, 0)
	wantStatus(t, first, http.StatusOK)

	// A copy shares the blob, so its thumbnail is ready at once: no second decode is queued.
	cp := decode[nodeJSON](t, call(t, s, "POST", "/api/v1/nodes/"+pic.ID+"/copy", key,
		map[string]any{"on_conflict": "rename"}))
	wantStatus(t, thumbAs(t, s, key, nil, cp.ID, 0), http.StatusOK)

	// A new version of the file is a new blob, so its thumbnail is made again, and differs.
	rec := rawCall(t, s, "PUT", "/api/v1/nodes/"+pic.ID+"/content", key, string(pngBytes(t, 200, 100)),
		map[string]string{"Content-Type": "image/png", "If-Match": pic.ETag})
	wantStatus(t, rec, http.StatusOK)
	renewed := waitThumb(t, s, key, nil, pic.ID, 0)
	wantStatus(t, renewed, http.StatusOK)
	if renewed.Header().Get("ETag") == first.Header().Get("ETag") {
		t.Errorf("a new version kept the old thumbnail")
	}
	// The new source is 200 by 100: smaller than 256, so it is not enlarged.
	if got := imageSize(t, renewed.Body.Bytes()); got != image.Pt(200, 100) {
		t.Errorf("new version thumbnail %v, want 200x100", got)
	}
}

func TestThumbnailOnTheContentOriginIsASignedLink(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) {
		c.ContentURL = "https://files.example.test"
	})
	runThumbnails(t, s)
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	fld := newFolder(t, s, key, acc.ID, "Pictures")
	pic := putImage(t, s, key, fld.ID, "/pic.png", "image/png", pngBytes(t, 64, 48))

	// With content_url set, the main origin does not serve the bytes: a ready thumbnail is a redirect to a link.
	var loc string
	deadline := time.Now().Add(60 * time.Second)
	for loc == "" {
		rec := thumbAs(t, s, key, nil, pic.ID, 0)
		switch rec.Code {
		case http.StatusSeeOther:
			loc = rec.Header().Get("Location")
		case http.StatusAccepted:
			if time.Now().After(deadline) {
				t.Fatal("the thumbnail never became ready")
			}
			time.Sleep(20 * time.Millisecond)
		default:
			t.Fatalf("on the main origin: %d %s", rec.Code, rec.Body)
		}
	}
	if !strings.HasPrefix(loc, "https://files.example.test/api/v1/links/") {
		t.Fatalf("Location %q is not a signed link on the content origin", loc)
	}
	// The link serves the image on the content origin, cross-origin.
	got := rawCall(t, s, "GET", loc, "", "", nil)
	wantStatus(t, got, http.StatusOK)
	if got.Header().Get("Content-Type") != "image/jpeg" || got.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Errorf("link answer headers: %v", got.Header())
	}
	imageSize(t, got.Body.Bytes())
	// A link is not a way to ask for a thumbnail of another node: a tampered token is not found.
	tampered := strings.Replace(loc, "/api/v1/links/", "/api/v1/links/x", 1)
	wantStatus(t, rawCall(t, s, "GET", tampered, "", "", nil), http.StatusNotFound)
	// The API refuses to sign a thumbnail disposition itself.
	bad := call(t, s, "POST", "/api/v1/nodes/"+pic.ID+"/links", key, map[string]any{"disposition": "thumb_256"})
	wantStatus(t, bad, http.StatusBadRequest)
}

// Video wanted but unavailable is logged at error, so a slow probe at start that turns video off is not missed. A
// missing ffmpeg gives that state without a probe; with video off by choice the same line stays at info.
func TestVideoUnavailableLogLevel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wanted bool
		level  slog.Level
	}{{"wanted", true, slog.LevelError}, {"off by choice", false, slog.LevelInfo}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.DataDir = t.TempDir()
			cfg.Derived.FFmpeg = filepath.Join(t.TempDir(), "no-ffmpeg")
			cfg.Derived.VideoThumbnails = tc.wanted
			var buf bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&buf, nil))
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if _, err = newDerivedPool(cfg, exe, func() uint64 { return 0 }, nil, nil, log); err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				var rec struct{ Level, Msg string }
				if json.Unmarshal([]byte(line), &rec) == nil && strings.HasPrefix(rec.Msg, "video thumbnails: unavailable") {
					if rec.Level != tc.level.String() {
						t.Fatalf("level = %s, want %s: %s", rec.Level, tc.level, rec.Msg)
					}
					return
				}
			}
			t.Fatalf("no \"video thumbnails: unavailable\" line in %s", buf.String())
		})
	}
}
