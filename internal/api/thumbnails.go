// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Thumbnails (design section 14, slice s1; decision 33). A thumbnail is a derived file of a blob, made on
// request, never on upload, and cached by blob, so a new version of a file gets new thumbnails.
//
// The route reads the file's access the way the content route does, on every call (nodeAccess). A share-link
// visitor gets link_route, as the route carries no link flag (the proposal, section 3). A thumbnail is viewing,
// not a download, so the no-download rule does not refuse it (decision 20; proposal question 9).
//
// On the content origin (content_url set), the main origin does not show inline content, so the thumbnail is
// fetched there through a signed link: the route answers 303 to it (proposal question 6). The link carries
// the disposition thumb_<size>, which only the server signs.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// thumbDispPrefix starts the disposition of a thumbnail's signed link: thumb_<size>.
const thumbDispPrefix = "thumb_"

// thumbBatch is how many nodes one has_thumbnail query names at most.
const thumbBatch = 500

// noLandlockNotice starts the warning the server logs at start on a kernel without Landlock.
const noLandlockNotice = "thumbnail decoder: this kernel has no Landlock"

// newDerivedPool builds the pool that makes derived files. Its files live under derived.dir, or
// data_dir/derived. The server's own binary runs the decoder subcommand. minFree gives storage.min_free at each write,
// from the settings.
func newDerivedPool(cfg *config.Config, exe string, minFree func() uint64, st *store.Store, blobs blob.Store, log *slog.Logger) (*derived.Pool, error) {
	files, err := derived.NewFiles(cfg.DerivedDir())
	if err != nil {
		return nil, err
	}
	// The child applies its sandbox. The video capability line reports each layer in one place.
	d := cfg.Derived
	ffmpeg := resolveVideoBinary(d.FFmpeg, "ffmpeg")
	ffprobe := resolveVideoBinary(d.FFprobe, "ffprobe")
	version, hevc, available, details := "", false, false, ""
	netns, probeOK, probeDetails := false, false, "not attempted"
	safetyErr := videoBinariesSafe(ffmpeg, ffprobe)
	switch {
	case ffmpeg == "" || ffprobe == "":
		version, hevc, available, details = videoCapabilities(ffmpeg, ffprobe)
		probeDetails = "unavailable (codec binary missing)"
	case safetyErr != nil:
		details = "video binary safety check failed: " + safetyErr.Error()
		probeDetails = "unavailable (unsafe binary)"
	default:
		version, hevc, available, details = videoCapabilities(ffmpeg, ffprobe)
		netns, probeOK, probeDetails = probeVideoSandbox(exe, ffmpeg, ffprobe, int64(d.VideoMemoryBytes), int64(d.VideoCPUSeconds))
	}
	if !probeOK || thumb.LandlockABI() == 0 {
		available = false
	}
	if thumb.LandlockABI() == 0 {
		log.Warn(noLandlockNotice + "; IMAGE child has no file or network fence and runs with no_new_privs and its limits")
	}
	details += "; network namespace " + probeDetails
	if probeOK {
		details += "; syscall filter: truncate, ftruncate, open truncation, sockets and io_uring denied"
	} else {
		details += "; syscall filter: required for video (sandbox probe unavailable)"
	}
	reason := videoUnavailableReason(ffmpeg, ffprobe, thumb.LandlockABI(), available)
	if ffmpeg != "" && ffprobe != "" && safetyErr != nil {
		if os.Geteuid() == 0 {
			reason = "the server runs as root"
		} else {
			reason = "probe_failed"
		}
	}
	if d.VideoThumbnails && available {
		log.Info("video thumbnails: on; " + details)
	} else {
		state := "off"
		if !available {
			state = "unavailable"
		}
		if reason != "" {
			details += "; unavailable reason " + reason
		}
		// Wanted but unavailable (a slow probe at start can cause it) is an error: video stays off for the whole run.
		if d.VideoThumbnails && !available {
			log.Error("video thumbnails: " + state + "; " + details)
		} else {
			log.Info("video thumbnails: " + state + "; " + details)
		}
	}
	cache := derived.NewCache(st, files, int64(d.MaxBytes), log)
	return derived.NewPool(derived.Options{Store: st, Blobs: blobs, Cache: cache, Exe: exe,
		Workers: d.Workers, Queue: d.Queue, Timeout: d.Timeout.D(), CPUSeconds: int64(d.CPUSeconds),
		MemoryBytes: int64(d.MemoryBytes), MaxPixels: d.MaxPixels, MaxSourceBytes: int64(d.MaxSourceBytes),
		AudioMaxSourceBytes: int64(d.AudioMaxSourceBytes),
		VideoMaxSourceBytes: int64(d.VideoMaxSourceBytes), VideoMemoryBytes: int64(d.VideoMemoryBytes), VideoCPUSeconds: int64(d.VideoCPUSeconds),
		FFmpeg: ffmpeg, FFprobe: ffprobe, FFmpegVersion: version, FFmpegAvailable: available, HEVC: hevc, VideoNetNS: netns, VideoUnavailableReason: reason,
		MaxOutputBytes: 16 << 20, MinFreeNow: minFree, Log: log}), nil
}

