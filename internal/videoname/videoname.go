// SPDX-License-Identifier: AGPL-3.0-or-later

// Package videoname reads a video file's name, and its parent folders, as a TV show episode or a movie. It reads names
// only: never the file, its probe, its cache or its tags.
package videoname

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kind is what a file's name says it is.
type Kind int

const (
	Other Kind = iota
	Episode
	Movie
)

// Result is what a file's name says it is. Show and Title keep the parsed display text (release words cut).
type Result struct {
	Kind        Kind
	Show        string // Episode: the show's display name
	Season      int    // Episode: 0 means Specials
	Episode     int    // Episode: the first episode number
	LastEpisode int    // Episode: the last one for a multi-episode file, else equal to Episode
	Title       string // Episode: the episode title from the name, may be ""; Movie: the movie title
	Year        int    // Movie
	// FromFolder is true only for a Movie whose title and year come from the parent Title (Year) folder alone: the file
	// name carries no marker of its own.
	FromFolder bool
}

// now is the clock the year bound reads; tests replace it.
var now = time.Now

const minYear = 1900

var (
	dotRe     = regexp.MustCompile(`[._]`)
	dashRe    = regexp.MustCompile(`\s+-\s+`)
	spacesRe  = regexp.MustCompile(`\s+`)
	fullEpRe  = regexp.MustCompile(`(?i)\bS(\d{1,2})E(\d{1,3})(?:-?E(\d{1,3}))?\b`)
	xEpRe     = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	epOnlyRe  = regexp.MustCompile(`(?i)\b(?:episode|ep|e)[ ._]*(\d{1,3})\b`)
	seasonRe  = regexp.MustCompile(`(?i)^(?:season[ ._]*(\d{1,2})|s(\d{1,2})|specials?)$`)
	extraRe   = regexp.MustCompile(`(?i)\b(?:sample|trailer)\b`)
	dateRe    = regexp.MustCompile(`\b(?:19|20)\d{2} \d{1,2} \d{1,2}\b`)
	yearRe    = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	parenYear = regexp.MustCompile(`^(.*?)\s*\((\d{4})\)`)
	folderYr  = regexp.MustCompile(`^(.*\S)\s*\((\d{4})\)$`)
	bracketRe = regexp.MustCompile(`\[[^\]]*\]`)
	ddpRe     = regexp.MustCompile(`(?i)\bddp[0-9](?: [0-9])?\b`)
	groupTail = regexp.MustCompile(`-[A-Z0-9]{2,}$`)
)

// releaseWords are cut from display titles, case-insensitive whole words.
var releaseWords = map[string]bool{
	"480p": true, "720p": true, "1080p": true, "2160p": true, "4k": true,
	"bluray": true, "brrip": true, "bdrip": true, "web-dl": true, "webdl": true, "webrip": true,
	"web": true, "hdtv": true, "dvdrip": true, "remux": true,
	"x264": true, "x265": true, "h264": true, "h265": true, "hevc": true, "av1": true,
	"aac": true, "ac3": true, "dts": true, "ddp5.1": true, "ddp5": true, "atmos": true,
	"proper": true, "repack": true, "extended": true,
}

// extraFolders are parent folder names whose videos never count as an episode or a movie.
var extraFolders = map[string]bool{
	"extras": true, "featurettes": true, "samples": true, "trailers": true, "behind the scenes": true,
}

// Parse reads a file name and its parent folder names, nearest first. Only the first two parents are used.
func Parse(file string, parents ...string) Result {
	stem := trimExt(filepath.Base(file))
	shown := clean(stem)
	ps := make([]string, 0, 2)
	for i := 0; i < len(parents) && i < 2; i++ {
		ps = append(ps, strings.TrimSpace(filepath.Base(parents[i])))
	}
	if extraRe.MatchString(shown) {
		return Result{}
	}
	for _, p := range ps {
		if extraFolders[strings.ToLower(strings.TrimSpace(p))] {
			return Result{}
		}
	}
	if dateRe.MatchString(shown) {
		return Result{}
	}
	if len(distinctYears(shown)) > 1 {
		return Result{}
	}
	if loc := fullEpRe.FindStringSubmatchIndex(shown); loc != nil {
		season, _ := strconv.Atoi(shown[loc[2]:loc[3]])
		first, _ := strconv.Atoi(shown[loc[4]:loc[5]])
		last := first
		if loc[6] >= 0 {
			last, _ = strconv.Atoi(shown[loc[6]:loc[7]])
		}
		return episode(shown, loc[0], loc[1], season, first, last, ps)
	}
	if loc := xEpRe.FindStringSubmatchIndex(shown); loc != nil {
		season, _ := strconv.Atoi(shown[loc[2]:loc[3]])
		first, _ := strconv.Atoi(shown[loc[4]:loc[5]])
		return episode(shown, loc[0], loc[1], season, first, first, ps)
	}
	if len(ps) > 0 {
		if season, ok := SeasonFolder(ps[0]); ok {
			if loc := epOnlyRe.FindStringSubmatchIndex(shown); loc != nil {
				first, _ := strconv.Atoi(shown[loc[2]:loc[3]])
				return episode(shown, loc[0], loc[1], season, first, first, ps)
			}
		}
	}
	return movie(shown, ps)
}

