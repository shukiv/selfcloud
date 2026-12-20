// SPDX-License-Identifier: AGPL-3.0-or-later

package thumb

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/shukiv/selfcloud/internal/audio"
)

// Exit codes of the child. The parent reads them: a decode refusal is recorded as a failure of the
// source, and a child that could not set its limits is a server fault, recorded as nothing, so the
// request can be made again once the fault is gone.
const (
	ExitOK          = 0
	ExitUsage       = 64 // a flag is missing or malformed
	ExitCorrupt     = 65 // the image or the audio file cannot be decoded, or does not match its header
	ExitTooLarge    = 66 // the input or the image is over a cap
	ExitUnsupported = 67 // the input is not JPEG, PNG or GIF (an image), or not an audio format (a tags read)
	ExitNoPicture   = 68 // an audio file with no cover the server can show
	ExitLimits      = 70 // the limits could not be set: nothing was read
	ExitInternal    = 71 // any other failure
	ExitCodecStart  = 72 // a codec could not be started or its loader failed
	ExitNoNamespace = 73 // the requested user/network namespace clone was refused
)

// Generated with: /usr/bin/ffmpeg -v error -f lavfi -i color=c=black:s=32x32:r=24 -frames:v 24 -c:v mpeg4 -q:v 31 -movflags +faststart -y internal/thumb/testdata/video-probe.mp4
//
//go:embed testdata/video-probe.mp4
var videoProbeSample []byte

// The child's modes. An image mode makes a thumbnail: of an image file, or of the cover picture of an audio file. The tags
// mode reads an audio file's title, artist, album and duration, and writes them as JSON (decision 56).
const (
	ModeImage = "image"
	ModeTags  = "tags"
	ModeVideo = "video"
)

// Limits are the caps a child sets on itself before it reads anything.
type Limits struct {
	Size      int   // the longer edge of the thumbnail, in pixels (image mode)
	MaxPixels int64 // the pixel cap Header applies
	MaxInput  int64 // the most input bytes an image is read to (image mode); an audio file is read in windows, not whole
	// MemoryBytes is how much address space the decoder may map beyond what the runtime holds when
	// the child starts (see applyLimits). It bounds the decoder's own allocations.
	MemoryBytes int64
	// CPUSeconds is the CPU time the child may use. At the soft limit the kernel sends SIGXCPU; the
	// hard limit, one second later, is SIGKILL, which the Go runtime cannot catch.
	CPUSeconds int64
}