func videoUnavailableReason(ffmpeg, ffprobe string, abi int, available bool) string {
	switch {
	case ffmpeg == "" || ffprobe == "":
		return "ffmpeg_missing"
	case abi == 0:
		return "no_landlock"
	case !available:
		return "probe_failed"
	default:
		return ""
	}
}

func resolveVideoBinary(configured, name string) string {
	if configured != "" {
		if resolved, err := filepath.EvalSymlinks(configured); err == nil {
			return resolved
		}
		return ""
	}
	if path, err := exec.LookPath(name); err == nil {
		abs, _ := filepath.Abs(path)
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			return resolved
		}
		return abs
	}
	path := filepath.Join("/usr/local/bin", name)
	if _, err := os.Stat(path); err == nil {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return path
	}
	return ""
}

type videoCapabilityResult struct {
	version         string
	hevc, available bool
	detail          string
	expires         time.Time
}

var videoCapabilityCache sync.Map

// Test seams: the inspection, the clock and how long a failed inspection is kept.
var (
	inspectVideo         = inspectVideoCapabilities
	videoCapabilityNow   = time.Now
	videoCapabilityRetry = time.Minute
)

func videoCapabilities(ffmpeg, ffprobe string) (version string, hevc, available bool, detail string) {
	key := ffmpeg + "\x00" + ffprobe
	if cached, ok := videoCapabilityCache.Load(key); ok {
		got := cached.(videoCapabilityResult)
		if got.expires.IsZero() || videoCapabilityNow().Before(got.expires) {
			return got.version, got.hevc, got.available, got.detail
		}
		videoCapabilityCache.CompareAndDelete(key, cached)
	}
	version, hevc, available, detail = inspectVideo(ffmpeg, ffprobe)
	got := videoCapabilityResult{version: version, hevc: hevc, available: available, detail: detail}
	// A success is kept for the life of the process; a failure only for a minute, so one slow exec does not disable
	// video for later servers in this process. The server itself checks once, at start.
	if !available {
		got.expires = videoCapabilityNow().Add(videoCapabilityRetry)
	}
	if cached, loaded := videoCapabilityCache.LoadOrStore(key, got); loaded {
		got = cached.(videoCapabilityResult)
	}
	return got.version, got.hevc, got.available, got.detail
}

