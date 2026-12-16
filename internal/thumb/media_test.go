// SPDX-License-Identifier: AGPL-3.0-or-later

package thumb

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseMediaProbeBoundsAndCleans(t *testing.T) {
	var data strings.Builder
	data.WriteString(`{"streams":[{"codec_type":"audio"},{"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"ENG","title":"ok\u0001 title"},"disposition":{"forced":1,"default":1}},{"codec_type":"subtitle","codec_name":"hdmv_pgs_subtitle"}`)
	for range 198 {
		data.WriteString(`,{"codec_type":"subtitle","codec_name":"text"}`)
	}
	data.WriteString(`],"chapters":[`)
	for i := range 5000 {
		if i != 0 {
			data.WriteByte(',')
		}
		fmt.Fprintf(&data, `{"start_time":"%d","end_time":"%d","tags":{"title":"chapter %d"}}`, 5000-i, 5001-i, i)
	}
	data.WriteString(`,{"start_time":"NaN","end_time":"NaN"},{"start_time":"-1","end_time":"0"},{"start_time":"2","end_time":"1"}]}`)
	got, err := ParseMediaProbe([]byte(data.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tracks) != 64 || got.Tracks[0].Index != 0 || got.Tracks[1].Index != 1 {
		t.Fatalf("tracks = %d; first = %+v, second = %+v", len(got.Tracks), got.Tracks[0], got.Tracks[1])
	}
	if !got.Tracks[0].Supported || got.Tracks[0].Language != "eng" || got.Tracks[0].Title != "ok title" || !got.Tracks[0].Forced || !got.Tracks[0].Default {
		t.Errorf("clean text track = %+v", got.Tracks[0])
	}
	if got.Tracks[1].Supported {
		t.Errorf("picture codec marked supported: %+v", got.Tracks[1])
	}
	if len(got.Chapters) != 1000 || got.Chapters[0].Start != 4001 || got.Chapters[len(got.Chapters)-1].Start != 5000 {
		t.Errorf("chapters count or ordering incorrect: count %d, first %+v, last %+v", len(got.Chapters), got.Chapters[0], got.Chapters[len(got.Chapters)-1])
	}
}

func TestParseMediaProbeMissingAndMalformedFields(t *testing.T) {
	for _, input := range []string{`{}`, `{"streams":null,"chapters":null}`, `{"streams":[{"codec_type":"subtitle","codec_name":"ass","tags":{"language":"toolong","title":""}}],"chapters":[{"start_time":"NaN","end_time":"4"}]}`} {
		if _, err := ParseMediaProbe([]byte(input)); err != nil {
			t.Errorf("ParseMediaProbe(%s): %v", input, err)
		}
	}
	if _, err := ParseMediaProbe([]byte(`{} trailing`)); err == nil {
		t.Error("accepted trailing data")
	}
	if _, err := ParseMediaProbe(make([]byte, maxMediaProbeBytes+1)); err == nil {
		t.Error("accepted oversized JSON")
	}
}

func TestParseMediaProbeTruncatesLongTitles(t *testing.T) {
	title := strings.Repeat("é", 250)
	input := []byte(fmt.Sprintf(`{"chapters":[{"start_time":"0","end_time":"1","tags":{"title":%q}}]}`, title))
	got, err := ParseMediaProbe(input)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(got.Chapters[0].Title)) != 200 {
		t.Fatalf("title has %d runes, want 200", len([]rune(got.Chapters[0].Title)))
	}
}