// Child is the child process: `selfcloud thumb [flags]`. In image mode it reads one image, or the cover of one audio file,
// from stdin and writes a JPEG thumbnail to stdout. In tags mode it reads one audio file and writes its tags as JSON. It sets
// its own limits before it reads anything, and returns an exit code. It reads no configuration and no file other than stdin,
// and writes nothing to stderr but errors.
func Child(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	selfPath, selfErr := os.Executable()
	if selfErr == nil {
		selfPath, selfErr = filepath.EvalSymlinks(selfPath)
	}
	fs := flag.NewFlagSet("thumb", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var lim Limits
	var mode string
	var ffmpeg, ffprobe string
	var trampoline string
	var netns bool
	var streamIndex int
	var streamIndexes string
	var maxVideoOutput int64 = 32 << 20
	fs.StringVar(&mode, "mode", ModeImage, "image (a thumbnail) or tags (an audio file's tags as JSON)")
	fs.IntVar(&lim.Size, "size", 0, "longer edge in pixels")
	fs.Int64Var(&lim.MaxPixels, "max-pixels", 0, "pixel cap")
	fs.Int64Var(&lim.MaxInput, "max-input", 0, "input cap in bytes")
	fs.Int64Var(&lim.MemoryBytes, "memory", 0, "address-space headroom in bytes")
	fs.Int64Var(&lim.CPUSeconds, "cpu", 0, "CPU seconds")
	fs.StringVar(&ffmpeg, "ffmpeg", "", "ffmpeg executable")
	fs.StringVar(&ffprobe, "ffprobe", "", "ffprobe executable")
	fs.StringVar(&trampoline, "trampoline", "", "internal trampoline executable")
	fs.BoolVar(&netns, "netns", false, "run codec subprocesses in user and network namespaces")
	fs.IntVar(&streamIndex, "stream", -1, "subtitle stream index")
	fs.StringVar(&streamIndexes, "streams", "", "comma-separated subtitle stream indices")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	probeOnly := mode == "video-probe"
	mediaProbe := mode == "media-probe"
	mediaSubtitle := mode == "media-subtitle"
	mediaSubtitles := mode == "media-subtitles"
	if probeOnly || mediaProbe || mediaSubtitle || mediaSubtitles {
		lim.Size = 1
		mode = ModeVideo
	}
	if err := lim.validate(mode); err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsage
	}
	if mode == ModeVideo && trampoline == "" {
		if selfErr != nil {
			fmt.Fprintln(stderr, "thumb: executable:", selfErr)
			return ExitLimits
		}
		trampoline = selfPath
	}
	// The first act: no limit, no decode. Then the child gives up its privileges (harden).
	if err := hardenMode(lim, mode, netns, ffmpeg, ffprobe, trampoline); err != nil {
		fmt.Fprintln(stderr, "thumb: limits:", err)
		return ExitLimits
	}
	if mediaSubtitles {
		if err := lowerMediaPriority(); err != nil {
			fmt.Fprintln(stderr, "thumb: media priority:", err)
			return ExitLimits
		}
	}
	// The Go runtime's soft target is a GC hint, not a cap; it keeps a long decode from holding
	// garbage it could free.
	debug.SetMemoryLimit(lim.MemoryBytes * 3 / 4)

	if mode == ModeTags {
		return childTags(stdin, lim, stdout, stderr)
	}
	if mode == ModeVideo {
		if mediaSubtitles {
			return childMediaSubtitles(stdin, lim, ffmpeg, streamIndexes, netns, trampoline, stdout, stderr)
		}
		if mediaSubtitle {
			return childMediaSubtitle(stdin, lim, ffmpeg, streamIndex, netns, trampoline, stdout, stderr)
		}
		if mediaProbe {
			return childMediaProbe(stdin, lim, ffprobe, netns, trampoline, stdout, stderr)
		}
		if probeOnly {
			return childVideoProbe(lim, ffmpeg, ffprobe, netns, trampoline, stderr)
		}
		return childVideo(stdin, lim, ffmpeg, ffprobe, maxVideoOutput, netns, trampoline, stdout, stderr)
	}
	return childImage(stdin, lim, stdout, stderr)
}

