// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/names"
)

// nowFunc is the clock completion reads for its cache. Tests replace it.
var nowFunc = time.Now

// cacheTTL is how long a remote listing serves completion.
const cacheTTL = 30 * time.Second

// errNoCompletion means the session cannot list remote names now.
var errNoCompletion = errors.New("no completion")

// cachedDir is one remote listing and when it was read.
type cachedDir struct {
	at      time.Time
	entries []files.Entry
}

// completionCandidate is one name a Tab may offer.
type completionCandidate struct {
	text string // the whole word, without quoting
	dir  bool
}

// wordSpan is one word of a line, with its byte range and its unquoted text.
type wordSpan struct {
	start, end int
	text       string
}

// scanWords splits a line into words with their byte ranges, undoing the shell's quoting. Unlike splitWords it does not
// report an open quote: completion works on a line that is still being typed.
func scanWords(line string) []wordSpan {
	var spans []wordSpan
	var cur strings.Builder
	start := -1
	inSingle, inDouble, escaped := false, false, false
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		next := i + size
		if start < 0 && r != ' ' && r != '\t' {
			start = i
		}
		if escaped {
			cur.WriteRune(r)
			escaped = false
		} else {
			switch {
			case inSingle:
				if r == '\'' {
					inSingle = false
				} else {
					cur.WriteRune(r)
				}
			case inDouble:
				switch r {
				case '"':
					inDouble = false
				case '\\':
					escaped = true
				default:
					cur.WriteRune(r)
				}
			default:
				switch r {
				case ' ', '\t':
					if start >= 0 {
						spans = append(spans, wordSpan{start: start, end: i, text: cur.String()})
						cur.Reset()
						start = -1
					}
				case '\'':
					inSingle = true
				case '"':
					inDouble = true
				case '\\':
					escaped = true
				default:
					cur.WriteRune(r)
				}
			}
		}
		i = next
	}
	if start >= 0 {
		spans = append(spans, wordSpan{start: start, end: len(line), text: cur.String()})
	}
	return spans
}

// unquotePrefix reads the text of one word prefix with the shell's quoting undone.
func unquotePrefix(raw string) string {
	spans := scanWords(raw)
	if len(spans) == 0 {
		return ""
	}
	return spans[len(spans)-1].text
}

// splitPathWord splits a word at its last /, returning the directory part and the name prefix.
func splitPathWord(word string) (dirPart, prefix string, hasSep bool) {
	i := strings.LastIndex(word, "/")
	if i < 0 {
		return "", word, false
	}
	if i == 0 {
		return "/", word[1:], true
	}
	return word[:i], word[i+1:], true
}

// remoteEntries lists a remote directory, from the cache when it is fresh.
func (s *session) remoteEntries(dir string) ([]files.Entry, error) {
	if s.c == nil || s.folderID == "" {
		return nil, errNoCompletion
	}
	if s.dirs == nil {
		s.dirs = map[string]cachedDir{}
	}
	key := s.folderID + "\x00" + dir
	now := nowFunc()
	if c, ok := s.dirs[key]; ok && now.Sub(c.at) < cacheTTL {
		return c.entries, nil
	}
	entries, err := files.ReadDir(context.Background(), s.c, s.folderID, dir)
	if err != nil {
		return nil, err
	}
	s.dirs[key] = cachedDir{at: now, entries: entries}
	return entries, nil
}

// remoteCandidates completes a remote word from the current directory or a directory inside it.
func (s *session) remoteCandidates(word string) []completionCandidate {
	dirPart, prefix, hasSep := splitPathWord(word)
	dir := s.path
	if hasSep {
		dir = s.join(dirPart)
	}
	entries, err := s.remoteEntries(dir)
	if err != nil {
		return nil
	}
	var out []completionCandidate
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name, prefix) {
			continue
		}
		text := entry.Name
		if hasSep {
			text = dirPart + "/" + entry.Name
		}
		out = append(out, completionCandidate{text: text, dir: entry.Kind == "dir"})
	}
	return out
}

// localCandidates completes a local word from the current directory or a directory inside it.
func (s *session) localCandidates(word string) []completionCandidate {
	dirPart, prefix, hasSep := splitPathWord(word)
	dir := "."
	if hasSep {
		dir = dirPart
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []completionCandidate
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		text := entry.Name()
		if hasSep {
			text = dirPart + "/" + entry.Name()
		}
		out = append(out, completionCandidate{text: text, dir: entry.IsDir()})
	}
	return out
}

