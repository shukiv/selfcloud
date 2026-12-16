// SPDX-License-Identifier: AGPL-3.0-or-later

package thumb

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLowerMediaPriority(t *testing.T) {
	if os.Getenv("SELFCLOUD_MEDIA_PRIORITY_CHILD") == "1" {
		if err := lowerMediaPriority(); err != nil {
			t.Fatal(err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLowerMediaPriority$")
	cmd.Env = append(os.Environ(), "SELFCLOUD_MEDIA_PRIORITY_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lower media priority: %v (%s)", err, out)
	}
}

func TestRealFFmpegProbesMediaAndExtractsTextSubtitle(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("SKIP: ffmpeg is not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("SKIP: ffprobe is not installed")
	}
	if LandlockABI() == 0 {
		t.Skip("SKIP: Landlock is unavailable")
	}
	ffmpeg, _ = filepath.Abs(ffmpeg)
	ffprobe, _ = filepath.Abs(ffprobe)
	dir := t.TempDir()
	video := filepath.Join(dir, "base.mp4")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=c=black:s=64x64:r=1", "-t", "3", "-c:v", "mpeg4", "-y", video).CombinedOutput(); err != nil {
		t.Skipf("SKIP: ffmpeg cannot make the video fixture: %v (%s)", err, out)
	}
	eng := filepath.Join(dir, "eng.srt")
	heb := filepath.Join(dir, "heb.srt")
	if err := os.WriteFile(eng, []byte("1\n00:00:00,000 --> 00:00:01,000\nHello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(heb, []byte("1\n00:00:01,000 --> 00:00:02,000\nShalom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata := filepath.Join(dir, "chapters.txt")
	chapterText := ";FFMETADATA1\n"
	for i, title := range []string{"one", "two", "three"} {
		chapterText += "[CHAPTER]\nTIMEBASE=1/1000\nSTART=" + strconv.Itoa(i*1000) + "\nEND=" + strconv.Itoa((i+1)*1000) + "\ntitle=" + title + "\n"
	}
	if err := os.WriteFile(metadata, []byte(chapterText), 0o600); err != nil {
		t.Fatal(err)
	}
	mkv := filepath.Join(dir, "tracks.mkv")
	args := []string{"-v", "error", "-i", video, "-i", eng, "-i", heb, "-i", metadata, "-map", "0:v", "-map", "1:s", "-map", "2:s", "-map_metadata", "3", "-map_chapters", "3", "-c:v", "copy", "-c:s", "srt", "-metadata:s:s:0", "language=eng", "-metadata:s:s:1", "language=heb", "-disposition:s:1", "forced", "-y", mkv}
	if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
		t.Skipf("SKIP: ffmpeg cannot make the MKV fixture: %v (%s)", err, out)
	}
	probe := runMediaChildTest(t, mkv, ffmpeg, ffprobe, "-mode=media-probe")
	parsed, err := ParseMediaProbe(probe)
	if err != nil {
		t.Fatalf("ParseMediaProbe: %v; output %q", err, probe)
	}
	if len(parsed.Tracks) != 2 || parsed.Tracks[0].Language != "eng" || parsed.Tracks[1].Language != "heb" || !parsed.Tracks[1].Forced || len(parsed.Chapters) != 3 {
		t.Fatalf("probe = %+v", parsed)
	}
	container := runMediaChildTest(t, mkv, ffmpeg, ffprobe, "-mode=media-subtitles", "-streams=0,1")
	containerPath := filepath.Join(dir, "subtitles.mkv")
	if err := os.WriteFile(containerPath, container, 0o600); err != nil {
		t.Fatal(err)
	}
	for index, text := range []string{"Hello", "Shalom"} {
		vtt := runMediaChildTest(t, containerPath, ffmpeg, ffprobe, "-mode=media-subtitle", "-stream="+strconv.Itoa(index))
		if !strings.Contains(string(vtt), "WEBVTT") || !strings.Contains(string(vtt), text) {
			t.Fatalf("subtitle %d output = %q", index, vtt)
		}
	}
}

func runMediaChildTest(t *testing.T, source, ffmpeg, ffprobe string, modeArgs ...string) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	args := append([]string{"thumb", "-max-pixels=1", "-memory=1073741824", "-cpu=600", "-ffmpeg=" + ffmpeg, "-ffprobe=" + ffprobe}, modeArgs...)
	cmd := exec.Command(exe, args...)
	cmd.Stdin = f
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("media child %v: %v (%s)", modeArgs, err, out)
	}
	return out
}