// childVideo asks ffprobe for duration, then lets ffmpeg decode one representative frame. Its PNG is
// bounded before it enters the existing image decoder and JPEG encoder.
func childVideo(stdin io.Reader, lim Limits, ffmpeg, ffprobe string, maxOutput int64, netns bool, trampoline string, stdout, stderr io.Writer) int {
	rs, ok := seekable(stdin)
	if !ok || !filepath.IsAbs(ffmpeg) || !filepath.IsAbs(ffprobe) {
		return ExitLimits
	}
	duration := ""
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ExitInternal
	}
	probe := exec.Command(ffprobe, "-v", "error", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecWhitelist, "-threads", "1", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", "-i", "fd:")
	probe.Stdin = stdin
	var probeOut, probeErr cappedBuffer
	probeOut.max, probeErr.max = 4096, 64<<10
	probe.Stdout, probe.Stderr = &probeOut, &probeErr
	probe.SysProcAttr = videoChildAttr(netns)
	if err := runVideoCommand(probe, lim.MemoryBytes, trampoline); err == nil {
		duration = strings.TrimSpace(string(probeOut.b))
	} else {
		if isCodecStartError(err) {
			return ExitCodecStart
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			fmt.Fprintln(stderr, "thumb: ffprobe:", err)
			if netns && isNamespaceStartError(err) {
				return ExitNoNamespace
			}
			return ExitLimits
		}
		if ee.ExitCode() == 126 || ee.ExitCode() == 127 {
			return ExitCodecStart
		}
		if len(probeErr.b) > 0 {
			_, _ = stderr.Write(probeErr.b)
		}
		return ExitCorrupt
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ExitInternal
	}
	seek := videoSeekTime(duration)
	args := videoFFmpegArgs(lim.Size, seek)
	cmd := exec.Command(ffmpeg, args...)
	cmd.Stdin, cmd.SysProcAttr = stdin, videoChildAttr(netns)
	var png, ffErr cappedBuffer
	png.max, png.stopOnOverflow, ffErr.max = int(maxOutput), true, 64<<10
	cmd.Stdout, cmd.Stderr = &png, &ffErr
	err := runVideoCommand(cmd, lim.MemoryBytes, trampoline)
	if png.overflow {
		return ExitTooLarge
	}
	if err != nil {
		if isCodecStartError(err) {
			return ExitCodecStart
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			fmt.Fprintln(stderr, "thumb: ffmpeg:", err)
			if netns && isNamespaceStartError(err) {
				return ExitNoNamespace
			}
			return ExitLimits
		}
		if ee.ExitCode() == 126 || ee.ExitCode() == 127 {
			return ExitCodecStart
		}
		if len(ffErr.b) > 0 {
			_, _ = stderr.Write(ffErr.b)
		}
		return ExitCorrupt
	}
	out, err := Make(png.b, lim.Size, lim.MaxPixels)
	if err != nil {
		return exitFor(err)
	}
	if _, err := io.Copy(stdout, bytes.NewReader(out)); err != nil {
		return ExitInternal
	}
	return ExitOK
}

func videoSeekTime(duration string) float64 {
	d, err := strconv.ParseFloat(strings.TrimSpace(duration), 64)
	if err != nil || d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return 0
	}
	return min(d*0.1, 30)
}

const videoFormats = "mov,matroska,avi,mpegts,mpeg,flv,ogg,asf,webp_pipe"
const videoCodecs = "h264,hevc,mpeg4,msmpeg4v1,msmpeg4v2,msmpeg4,mpeg1video,mpeg2video,vp8,vp9,theora,wmv1,wmv2,wmv3,vc1,mjpeg,webp"

// AAC is admitted only so containers with an audio stream can be probed. The frame rule maps only video and disables audio.
const videoCodecWhitelist = videoCodecs + ",aac"
const mediaTextCodecWhitelist = videoCodecWhitelist + ",subrip,srt,ass,ssa,webvtt,mov_text,text"
const mediaProbeCodecWhitelist = mediaTextCodecWhitelist + ",hdmv_pgs_subtitle,dvd_subtitle,dvb_subtitle"

func childMediaProbe(stdin io.Reader, lim Limits, ffprobe string, netns bool, trampoline string, stdout, stderr io.Writer) int {
	rs, ok := seekable(stdin)
	if !ok || !filepath.IsAbs(ffprobe) {
		return ExitLimits
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ExitInternal
	}
	cmd := exec.Command(ffprobe, "-v", "error", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats,
		"-codec_whitelist", mediaProbeCodecWhitelist, "-threads", "1", "-show_streams", "-show_chapters", "-of", "json", "-i", "fd:")
	cmd.Stdin, cmd.SysProcAttr = stdin, videoChildAttr(netns)
	var output, cmdErr cappedBuffer
	output.max, output.stopOnOverflow, cmdErr.max = maxMediaProbeBytes, true, 64<<10
	cmd.Stdout, cmd.Stderr = &output, &cmdErr
	if err := runVideoCommand(cmd, lim.MemoryBytes, trampoline); err != nil {
		if output.overflow {
			return ExitTooLarge
		}
		if isCodecStartError(err) {
			return ExitCodecStart
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if len(cmdErr.b) > 0 {
				_, _ = stderr.Write(cmdErr.b)
			}
			return ExitCorrupt
		}
		fmt.Fprintln(stderr, "thumb: ffprobe:", err)
		return ExitLimits
	}
	if output.overflow {
		return ExitTooLarge
	}
	_, err := stdout.Write(output.b)
	if err != nil {
		return ExitInternal
	}
	return ExitOK
}