func inspectVideoCapabilities(ffmpeg, ffprobe string) (version string, hevc, available bool, detail string) {
	if ffmpeg == "" || ffprobe == "" {
		return "", false, false, "ffmpeg was not found on this server; hevc unavailable; " + unavailableVideoLayers()
	}
	run := func(bin string, args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = []string{}
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	v := run(ffmpeg, "-version")
	if v == "" {
		return "", false, false, "ffmpeg could not be run; hevc unavailable; " + unavailableVideoLayers()
	}
	version = strings.SplitN(strings.TrimSpace(v), "\n", 2)[0]
	filters, protocols, decoders := run(ffmpeg, "-filters"), run(ffmpeg, "-protocols"), run(ffmpeg, "-decoders")
	probeProtocols := run(ffprobe, "-protocols")
	for _, line := range strings.Split(decoders, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[1] == "hevc" {
			hevc = true
			break
		}
	}
	ready := strings.Contains(filters, "thumbnail") && strings.Contains(filters, "scale") && strings.Contains(protocols, " fd") && strings.Contains(probeProtocols, " fd")
	abi := thumb.LandlockABI()
	tcp := "off"
	if abi >= 4 {
		tcp = "on"
	}
	fileSandbox := fmt.Sprintf("Landlock ABI %d", abi)
	if abi == 0 {
		fileSandbox = "unavailable (Landlock ABI 0)"
	}
	detail = fmt.Sprintf("ffmpeg %s at %s; hevc %s; file sandbox: %s; network: protocol whitelist fd,pipe, Landlock TCP deny %s; fd protocol %s; thumbnail and scale filters %s", version, ffmpeg, yesNo(hevc), fileSandbox, tcp, yesNo(strings.Contains(protocols, " fd") && strings.Contains(probeProtocols, " fd")), yesNo(strings.Contains(filters, "thumbnail") && strings.Contains(filters, "scale")))
	if !ready {
		return version, hevc, false, detail
	}
	return version, hevc, true, detail
}

func unavailableVideoLayers() string {
	abi := thumb.LandlockABI()
	tcp := "off"
	fileSandbox := fmt.Sprintf("Landlock ABI %d", abi)
	if abi == 0 {
		fileSandbox = "unavailable (Landlock ABI 0)"
	}
	if abi >= 4 {
		tcp = "on"
	}
	return fmt.Sprintf("file sandbox: %s; network: protocol whitelist fd,pipe, Landlock TCP deny %s; fd protocol unavailable; thumbnail and scale filters unavailable", fileSandbox, tcp)
}

type videoSandboxProbeResult struct {
	netns, available bool
	detail           string
	expires          time.Time
}

var videoSandboxProbeCache sync.Map
var videoSandboxProbeTimeout = 10 * time.Second
var videoSandboxProbeCacheTTL = time.Minute

func probeVideoSandbox(exe, ffmpeg, ffprobe string, memory, cpu int64) (bool, bool, string) {
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", exe, ffmpeg, ffprobe, memory, cpu)
	if cached, ok := videoSandboxProbeCache.Load(key); ok {
		got := cached.(videoSandboxProbeResult)
		if got.expires.IsZero() || time.Now().Before(got.expires) {
			return got.netns, got.available, got.detail
		}
		videoSandboxProbeCache.Delete(key)
	}
	netns, available, detail, timedOut := runVideoSandboxProbe(exe, ffmpeg, ffprobe, memory, cpu, videoSandboxProbeTimeout)
	got := videoSandboxProbeResult{netns: netns, available: available, detail: detail}
	if timedOut {
		got.expires = time.Now().Add(videoSandboxProbeCacheTTL)
	}
	if cached, loaded := videoSandboxProbeCache.LoadOrStore(key, got); loaded {
		got = cached.(videoSandboxProbeResult)
	}
	return got.netns, got.available, got.detail
}

func runVideoSandboxProbe(exe, ffmpeg, ffprobe string, memory, cpu int64, probeTimeout time.Duration) (bool, bool, string, bool) {
	run := func(ns bool) (success, noNamespace, timeout bool, reason string) {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		args := []string{"thumb", "-mode=video-probe", "-size=256", "-max-pixels=50000000", "-memory=" + strconv.FormatInt(memory, 10), "-cpu=" + strconv.FormatInt(cpu, 10), "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe, "-netns=" + strconv.FormatBool(ns)}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Env, cmd.Dir = []string{}, "/"
		cmd.SysProcAttr = derived.JobChildAttr()
		cmd.WaitDelay = 5 * time.Second
		cmd.Cancel = func() error { return derived.KillJobProcessGroup(cmd) }
		cmd.Stdout = io.Discard
		stderr := &boundedProbeOutput{max: 64 << 10}
		cmd.Stderr = stderr
		err := cmd.Run()
		if cmd.Process != nil {
			_ = derived.KillJobProcessGroup(cmd)
			derived.ReapJobProcessGroup(cmd.Process.Pid)
		}
		if err == nil {
			return true, false, false, "available"
		}
		message := strings.TrimSpace(stderr.String())
		if ctx.Err() != nil {
			return false, false, true, "timeout: " + message
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code := ee.ExitCode()
			return false, code == thumb.ExitNoNamespace, false, fmt.Sprintf("exit %d: %s", code, message)
		}
		return false, false, false, err.Error() + ": " + message
	}

	firstOK, noNamespace, timedOut, firstReason := run(true)
	if firstOK {
		return true, true, "netns=true: available", false
	}
	firstReason = "netns=true: " + firstReason
	if timedOut || !noNamespace {
		return false, false, capProbeDetail(firstReason), timedOut
	}
	secondOK, _, secondTimeout, secondReason := run(false)
	secondReason = "netns=false: " + secondReason
	if secondOK {
		return false, true, capProbeDetail(firstReason + "; " + secondReason), false
	}
	return false, false, capProbeDetail(firstReason + "; " + secondReason), secondTimeout
}

type boundedProbeOutput struct {
	b   strings.Builder
	max int
}

func (b *boundedProbeOutput) Write(p []byte) (int, error) {
	room := max(0, b.max-b.b.Len())
	if room > 0 {
		_, _ = b.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *boundedProbeOutput) String() string { return strings.Join(strings.Fields(b.b.String()), " ") }

func capProbeDetail(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func yesNo(v bool) string {
	if v {
		return "available"
	}
	return "unavailable"
}

// smallestThumb is the smallest configured thumbnail size: the default a request takes, and the one has_thumbnail
// refers to.
func (s *Server) smallestThumb() int {
	m := s.cfg.Derived.ThumbSizes[0]
	for _, v := range s.cfg.Derived.ThumbSizes[1:] {
		m = min(m, v)
	}
	return m
}

// thumbnailSize reads the size query: one of the configured sizes, the smallest when absent.
func (s *Server) thumbnailSize(r *http.Request) (int, error) {
	q := r.URL.Query().Get("size")
	if q == "" {
		return s.smallestThumb(), nil
	}
	if n, err := strconv.Atoi(q); err == nil {
		for _, v := range s.cfg.Derived.ThumbSizes {
			if v == n {
				return n, nil
			}
		}
	}
	sizes := make([]string, len(s.cfg.Derived.ThumbSizes))
	for i, v := range s.cfg.Derived.ThumbSizes {
		sizes[i] = strconv.Itoa(v)
	}
	return 0, apierr.Newf(apierr.InvalidRequest, "size must be one of %s", strings.Join(sizes, ", "))
}

// handleGetThumbnail answers a thumbnail of an image file the caller may read: 200 with the image when it is
// ready, 202 while it is being made, 404 when there is none to make, and 429 when the queue or the caller's
// budget is full.
func (s *Server) handleGetThumbnail(w http.ResponseWriter, r *http.Request) error {
	if !thumb.Supported {
		return apierr.New(apierr.Unavailable, "thumbnails need the Linux server: its decoder limits are enforced there only")
	}
	n, _, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	video := thumb.VideoType(n.MimeType)
	if video && (!s.settings().Derived.VideoThumbnails || !s.derivedPool.VideoAvailable() || (isHEIC(n.MimeType) && !s.derivedPool.HEVC())) {
		return notFound("thumbnail")
	}
	// A folder, a shortcut and a file of another type have no thumbnail.
	if n.Kind != store.KindFile || (!video && !thumb.Eligible(n.MimeType)) {
		return notFound("thumbnail")
	}
	size, err := s.thumbnailSize(r)
	if err != nil {
		return err
	}
	// An audio file's cover is read at its head and tail, so its limit is the audio one, not the image's (decision 56).
	limit := int64(s.cfg.Derived.MaxSourceBytes)
	if video {
		limit = int64(s.cfg.Derived.VideoMaxSourceBytes)
	} else if thumb.AudioType(n.MimeType) {
		limit = int64(s.cfg.Derived.AudioMaxSourceBytes)
	}
	if n.Size > limit {
		return apierr.Newf(apierr.TooLarge, "a file of more than %d bytes has no thumbnail", limit).
			With("limit_bytes", limit)
	}
	// A HEAD request reads and never starts work: it answers what a GET would find, and queues nothing.
	if r.Method == http.MethodHead {
		var ans derived.Answer
		if video {
			ans, err = s.derivedPool.PeekVideo(r.Context(), n.AccountID, n.BlobID, size)
		} else {
			ans, err = s.derivedPool.Peek(r.Context(), n.AccountID, n.BlobID, size)
		}
		if err != nil {
			return err
		}
		switch ans.State {
		case store.DerivedReady:
			return s.serveThumbnail(w, r, n, ans.Row)
		case store.DerivedPending:
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusAccepted)
			return nil
		}
		return notFound("thumbnail")
	}
	p := principalOf(r)
	key := string(p.Kind) + ":" + p.ID
	request := s.derivedPool.Request
	if video {
		request = s.derivedPool.RequestVideo
	}
	ans, err := request(r.Context(), n.AccountID, n.BlobID, size,
		func() error { return s.rateLimit("thumb.enqueue", key) })
	if err == nil && ans.State == store.DerivedPending && !video {
		// A new image thumbnail usually ends within a moment: hold the answer for it, so the first view needs no second
		// request. A video frame takes seconds, and held requests would queue ready tiles behind it.
		ans, err = s.waitThumbnail(r.Context(), n, size, ans)
	}
	switch {
	case errors.Is(err, derived.ErrBusy):
		w.Header().Set("Retry-After", "5")
		return apierr.New(apierr.RateLimited, "the thumbnails are busy; ask again shortly")
	case errors.Is(err, derived.ErrNoBlob):
		return notFound("thumbnail")
	case err != nil:
		return err
	}
	switch ans.State {
	case store.DerivedReady:
		return s.serveThumbnail(w, r, n, ans.Row)
	case store.DerivedFailed:
		return notFound("thumbnail")
	}
	w.Header().Set("Retry-After", thumbRetryAfter(video))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "pending"})
	return nil
}

// thumbWaitMax is how long a GET for a new image thumbnail waits for the job before it answers 202, and
// thumbWaitStep how often it looks.
const (
	thumbWaitMax  = 1500 * time.Millisecond
	thumbWaitStep = 100 * time.Millisecond
)

// thumbRetryAfter is the Retry-After of a pending answer: a video frame takes seconds, an image that outlasted the wait
// is nearly done.
func thumbRetryAfter(video bool) string {
	if video {
		return "2"
	}
	return "1"
}

// waitThumbnail re-reads a pending image thumbnail every thumbWaitStep for up to the server's wait, and returns the
// answer once it is no longer pending. It stops at once when the request ends. It holds no store transaction: each
// read is a Peek.
func (s *Server) waitThumbnail(ctx context.Context, n *store.Node, size int, ans derived.Answer) (derived.Answer, error) {
	wait := s.thumbWait
	if wait <= 0 {
		return ans, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	tick := time.NewTicker(thumbWaitStep)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ans, nil
		case <-timer.C:
			return ans, nil
		case <-tick.C:
		}
		got, err := s.derivedPool.Peek(ctx, n.AccountID, n.BlobID, size)
		if err != nil {
			if ctx.Err() != nil {
				return ans, nil
			}
			return got, err
		}
		if got.State == store.DerivedReady || got.State == store.DerivedFailed {
			return got, nil
		}
		// A row cleared meanwhile (State zero) reads as still pending: the next request starts it again.
	}
}