// candidates returns the word under the cursor and the names that complete it.
func (s *session) candidates(line string, pos int) (start, end int, cands []completionCandidate) {
	spans := scanWords(line)
	start, end = pos, pos
	index := 0
	found := false
	for i, span := range spans {
		if span.start <= pos && pos <= span.end {
			start, end, index = span.start, span.end, i
			found = true
			break
		}
		if span.end < pos {
			index = i + 1
		}
	}
	if !found && pos >= len(line) && len(spans) > 0 && spans[len(spans)-1].end < pos {
		index = len(spans)
	}
	word := unquotePrefix(line[start:pos])
	if index == 0 {
		for _, name := range commandNameList() {
			if strings.HasPrefix(name, word) {
				cands = append(cands, completionCandidate{text: name})
			}
		}
		return start, end, cands
	}
	if len(spans) == 0 {
		return start, end, nil
	}
	_, canonical, _, err := resolveCommand(spans[0].text)
	if err != nil || canonical == "" {
		return start, end, nil
	}
	switch canonical {
	case "use":
		if s.c == nil {
			return start, end, nil
		}
		folders, err := files.Folders(context.Background(), s.c)
		if err != nil {
			return start, end, nil
		}
		for _, f := range folders {
			if strings.HasPrefix(f.Name, word) {
				cands = append(cands, completionCandidate{text: f.Name})
			}
		}
	case "get", "cd", "ls", "rm", "rmdir", "mv", "cp", "rename", "stat", "mget":
		cands = s.remoteCandidates(word)
	case "put", "mput", "lcd", "lls":
		cands = s.localCandidates(word)
	}
	return start, end, cands
}

// completion is what one Tab would do.
type completion struct {
	line     string
	pos      int
	changed  bool
	listable bool
	matches  []completionCandidate
}

// insertForm is what a candidate puts on the line: its name without the four marks a name may hold. A name that starts
// with - gets ./ so the shell reads it as a name. It reports false when Sanitize would still change that form.
func insertForm(c completionCandidate) (string, bool) {
	t := names.StripMarks(c.text)
	if strings.HasPrefix(t, "-") {
		t = "./" + t
	}
	return t, progress.Sanitize(t) == t
}

// completeAt works out the line a Tab makes. A name is put on the line only without its marks and when Sanitize would
// not change it.
func (s *session) completeAt(line string, pos int) completion {
	start, end, cands := s.candidates(line, pos)
	if len(cands) == 0 {
		return completion{line: line, pos: pos}
	}
	if len(cands) == 1 {
		t, ok := insertForm(cands[0])
		if !ok {
			return completion{line: line, pos: pos, listable: true, matches: cands}
		}
		quoted := quoteWord(t)
		if cands[0].dir {
			quoted += "/"
		} else {
			quoted += " "
		}
		newLine := line[:start] + quoted + line[end:]
		return completion{line: newLine, pos: len(line[:start]) + len(quoted), changed: newLine != line, matches: cands}
	}
	var insertable []string
	for _, c := range cands {
		if t, ok := insertForm(c); ok {
			insertable = append(insertable, t)
		}
	}
	var common string
	if len(insertable) > 0 {
		common = commonPrefix(insertable)
	}
	if common != "" && progress.Sanitize(common) == common && common != unquotePrefix(line[start:pos]) {
		quoted := quoteWord(common)
		newLine := line[:start] + quoted + line[end:]
		return completion{line: newLine, pos: len(line[:start]) + len(quoted), changed: newLine != line,
			listable: true, matches: cands}
	}
	return completion{line: line, pos: pos, listable: true, matches: cands}
}

// autoComplete is the terminal's completion callback. Any key but Tab passes through untouched.
func (s *session) autoComplete(line string, pos int, key rune) (string, int, bool) {
	if key != '\t' {
		s.tab = false
		return line, pos, false
	}
	result := s.completeAt(line, pos)
	if s.tab && line == s.tabLine && pos == s.tabPos && !result.changed && result.listable {
		s.writeMatches(result.matches)
		s.tab = false
		return line, pos, false
	}
	s.tab = true
	s.tabLine, s.tabPos = result.line, result.pos
	if result.changed {
		return result.line, result.pos, true
	}
	return line, pos, false
}

// writeMatches writes the matches above the prompt, sanitised, in columns.
func (s *session) writeMatches(cands []completionCandidate) {
	if s.term == nil {
		return
	}
	names := make([]string, 0, len(cands))
	for _, c := range cands {
		name := progress.Sanitize(c.text)
		if c.dir {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = s.term.Write([]byte(columnsText(names, s.width())))
}

// commonPrefix returns the longest common rune prefix of the words.
func commonPrefix(words []string) string {
	prefix := []rune(words[0])
	for _, word := range words[1:] {
		runes := []rune(word)
		n := 0
		for n < len(prefix) && n < len(runes) && prefix[n] == runes[n] {
			n++
		}
		prefix = prefix[:n]
		if len(prefix) == 0 {
			break
		}
	}
	return string(prefix)
}

// quoteWord writes a word so splitWords reads it back unchanged.
func quoteWord(word string) string {
	if word != "" && !needsQuote(word) {
		return word
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range word {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// needsQuote reports whether a word must be quoted for splitWords.
func needsQuote(word string) bool {
	for _, r := range word {
		if r == ' ' || r == '\t' || r == '\'' || r == '"' || r == '\\' || !unicode.IsPrint(r) {
			return true
		}
	}
	return false
}