// episode builds an episode result from the marker at [start, end) of shown.
func episode(shown string, start, end, season, first, last int, ps []string) Result {
	if len(ps) > 0 {
		if folderSeason, ok := SeasonFolder(ps[0]); ok && folderSeason != season {
			return Result{}
		}
	}
	show := strings.TrimSpace(shown[:start])
	if show == "" {
		if len(ps) == 0 {
			return Result{}
		}
		if _, ok := SeasonFolder(ps[0]); ok {
			if len(ps) < 2 {
				return Result{}
			}
			show = ps[1]
		} else {
			show = ps[0]
		}
	}
	if show == "" {
		return Result{}
	}
	return Result{Kind: Episode, Show: show, Season: season, Episode: first, LastEpisode: last,
		Title: cutRelease(shown[end:])}
}

// movie reads a movie from the file name's year, or from a nearest Title (Year) folder.
func movie(shown string, ps []string) Result {
	fileTitle, fileYear, fileOK := movieFromFile(shown)
	parentTitle, parentYear, parentOK := "", 0, false
	if len(ps) > 0 {
		parentTitle, parentYear, parentOK = MovieFolder(ps[0])
	}
	if fileOK && parentOK && fileYear != parentYear {
		return Result{}
	}
	if fileOK {
		return Result{Kind: Movie, Title: fileTitle, Year: fileYear}
	}
	if parentOK {
		return Result{Kind: Movie, Title: parentTitle, Year: parentYear, FromFolder: true}
	}
	return Result{}
}

// movieFromFile reads Title (Year), or a dotted Title.Year with release words after it.
func movieFromFile(shown string) (string, int, bool) {
	if m := parenYear.FindStringSubmatch(shown); m != nil {
		if year := validYear(m[2]); year != 0 {
			if title := cutRelease(m[1]); title != "" {
				return title, year, true
			}
		}
	}
	for _, loc := range yearRe.FindAllStringIndex(shown, -1) {
		year := validYear(shown[loc[0]:loc[1]])
		if year == 0 {
			continue
		}
		before := strings.TrimSpace(shown[:loc[0]])
		if before == "" {
			continue
		}
		if title := cutRelease(before); title != "" {
			return title, year, true
		}
	}
	return "", 0, false
}

// MovieFolder reads a nearest parent named Title (Year).
func MovieFolder(name string) (string, int, bool) {
	m := folderYr.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return "", 0, false
	}
	year := validYear(m[2])
	title := strings.TrimSpace(m[1])
	if year == 0 || title == "" {
		return "", 0, false
	}
	return title, year, true
}

func validYear(s string) int {
	year, err := strconv.Atoi(s)
	if err != nil || year < minYear || year > now().Year()+1 {
		return 0
	}
	return year
}

func distinctYears(shown string) []int {
	var out []int
	for _, loc := range yearRe.FindAllStringIndex(shown, -1) {
		if year := validYear(shown[loc[0]:loc[1]]); year != 0 && !contains(out, year) {
			out = append(out, year)
		}
	}
	return out
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// SeasonFolder reads a parent folder that names a season: "Season 1", "S01" or "Specials". Season 0 is Specials.
func SeasonFolder(name string) (int, bool) {
	m := seasonRe.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return 0, false
	}
	if strings.EqualFold(strings.TrimSpace(name), "Specials") || strings.EqualFold(strings.TrimSpace(name), "Special") {
		return 0, true
	}
	s := m[1]
	if s == "" {
		s = m[2]
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// clean turns the listed separators into spaces and collapses the rest.
func clean(s string) string {
	s = dotRe.ReplaceAllString(s, " ")
	s = dashRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(spacesRe.ReplaceAllString(s, " "))
}

// cutRelease removes release words, [...] blocks and a trailing -GROUP tag from display text.
func cutRelease(s string) string {
	s = bracketRe.ReplaceAllString(s, " ")
	s = ddpRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(groupTail.ReplaceAllString(strings.TrimSpace(s), " "))
	words := strings.Fields(s)
	out := make([]string, 0, len(words))
	for _, w := range words {
		if releaseWords[strings.ToLower(w)] {
			continue
		}
		if i := strings.LastIndexByte(w, '-'); i > 0 && releaseWords[strings.ToLower(w[:i])] {
			continue
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// trimExt drops a media-style extension of 1 to 5 ASCII letters or digits that holds at least one letter, so ".mp4",
// ".m4v" and ".3gp" go while a pure-digit tail such as ".2019" stays.
func trimExt(name string) string {
	ext := filepath.Ext(name)
	if len(ext) < 2 || len(ext) > 6 {
		return name
	}
	hasLetter := false
	for _, r := range ext[1:] {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9':
		default:
			return name
		}
	}
	if !hasLetter {
		return name
	}
	return strings.TrimSuffix(name, ext)
}
