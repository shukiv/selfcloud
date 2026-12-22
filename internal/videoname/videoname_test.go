// SPDX-License-Identifier: AGPL-3.0-or-later

package videoname

import (
	"reflect"
	"testing"
	"time"
)

func TestVideoNameParse(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		parents []string
		want    Result
	}{
		// Rule 1: episode markers in the file name.
		{"S01E02 marker", "Show.S01E02.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"lower-case s1e2 marker", "Show.s1e2.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"1x02 marker", "Show.1x02.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"S01E02E03 multi-episode", "Show.S01E02E03.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 3}},
		{"S01E02-E03 multi-episode", "Show.S01E02-E03.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 3}},
		{"marker with release words", "Show.S01E02.1080p.BluRay.x264-GROUP.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},

		// Rule 2: a season folder with an episode marker in the file name.
		{"season folder and E02", "E02.mkv", []string{"Season 1", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"season folder and Ep 2", "Ep 2.mkv", []string{"Season 01", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"season folder and Episode 2", "Episode 2.mkv", []string{"S01", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"Specials folder is season zero", "E02.mkv", []string{"Specials", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 0, Episode: 2, LastEpisode: 2}},
		{"S00 folder is season zero", "E02.mkv", []string{"S00", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 0, Episode: 2, LastEpisode: 2}},
		{"show text in the file name with a season folder", "Show.Name.E02.mkv", []string{"Season 2", "Other"}, Result{Kind: Episode, Show: "Show Name", Season: 2, Episode: 2, LastEpisode: 2}},

		// Rule 3: the show name, from before the marker or from the parents.
		{"show from the parent above a season folder", "S01E02.mkv", []string{"Season 1", "The Show"}, Result{Kind: Episode, Show: "The Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"show from the nearest parent", "S01E02.mkv", []string{"The Show"}, Result{Kind: Episode, Show: "The Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"no show anywhere is other", "S01E02.mkv", nil, Result{}},
		{"dots in the show name become spaces", "Show.Name.S01E02.mkv", nil, Result{Kind: Episode, Show: "Show Name", Season: 1, Episode: 2, LastEpisode: 2}},
		{"underscores in the show name become spaces", "Show_Name_S01E02.mkv", nil, Result{Kind: Episode, Show: "Show Name", Season: 1, Episode: 2, LastEpisode: 2}},
		{"spaced dash in the show name becomes a space", "Show - S01E02.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"Hebrew show name", "התוכנית.S01E02.פרק.mkv", nil, Result{Kind: Episode, Show: "התוכנית", Season: 1, Episode: 2, LastEpisode: 2, Title: "פרק"}},
		{"Japanese show name", "日本語の番組.S01E02.タイトル.mkv", nil, Result{Kind: Episode, Show: "日本語の番組", Season: 1, Episode: 2, LastEpisode: 2, Title: "タイトル"}},
		{"Japanese show name from a season folder", "E02.mkv", []string{"Season 1", "日本語"}, Result{Kind: Episode, Show: "日本語", Season: 1, Episode: 2, LastEpisode: 2}},

		// Rule 4: the episode title, after the marker with release words cut, or empty.
		{"episode title", "Show.S01E02.The.Office.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "The Office"}},
		{"mp4 extension is dropped from the title", "Show.S01E02.Pilot.mp4", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"an mp4-only episode has no title", "Show.S01E02.mp4", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"mp4 in a season folder has no title", "E02.mp4", []string{"Season 1", "Show"}, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"m4v extension is dropped from the title", "Show.S01E02.Pilot.m4v", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"3gp extension is dropped from the title", "Show.S01E02.Pilot.3gp", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"no episode title", "Show.S01E02.1080p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"proper and repack cut from the title", "Show.S01E02.Pilot.Proper.Repack.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"bracket block cut from the title", "Show.S01E02.The.[1080p].Title.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "The Title"}},
		{"Hebrew episode title", "Show.S01E02.פרק.1080p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "פרק"}},

		// Rule 5: movies by file name, or by a Title (Year) folder.
		{"movie with a parenthesised year", "Party (2019).mp4", nil, Result{Kind: Movie, Title: "Party", Year: 2019}},
		{"movie with a dotted year and release words", "Party.2019.1080p.BluRay.mkv", nil, Result{Kind: Movie, Title: "Party", Year: 2019}},
		{"movie with a dotted year", "The.Matrix.1999.2160p.mkv", nil, Result{Kind: Movie, Title: "The Matrix", Year: 1999}},
		{"a bare dotted year stays and is a movie", "Party.2019", nil, Result{Kind: Movie, Title: "Party", Year: 2019}},
		{"movie from a Title (Year) folder", "Movie.mkv", []string{"Title (2001)"}, Result{Kind: Movie, Title: "Title", Year: 2001, FromFolder: true}},
		{"movie from a folder with a numeric title", "Movie.mkv", []string{"1920 (2001)"}, Result{Kind: Movie, Title: "1920", Year: 2001, FromFolder: true}},
		{"movie with the same year in file and folder", "Title (2001).mkv", []string{"Title (2001)"}, Result{Kind: Movie, Title: "Title", Year: 2001}},
		{"movie folder year below 1900 is other", "Movie.mkv", []string{"Title (1899)"}, Result{}},
		{"movie folder year past next year is other", "Movie.mkv", []string{"Title (2999)"}, Result{}},
		{"movie file year below 1900 is other", "Movie (1899).mkv", nil, Result{}},
		{"movie file year past next year is other", "Movie (2999).mkv", nil, Result{}},
		{"Hebrew movie title", "סרט (2019).mp4", nil, Result{Kind: Movie, Title: "סרט", Year: 2019}},
		{"Japanese movie title", "映画.2019.1080p.mkv", nil, Result{Kind: Movie, Title: "映画", Year: 2019}},
		{"Party (2019) alone is the documented mild error and is a movie", "Party (2019).mp4", nil, Result{Kind: Movie, Title: "Party", Year: 2019}},

		// Rule 6: each release-word class is cut from a title.
		{"resolution is cut", "Show.S01E02.Pilot.480p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"720p is cut", "Show.S01E02.Pilot.720p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"1080p is cut", "Show.S01E02.Pilot.1080p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"2160p is cut", "Show.S01E02.Pilot.2160p.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"4k is cut", "Show.S01E02.Pilot.4k.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"bluray source is cut", "Show.S01E02.Pilot.BluRay.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"brrip source is cut", "Show.S01E02.Pilot.BRRip.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"bdrip source is cut", "Show.S01E02.Pilot.BDRip.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"web-dl source is cut", "Show.S01E02.Pilot.WEB-DL.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"webrip source is cut", "Show.S01E02.Pilot.WEBRip.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"web source is cut", "Show.S01E02.Pilot.WEB.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"hdtv source is cut", "Show.S01E02.Pilot.HDTV.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"dvdrip source is cut", "Show.S01E02.Pilot.DVDRip.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"remux source is cut", "Show.S01E02.Pilot.REMUX.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"x264 codec is cut", "Show.S01E02.Pilot.x264.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"x265 codec is cut", "Show.S01E02.Pilot.x265.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"h264 codec is cut", "Show.S01E02.Pilot.h264.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"h265 codec is cut", "Show.S01E02.Pilot.h265.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"hevc codec is cut", "Show.S01E02.Pilot.HEVC.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"av1 codec is cut", "Show.S01E02.Pilot.AV1.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"aac audio is cut", "Show.S01E02.Pilot.AAC.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"ac3 audio is cut", "Show.S01E02.Pilot.AC3.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"dts audio is cut", "Show.S01E02.Pilot.DTS.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"ddp5.1 audio is cut", "Show.S01E02.Pilot.DDP5.1.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"atmos audio is cut", "Show.S01E02.Pilot.Atmos.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"extended is cut", "Show.S01E02.Pilot.Extended.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"bracket block and group tag are cut", "Show.S01E02.Pilot.[GROUP].1080p.x264-GROUP.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"lower-case group tag with a release-word prefix is cut", "show.s01e02.720p.web.h264-grp.mkv", nil, Result{Kind: Episode, Show: "show", Season: 1, Episode: 2, LastEpisode: 2}},
		{"lower-case rarbg tag is cut", "Show.S01E02.Pilot.x265-rarbg.mkv", nil, Result{Kind: Episode, Show: "Show", Season: 1, Episode: 2, LastEpisode: 2, Title: "Pilot"}},
		{"a hyphenated movie title survives", "Spider-Man (2002).mkv", nil, Result{Kind: Movie, Title: "Spider-Man", Year: 2002}},

		// Rule 7: always Other.
		{"conflicting season folder and marker", "Show.S01E02.mkv", []string{"Season 2", "Show"}, Result{}},
		{"two different years in the file name", "Title.2001.2002.mkv", nil, Result{}},
		{"file and folder years differ", "Title (2001).mkv", []string{"Title (2002)"}, Result{}},
		{"sample in the file name", "Show.S01E02.sample.mkv", nil, Result{}},
		{"trailer in the file name", "Show.S01E02.Trailer.mkv", nil, Result{}},
		{"a bare trailer file", "Trailer.mkv", nil, Result{}},
		{"Extras parent", "Show.S01E02.mkv", []string{"Extras", "Show"}, Result{}},
		{"Featurettes parent", "Show.S01E02.mkv", []string{"Featurettes", "Show"}, Result{}},
		{"Samples parent", "Show.S01E02.mkv", []string{"Samples", "Show"}, Result{}},
		{"Trailers parent", "Show.S01E02.mkv", []string{"Trailers", "Show"}, Result{}},
		{"Behind The Scenes parent", "Show.S01E02.mkv", []string{"Behind The Scenes", "Show"}, Result{}},
		{"a camera file has no marker", "IMG_2041.mp4", nil, Result{}},
		{"a date-led file has no marker", "2019-07-04 party.mp4", nil, Result{}},
		{"a title with Episode is not a marker", "Episode of my life.mp4", nil, Result{}},
		{"date-based name", "Show.2024.03.15.mkv", nil, Result{}},
		{"absolute numbering", "Show - 112.mkv", nil, Result{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.file, tc.parents...)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse(%q, %q) = %+v, want %+v", tc.file, tc.parents, got, tc.want)
			}
		})
	}
}

func TestVideoNameYearComesFromNow(t *testing.T) {
	old := now
	now = func() time.Time { return time.Date(2030, time.June, 1, 0, 0, 0, 0, time.UTC) }
	defer func() { now = old }()
	tests := []struct {
		name string
		want Result
	}{
		{"film (2031).mkv", Result{Kind: Movie, Title: "film", Year: 2031}},
		{"film (2032).mkv", Result{}},
	}
	for _, tc := range tests {
		if got := Parse(tc.name); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestVideoNameFromFolder(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		parents []string
		want    bool
	}{
		{"title and year from the folder alone", "movie.mkv", []string{"Film (2019)"}, true},
		{"a file named Title (Year) itself", "Film (2019).mkv", []string{"Film (2019)"}, false},
		{"a self-marked copy in the folder", "Film (2019).2160p.mkv", []string{"Film (2019)"}, false},
		{"a loose self-marked movie", "Film (2019).mkv", nil, false},
		{"an episode", "Show.S01E02.mkv", []string{"Film (2019)"}, false},
		{"other", "notes.mkv", nil, false},
	}
	for _, tc := range tests {
		if got := Parse(tc.file, tc.parents...).FromFolder; got != tc.want {
			t.Errorf("%s: FromFolder = %v, want %v", tc.name, got, tc.want)
		}
	}
}