func childMediaSubtitle(stdin io.Reader, lim Limits, ffmpeg string, index int, netns bool, trampoline string, stdout, stderr io.Writer) int {
	rs, ok := seekable(stdin)
	if !ok || !filepath.IsAbs(ffmpeg) || index < 0 || index >= 64 {
		return ExitLimits
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ExitInternal
	}
	args := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats,
		"-codec_whitelist", mediaTextCodecWhitelist, "-threads", "1", "-i", "fd:", "-map", fmt.Sprintf("0:s:%d", index),
		"-c:s", "webvtt", "-f", "webvtt", "pipe:1"}
	cmd := exec.Command(ffmpeg, args...)
	cmd.Stdin, cmd.SysProcAttr = stdin, videoChildAttr(netns)
	var cmdErr cappedBuffer
	cmdErr.max = 64 << 10
	cmd.Stdout, cmd.Stderr = stdout, &cmdErr
	if err := runVideoCommand(cmd, lim.MemoryBytes, trampoline); err != nil {
		if isCodecStartError(err) {
			return ExitCodecStart
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ExitCorrupt
		}
		fmt.Fprintln(stderr, "thumb: ffmpeg:", err)
		return ExitLimits
	}
	return ExitOK
}

func childMediaSubtitles(stdin io.Reader, lim Limits, ffmpeg, indices string, netns bool, trampoline string, stdout, stderr io.Writer) int {
	rs, ok := seekable(stdin)
	if !ok || !filepath.IsAbs(ffmpeg) || indices == "" {
		return ExitLimits
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ExitInternal
	}
	// This pass reads the source, so it must admit picture streams even though it maps only text tracks.
	args := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats,
		"-codec_whitelist", mediaProbeCodecWhitelist, "-threads", "1", "-i", "fd:"}
	for _, raw := range strings.Split(indices, ",") {
		index, err := strconv.Atoi(raw)
		if err != nil || index < 0 || index >= 64 {
			return ExitUsage
		}
		args = append(args, "-map", fmt.Sprintf("0:s:%d", index))
	}
	args = append(args, "-c:s", "webvtt", "-f", "matroska", "pipe:1")
	cmd := exec.Command(ffmpeg, args...)
	cmd.Stdin, cmd.SysProcAttr = stdin, videoChildAttr(netns)
	var cmdErr cappedBuffer
	cmdErr.max = 64 << 10
	cmd.Stdout, cmd.Stderr = stdout, &cmdErr
	if err := runVideoCommand(cmd, lim.MemoryBytes, trampoline); err != nil {
		if isCodecStartError(err) {
			return ExitCodecStart
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if len(cmdErr.b) > 0 {
				_, _ = stderr.Write(cmdErr.b)
			}
			return ExitCorrupt
		}
		fmt.Fprintln(stderr, "thumb: ffmpeg:", err)
		return ExitLimits
	}
	return ExitOK
}

func videoFFmpegArgs(size int, seek float64) []string {
	filter := fmt.Sprintf("thumbnail=n=24,scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease", size, size)
	return []string{"-v", "error", "-nostdin", "-protocol_whitelist", "fd,pipe", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecWhitelist, "-threads", "1", "-ss", strconv.FormatFloat(seek, 'f', 3, 64), "-i", "fd:", "-map", "0:V:0", "-an", "-sn", "-dn", "-frames:v", "1", "-vf", filter, "-f", "image2pipe", "-vcodec", "png", "pipe:1"}
}