// versionedThumb reports whether the request names the node's own checksum as v: only then is the picture the one
// that checksum names, and safe to keep in the browser for a day.
func versionedThumb(r *http.Request, n *store.Node) bool {
	v := r.URL.Query().Get("v")
	return v != "" && n.SHA256 != "" && v == n.SHA256
}

const (
	thumbCacheRevalidate = "private, no-cache"
	thumbCacheVersioned  = "private, max-age=86400, immutable"
)

// serveThumbnail answers a ready thumbnail: the image itself, or on a content origin, a redirect to a signed link.
func (s *Server) serveThumbnail(w http.ResponseWriter, r *http.Request, n *store.Node, d *store.Derived) error {
	if s.cfg.ContentURL != "" {
		// The link lives no longer than the caller's credential (signedLinkLife, decision 74).
		life, err := signedLinkLife(r)
		if err != nil {
			return err
		}
		c, err := nodeLinkClaims(r, n, d.Kind, time.Now().Add(min(s.settings().Links.DefaultTTL.D(), life)))
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("Location", s.cfg.ContentURL+linkPrefix+s.links.sign(c, n.ContentTag))
		w.WriteHeader(http.StatusSeeOther)
		return nil
	}
	cache := thumbCacheRevalidate
	if versionedThumb(r, n) {
		cache = thumbCacheVersioned
	}
	return s.writeThumbnail(w, r, n.AccountID, d, corpSameOrigin, cache)
}

