// SPDX-License-Identifier: AGPL-3.0-or-later

package thumb

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const maxMediaProbeBytes = 1 << 20

// EmbeddedTrack describes a subtitle stream found by ffprobe.
type EmbeddedTrack struct {
	Index     int    `json:"index"`
	Language  string `json:"language"`
	Title     string `json:"title"`
	Forced    bool   `json:"forced"`
	Default   bool   `json:"default"`
	Supported bool   `json:"supported"`
}

// Chapter is a bounded chapter interval from a media container.
type Chapter struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Title string  `json:"title"`
}

// MediaProbe is the cleaned, bounded result used by the API and cache.
type MediaProbe struct {
	Tracks   []EmbeddedTrack `json:"tracks"`
	Chapters []Chapter       `json:"chapters"`
	HasVideo bool            `json:"-"`
}

type probeJSON struct {
	Streams []struct {
		CodecType   string            `json:"codec_type"`
		CodecName   string            `json:"codec_name"`
		Tags        map[string]string `json:"tags"`
		Disposition map[string]int    `json:"disposition"`
	} `json:"streams"`
	Chapters []struct {
		Start string            `json:"start_time"`
		End   string            `json:"end_time"`
		Tags  map[string]string `json:"tags"`
	} `json:"chapters"`
}

// ParseMediaProbe validates and cleans the bounded JSON returned by the media-probe child.
func ParseMediaProbe(data []byte) (MediaProbe, error) {
	if len(data) > maxMediaProbeBytes {
		return MediaProbe{}, ErrTooLarge
	}
	var raw probeJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&raw); err != nil {
		return MediaProbe{}, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return MediaProbe{}, strconv.ErrSyntax
	}
	out := MediaProbe{Tracks: make([]EmbeddedTrack, 0, min(64, len(raw.Streams))), Chapters: make([]Chapter, 0, min(1000, len(raw.Chapters)))}
	streamIndex := 0
	for _, stream := range raw.Streams {
		if stream.CodecType == "video" {
			out.HasVideo = true
		}
		if stream.CodecType != "subtitle" {
			continue
		}
		if streamIndex < 64 {
			tags := stream.Tags
			lang := cleanLanguage(firstTag(tags, "language", "LANGUAGE"))
			title := cleanTitle(firstTag(tags, "title", "TITLE"))
			codec := strings.ToLower(stream.CodecName)
			out.Tracks = append(out.Tracks, EmbeddedTrack{Index: streamIndex, Language: lang, Title: title,
				Forced: stream.Disposition["forced"] != 0, Default: stream.Disposition["default"] != 0, Supported: textSubtitleCodec(codec)})
		}
		streamIndex++
	}
	for _, chapter := range raw.Chapters {
		if len(out.Chapters) == 1000 {
			break
		}
		start, e1 := strconv.ParseFloat(chapter.Start, 64)
		end, e2 := strconv.ParseFloat(chapter.End, 64)
		if e1 != nil || e2 != nil || math.IsNaN(start) || math.IsInf(start, 0) || math.IsNaN(end) || math.IsInf(end, 0) || start < 0 || end < start {
			continue
		}
		out.Chapters = append(out.Chapters, Chapter{Start: start, End: end, Title: cleanTitle(firstTag(chapter.Tags, "title", "TITLE"))})
	}
	sort.SliceStable(out.Chapters, func(i, j int) bool { return out.Chapters[i].Start < out.Chapters[j].Start })
	return out, nil
}

func firstTag(tags map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := tags[key]; value != "" {
			return value
		}
	}
	return ""
}

func cleanLanguage(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 || len(value) > 3 {
		return ""
	}
	for _, r := range value {
		if r < 'A' || (r > 'Z' && r < 'a') || r > 'z' {
			return ""
		}
	}
	return strings.ToLower(value)
}

func cleanTitle(value string) string {
	var b strings.Builder
	count := 0
	for _, r := range value {
		if unicode.IsControl(r) {
			continue
		}
		if count >= 200 {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func textSubtitleCodec(codec string) bool {
	switch codec {
	case "subrip", "ass", "ssa", "webvtt", "mov_text", "text":
		return true
	default:
		return false
	}
}