func childVideoProbe(lim Limits, ffmpeg, ffprobe string, netns bool, trampoline string, stderr io.Writer) int {
	for _, binary := range []string{ffmpeg, ffprobe} {
		cmd := exec.Command(binary, "-hide_banner", "-version")
		cmd.Env = []string{}
		// Inheriting fd 0 avoids os/exec opening /dev/null after Landlock denies path opens.
		cmd.Stdin = os.Stdin
		cmd.SysProcAttr = videoChildAttr(netns)
		var cmdErr cappedBuffer
		cmdErr.max = 64 << 10
		cmd.Stdout, cmd.Stderr = io.Discard, &cmdErr
		if err := runVideoCommand(cmd, lim.MemoryBytes, trampoline); err != nil {
			if isCodecStartError(err) {
				return ExitCodecStart
			}
			detail := strings.Join(strings.Fields(string(cmdErr.b)), " ")
			if len(detail) > 300 {
				detail = detail[:300]
			}
			if detail != "" {
				fmt.Fprintln(stderr, "unavailable:", err, detail)
			} else {
				fmt.Fprintln(stderr, "unavailable:", err)
			}
			if netns && isNamespaceStartError(err) {
				return ExitNoNamespace
			}
			return ExitLimits
		}
	}
	var thumbnail cappedBuffer
	thumbnail.max = 32 << 20
	var decodeErr cappedBuffer
	decodeErr.max = 64 << 10
	code := childVideo(bytes.NewReader(videoProbeSample), lim, ffmpeg, ffprobe, 32<<20, netns, trampoline, &thumbnail, &decodeErr)
	if code != ExitOK {
		detail := strings.Join(strings.Fields(string(decodeErr.b)), " ")
		if len(detail) > 300 {
			detail = detail[:300]
		}
		if detail != "" {
			fmt.Fprintf(stderr, "unavailable: embedded sample decode exit %d %s\n", code, detail)
		} else {
			fmt.Fprintf(stderr, "unavailable: embedded sample decode exit %d\n", code)
		}
		return code
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(thumbnail.b))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		fmt.Fprintln(stderr, "unavailable: embedded sample did not produce a valid JPEG thumbnail")
		return ExitCorrupt
	}
	fmt.Fprintln(stderr, "available")
	return ExitOK
}

type cappedBuffer struct {
	b              []byte
	max            int
	overflow       bool
	stopOnOverflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := max(0, b.max-len(b.b))
	if len(p) > room {
		b.overflow = true
	}
	if room > 0 {
		b.b = append(b.b, p[:min(len(p), room)]...)
	}
	if b.stopOnOverflow && b.overflow {
		return min(len(p), room), io.ErrShortWrite
	}
	return len(p), nil
}

// childImage makes the thumbnail. An input that starts like an audio file is read as one, and its cover is thumbnailed; any
// other input is read whole, up to MaxInput, and decoded as an image.
func childImage(stdin io.Reader, lim Limits, stdout, stderr io.Writer) int {
	if rs, ok := seekable(stdin); ok {
		head := make([]byte, 12)
		n, _ := io.ReadFull(rs, head)
		if _, err := rs.Seek(0, io.SeekStart); err != nil {
			return ExitInternal
		}
		if audio.Sniff(head[:n]) {
			return childAudioCover(rs, lim, stdout, stderr)
		}
	}
	src, code := readInput(stdin, lim.MaxInput, stderr)
	if code != ExitOK {
		return code
	}
	out, err := Make(src, lim.Size, lim.MaxPixels)
	if err != nil {
		return exitFor(err)
	}
	if _, err := io.Copy(stdout, bytes.NewReader(out)); err != nil {
		fmt.Fprintln(stderr, "thumb: write:", err)
		return ExitInternal
	}
	return ExitOK
}