// writeThumbnail sends the file of a ready thumbnail with the headers every content response carries. The type is
// the server's: a JPEG, whatever the source was. The ETag is the file's SHA-256, so an unchanged thumbnail is a 304.
func (s *Server) writeThumbnail(w http.ResponseWriter, r *http.Request, accountID string, d *store.Derived, corp, cache string) error {
	f, err := s.derivedPool.Open(accountID, d.ID)
	if err != nil {
		// The row says ready and the file is not there. Request clears such a row and makes the file again.
		return notFound("thumbnail")
	}
	defer f.Close()
	h := w.Header()
	h.Set("Cache-Control", cache)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", contentCSP)
	h.Set("Cross-Origin-Resource-Policy", corp)
	h.Set("Content-Type", "image/jpeg")
	h.Set("ETag", `"`+d.SHA256+`"`)
	http.ServeContent(w, r, "thumbnail.jpg", time.Time{}, f)
	s.derivedPool.Cache().Use(accountID, d.ID)
	return nil
}

// serveThumbLink answers a signed thumbnail link on the content origin. The link was checked when it was signed and
// is checked again here (handleGetLink), so only the file is looked up.
func (s *Server) serveThumbLink(w http.ResponseWriter, r *http.Request, n *store.Node, kind string) error {
	converter := s.derivedPool.Converter()
	if thumb.VideoType(n.MimeType) {
		converter = s.derivedPool.VideoConverter()
	}
	d, err := s.derivedPool.Cache().Lookup(r.Context(), n.AccountID, n.BlobID, kind, converter)
	if err != nil {
		return err
	}
	if d == nil || d.State != store.DerivedReady {
		return linkNotFound()
	}
	return s.writeThumbnail(w, r, n.AccountID, d, corpCrossOrigin, thumbCacheRevalidate)
}