// childAudioCover thumbnails the cover of an audio file. The picture is decoded by Make, which accepts only JPEG, PNG and
// GIF: any other picture, or none, is ExitNoPicture.
func childAudioCover(rs io.ReadSeeker, lim Limits, stdout, stderr io.Writer) int {
	res, err := audio.Read(rs, true)
	if err != nil {
		return audioExit(err)
	}
	if res.Picture == nil {
		return ExitNoPicture
	}
	out, err := Make(res.Picture, lim.Size, lim.MaxPixels)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return ExitTooLarge
		}
		return ExitNoPicture
	}
	if _, err := io.Copy(stdout, bytes.NewReader(out)); err != nil {
		fmt.Fprintln(stderr, "thumb: write:", err)
		return ExitInternal
	}
	return ExitOK
}

// TagsOutputMax caps the JSON of a tags read: the parent refuses a longer output. It holds lyrics of audio.MaxLyrics
// bytes with room for the escapes of real lyrics; lyrics whose JSON would not fit are left out.
const TagsOutputMax = 48 << 10

// tagsJSON is the output of a tags read. Empty values are left out; the parent stores what is there.
type tagsJSON struct {
	Title       string   `json:"title,omitempty"`
	Artist      string   `json:"artist,omitempty"`
	Album       string   `json:"album,omitempty"`
	DurationMS  int64    `json:"duration_ms,omitempty"`
	AlbumArtist string   `json:"album_artist,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	Track       int      `json:"track,omitempty"`
	TrackTotal  int      `json:"track_total,omitempty"`
	Disc        int      `json:"disc,omitempty"`
	DiscTotal   int      `json:"disc_total,omitempty"`
	Year        int      `json:"year,omitempty"`
	Lyrics      string   `json:"lyrics,omitempty"`
	HasPicture  bool     `json:"has_picture,omitempty"`
}

// childTags reads an audio file's tags and writes them as one JSON object.
func childTags(stdin io.Reader, lim Limits, stdout, stderr io.Writer) int {
	rs, code := inputSeeker(stdin, lim.MaxInput, stderr)
	if code != ExitOK {
		return code
	}
	res, err := audio.Read(rs, true)
	if err != nil {
		return audioExit(err)
	}
	t := tagsJSON{Title: res.Tags.Title, Artist: res.Tags.Artist, Album: res.Tags.Album,
		DurationMS: res.Tags.DurationMS, AlbumArtist: res.Tags.AlbumArtist, Genres: res.Tags.Genres,
		Track: res.Tags.Track, TrackTotal: res.Tags.TrackTotal, Disc: res.Tags.Disc, DiscTotal: res.Tags.DiscTotal,
		Year: res.Tags.Year, Lyrics: res.Tags.Lyrics, HasPicture: len(res.Picture) > 0}
	out, err := json.Marshal(t)
	if err == nil && len(out) > TagsOutputMax {
		// JSON escapes can make lyrics of MaxLyrics bytes up to six times longer. The other values always fit, so the
		// read keeps them and gives up the lyrics rather than fail whole.
		t.Lyrics = ""
		out, err = json.Marshal(t)
	}
	if err != nil {
		return ExitInternal
	}
	if _, err := stdout.Write(out); err != nil {
		fmt.Fprintln(stderr, "thumb: write:", err)
		return ExitInternal
	}
	return ExitOK
}

// audioExit maps an audio reader's error to an exit code.
func audioExit(err error) int {
	switch {
	case errors.Is(err, audio.ErrUnsupported):
		return ExitUnsupported
	case errors.Is(err, audio.ErrTooLarge):
		return ExitTooLarge
	case errors.Is(err, audio.ErrCorrupt):
		return ExitCorrupt
	}
	return ExitInternal
}

// seekable reports whether stdin can seek. The parent passes the file itself, which can.
func seekable(stdin io.Reader) (io.ReadSeeker, bool) {
	rs, ok := stdin.(io.ReadSeeker)
	if !ok {
		return nil, false
	}
	if _, err := rs.Seek(0, io.SeekCurrent); err != nil {
		return nil, false
	}
	return rs, true
}

// inputSeeker gives a seekable input: stdin itself when it can seek, and otherwise its bytes, read up to max.
func inputSeeker(stdin io.Reader, max int64, stderr io.Writer) (io.ReadSeeker, int) {
	if rs, ok := seekable(stdin); ok {
		return rs, ExitOK
	}
	src, code := readInput(stdin, max, stderr)
	if code != ExitOK {
		return nil, code
	}
	return bytes.NewReader(src), ExitOK
}

// readInput reads stdin whole, up to max bytes. More than max is ExitTooLarge, and a read that fails is ExitInternal.
func readInput(stdin io.Reader, max int64, stderr io.Writer) ([]byte, int) {
	src, err := io.ReadAll(io.LimitReader(stdin, max+1))
	if err != nil {
		fmt.Fprintln(stderr, "thumb: read:", err)
		return nil, ExitInternal
	}
	if int64(len(src)) > max {
		return nil, ExitTooLarge
	}
	return src, ExitOK
}

// harden applies the child's limits and then takes away its privileges. Landlock is applied only to the calling locked
// thread; ffprobe and ffmpeg are forked from that thread and inherit its restrictions. Seccomp is synchronized across
// threads, and making the process non-dumpable closes cross-process access to memory shared with other Go threads.
// Landlock is best effort for images; video refuses to run without Landlock and the seccomp filter.
func harden(lim Limits) error { return hardenMode(lim, ModeImage, false) }

func hardenMode(lim Limits, mode string, netns bool, paths ...string) error {
	runtime.LockOSThread()
	if err := applyLimitsMode(lim, mode); err != nil {
		return err
	}
	if err := setNoNewPrivs(); err != nil {
		return err
	}
	if mode == ModeVideo {
		if err := closeVideoFDsOnExec(); err != nil {
			return err
		}
		if _, err := restrictVideoFiles(paths...); err != nil {
			return err
		}
		if err := installVideoSeccomp(); err != nil {
			return err
		}
		if !netns {
			// With -netns=true, dumpable=0 makes the codec's dynamic loader fail inside the new user namespace:
			// "error while loading shared libraries: libc.so.6: cannot open shared object file: Operation not permitted".
			// The user namespace already denies cross-namespace process_vm access; Docker uses -netns=false.
			if err := setDumpable(false); err != nil {
				return fmt.Errorf("disable dumpability: %w", err)
			}
		}
		if err := lowerNice(); err != nil {
			return err
		}
	} else {
		_, _ = restrictFiles()
	}
	return nil
}

// validate refuses limits that would make the child do nothing useful, or that are unset. The size is needed only to make
// a thumbnail; a tags read needs no size.
func (l Limits) validate(mode string) error {
	switch {
	case mode != ModeImage && mode != ModeTags && mode != ModeVideo && mode != "video-probe" && mode != "media-probe" && mode != "media-subtitle" && mode != "media-subtitles":
		return errors.New("thumb: -mode must be image, tags, video or video-probe")
	case mode != ModeTags && mode != "video-probe" && mode != "media-probe" && mode != "media-subtitle" && mode != "media-subtitles" && (l.Size <= 0 || l.Size > 4096):
		return errors.New("thumb: -size must be between 1 and 4096")
	case l.MaxPixels <= 0:
		return errors.New("thumb: -max-pixels must be positive")
	case mode != ModeVideo && mode != "video-probe" && mode != "media-probe" && mode != "media-subtitle" && mode != "media-subtitles" && l.MaxInput <= 0:
		return errors.New("thumb: -max-input must be positive")
	case l.MemoryBytes <= 0:
		return errors.New("thumb: -memory must be positive")
	case l.CPUSeconds <= 0:
		return errors.New("thumb: -cpu must be positive")
	}
	return nil
}

// exitFor maps a decoder error to its exit code.
func exitFor(err error) int {
	switch {
	case errors.Is(err, ErrUnsupported):
		return ExitUnsupported
	case errors.Is(err, ErrTooLarge):
		return ExitTooLarge
	case errors.Is(err, ErrCorrupt):
		return ExitCorrupt
	}
	return ExitInternal
}