// validLinkDisposition is validDisposition with the thumbnail kinds and the zip kind added. Only the server signs a
// thumb_ or zip link, and handleCreateLink still accepts only validDisposition.
func validLinkDisposition(d string) bool {
	if validDisposition(d) || d == dispZip {
		return true
	}
	if rest, ok := strings.CutPrefix(d, previewDispPrefix); ok {
		return rest == "pdf" || rest == "png"
	}
	rest, ok := strings.CutPrefix(d, thumbDispPrefix)
	return ok && len(rest) > 0 && len(rest) <= 4 && allDigits(rest)
}

// withThumbnails sets has_thumbnail on the image files among items: true when a thumbnail of the smallest size is ready.
// An outsider gets none (decision 24 for a link's visitor, decision 188 for an external reader: an outsider sees no more
// than the item's own content), and other kinds get none. It is one query per batch of nodes, so a listing page costs one read.
func (s *Server) withThumbnails(ctx context.Context, p *auth.Principal, accountID string, items ...*nodeJSON) error {
	if p == nil || p.Outsider() {
		return nil
	}
	var ids, videoIDs []string
	var among, videoAmong []*nodeJSON
	for _, it := range items {
		video := thumb.VideoType(it.MimeType)
		if it.Kind == store.KindFile && (thumb.Eligible(it.MimeType) || (video && s.settings().Derived.VideoThumbnails && s.derivedPool.VideoAvailable() && (!isHEIC(it.MimeType) || s.derivedPool.HEVC()))) {
			no := false
			it.HasThumbnail = &no
			if video {
				videoIDs = append(videoIDs, it.ID)
				videoAmong = append(videoAmong, it)
			} else {
				ids = append(ids, it.ID)
				among = append(among, it)
			}
		}
	}
	// The tags of the audio files in the same items come from the same listing read (decision 56).
	if err := s.withTags(ctx, p, accountID, items...); err != nil {
		return err
	}
	kind := derived.Kind(s.smallestThumb())
	for start := 0; start < len(ids); start += thumbBatch {
		end := min(start+thumbBatch, len(ids))
		ready, err := s.store.DerivedThumbs(ctx, accountID, ids[start:end], kind, s.derivedPool.Converter())
		if err != nil {
			return err
		}
		for _, it := range among[start:end] {
			if ready[it.ID] {
				yes := true
				it.HasThumbnail = &yes
			}
		}
	}
	for start := 0; start < len(videoIDs); start += thumbBatch {
		end := min(start+thumbBatch, len(videoIDs))
		ready, err := s.store.DerivedThumbs(ctx, accountID, videoIDs[start:end], kind, s.derivedPool.VideoConverter())
		if err != nil {
			return err
		}
		for _, it := range videoAmong[start:end] {
			if ready[it.ID] {
				yes := true
				it.HasThumbnail = &yes
			}
		}
	}
	return nil
}

func isHEIC(mimeType string) bool {
	return strings.EqualFold(strings.TrimSpace(strings.Split(mimeType, ";")[0]), "image/heic") || strings.EqualFold(strings.TrimSpace(strings.Split(mimeType, ";")[0]), "image/heif")
}
