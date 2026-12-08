// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Group draws the progress of a whole directory: one line that adds up its files, with the lines a command prints
// (each file's result) kept above it. Item lines never land inside the line, and the line redraws at most four times a
// second, like a bar.
type Group struct {
	mu         sync.Mutex
	w          io.Writer
	out        io.Writer
	files      int
	total      int64
	width      func() int
	now        func() time.Time
	start      time.Time
	done       int64
	moved      int64
	samples    []sample
	active     map[int64]*groupFile
	doneByName map[string]int64
	nextID     int64
	finished   int
	started    int
	lastDraw   time.Time
	drew       bool
	ended      bool
	limit      int64
}

// groupFile is one file in a group.
type groupFile struct {
	id   int64
	key  string
	name string
	size int64
	done int64
	note string
}

// NewGroup makes a group line for files files and bytes bytes: its progress line is drawn on w, and the permanent item
// lines a command prints go to out.
func NewGroup(w, out io.Writer, files int, bytes int64, o Options) *Group {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	width := o.Width
	if width == nil {
		width = terminalWidth
	}
	if files < 0 {
		files = 0
	}
	if bytes < 0 {
		bytes = 0
	}
	return &Group{w: w, out: out, files: files, total: bytes, width: width, now: now, start: now(), limit: o.Limit,
		active: make(map[int64]*groupFile), doneByName: make(map[string]int64)}
}

// Start adds a file to the group and returns the sink it reports to.
func (g *Group) Start(name string, size int64) Sink {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID++
	f := &groupFile{id: g.nextID, key: name, name: Sanitize(name), size: size}
	g.active[f.id] = f
	g.started++
	if g.files < g.started {
		g.files = g.started
	}
	g.drawLocked()
	return &groupSink{g: g, file: f, sink: Off}
}

// Item prints one permanent line above the group's line.
func (g *Group) Item(line string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		return
	}
	if g.drew {
		fmt.Fprint(g.w, "\r\x1b[K")
	}
	fmt.Fprintln(g.out, sanitizeLine(line))
	g.drew, g.lastDraw = false, time.Time{}
	g.drawLocked()
}

// Finish clears the group's line. The command prints its own summary.
func (g *Group) Finish() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		return
	}
	g.ended = true
	fmt.Fprint(g.w, "\r\x1b[K")
}

// Done reports how many files have finished.
func (g *Group) Done() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.finished
}

// Exclude removes bytes belonging to a skipped or failed file from the remaining total and completed count.
func (g *Group) Exclude(name string, n int64) {
	if g == nil || n <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total -= n
	if g.total < 0 {
		g.total = 0
	}
	g.done -= g.doneByName[name]
	if g.done < 0 {
		g.done = 0
	}
	g.doneByName[name] = 0
	if g.done > g.total {
		g.done = g.total
	}
	g.drawLocked()
}

// Stop clears the group's line.
func (g *Group) Stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ended {
		return
	}
	g.ended = true
	fmt.Fprint(g.w, "\r\x1b[K")
}

// groupSink reports one file's bytes to its group.
type groupSink struct {
	g    *Group
	file *groupFile
	sink Sink
}

func (s *groupSink) Set(done int64) {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.g.ended {
		return
	}
	delta := done - s.file.done
	hadNote := s.file.note != ""
	s.file.done, s.file.note = done, ""
	s.g.doneByName[s.file.key] += delta
	s.g.done += delta
	if s.g.done < 0 {
		s.g.done = 0
	}
	if s.g.done > s.g.total {
		s.g.done = s.g.total
	}
	if hadNote {
		s.g.drew = false
	}
	s.g.drawLocked()
}

func (s *groupSink) Add(n int64) {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.g.ended {
		return
	}
	hadNote := s.file.note != ""
	s.file.done += n
	s.g.doneByName[s.file.key] += n
	s.file.note = ""
	s.g.done += n
	if s.g.done < 0 {
		s.g.done = 0
	}
	if s.g.done > s.g.total {
		s.g.done = s.g.total
	}
	if n > 0 {
		s.g.moved += n
	}
	s.g.samples = append(s.g.samples, sample{at: s.g.now(), cum: s.g.moved})
	s.g.pruneLocked()
	if hadNote {
		s.g.drew = false
	}
	s.g.drawLocked()
}

// Note replaces the speed and time of the file's line with text until its next Add or Set.
func (s *groupSink) Note(text string) {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.g.ended {
		return
	}
	s.file.note = text
	s.g.drew = false
	s.g.drawLocked()
}

func (s *groupSink) Finish() {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	if s.g.ended {
		return
	}
	delete(s.g.active, s.file.id)
	s.g.finished++
	s.g.drew, s.g.lastDraw = false, time.Time{}
	s.g.drawLocked()
}

func (s *groupSink) Stop() {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	delete(s.g.active, s.file.id)
	s.g.drew, s.g.lastDraw = false, time.Time{}
	s.g.drawLocked()
}

// sanitizeLine keeps tabs, which separate a result's fields, and replaces every other unprintable rune.
func sanitizeLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\t' || printable(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func (g *Group) pruneLocked() {
	if len(g.samples) == 0 {
		return
	}
	cutoff := g.now().Add(-5 * time.Second)
	first := 0
	for first < len(g.samples) && !g.samples[first].at.After(cutoff) {
		first++
	}
	keep := first - 1
	if keep > 0 {
		g.samples = g.samples[keep:]
	}
}

func (g *Group) drawLocked() {
	now := g.now()
	if g.drew && now.Sub(g.lastDraw) < 250*time.Millisecond {
		return
	}
	fmt.Fprintf(g.w, "\r%s\x1b[K", g.lineLocked(now))
	g.drew = true
	g.lastDraw = now
}

func (g *Group) lineLocked(now time.Time) string {
	percent := int64(100)
	if g.total > 0 {
		percent = g.done * 100 / g.total
	}
	if percent < 0 {
		percent = 0
	}
	speed, known := g.speedLocked(now)
	speedText, eta := "--", "--:--"
	if known {
		speedText = formatRate(speed)
		if speed > 0 {
			left := g.total - g.done
			if left < 0 {
				left = 0
			}
			eta = formatClock(int64(float64(left) / speed))
		}
	}
	width := g.width()
	var fields string
	if width < 40 {
		fields = fmt.Sprintf("%d/%d %d%% %s/%s", g.finished, g.files, percent,
			strings.ReplaceAll(formatBytes(g.done), " ", ""), strings.ReplaceAll(formatBytes(g.total), " ", ""))
	} else {
		fields = fmt.Sprintf("%d/%d files  %d%%  %s / %s   %s   ETA %s", g.finished, g.files, percent,
			formatBytes(g.done), formatBytes(g.total), speedText, eta)
		if n := width - utf8.RuneCountInString(fields) - 1; n < 1 {
			fields = fmt.Sprintf("%d/%d files  %d%%  %s / %s", g.finished, g.files, percent, formatBytes(g.done),
				formatBytes(g.total))
		}
	}
	if g.limit > 0 {
		fields += "   limit " + formatRate(float64(g.limit))
	}
	name, note := "", ""
	filePercent := int64(0)
	for _, f := range g.active {
		name, note = f.name, f.note
		if f.size > 0 {
			filePercent = min(int64(100), max(int64(0), f.done*100/f.size))
		}
		break
	}
	if note != "" {
		if width < 40 {
			fields = fmt.Sprintf("%d/%d %d%% %s/%s %s", g.finished, g.files, percent,
				strings.ReplaceAll(formatBytes(g.done), " ", ""), strings.ReplaceAll(formatBytes(g.total), " ", ""),
				note)
		} else {
			fields = fmt.Sprintf("%d/%d files  %d%%  %s / %s   %s", g.finished, g.files, percent,
				formatBytes(g.done), formatBytes(g.total), note)
		}
	}
	if name == "" {
		return fields
	}
	nameSuffix := fmt.Sprintf(" %d%%", filePercent)
	maxName := width - 1 - utf8.RuneCountInString(fields) - utf8.RuneCountInString(nameSuffix) - 3
	if maxName < 1 {
		return fields
	}
	return shortenName(name, maxName) + nameSuffix + "  " + fields
}

func (g *Group) speedLocked(now time.Time) (float64, bool) {
	if len(g.samples) == 0 {
		return 0, false
	}
	first := g.samples[0]
	if now.Sub(first.at) < time.Second {
		return 0, false
	}
	cutoff := now.Add(-5 * time.Second)
	baseCum, baseAt := float64(first.cum), first.at
	last := g.samples[len(g.samples)-1]
	switch {
	case !cutoff.After(first.at):
		baseCum, baseAt = float64(first.cum), first.at
	case cutoff.After(last.at):
		baseCum, baseAt = float64(last.cum), cutoff
	default:
		i := 0
		for i+1 < len(g.samples) && !g.samples[i+1].at.After(cutoff) {
			i++
		}
		a, c := g.samples[i], g.samples[i+1]
		span := c.at.Sub(a.at).Seconds()
		if span <= 0 {
			baseCum, baseAt = float64(c.cum), c.at
		} else {
			frac := cutoff.Sub(a.at).Seconds() / span
			baseCum = float64(a.cum) + float64(c.cum-a.cum)*frac
			baseAt = cutoff
		}
	}
	elapsed := now.Sub(baseAt).Seconds()
	if elapsed <= 0 {
		return 0, false
	}
	v := (float64(g.moved) - baseCum) / elapsed
	if v < 0 {
		v = 0
	}
	return v, true
}

// TerminalWidth reports the current stderr terminal width.
func TerminalWidth() int { return terminalWidth() }

// TerminalHeight reports the current stderr terminal height.
func TerminalHeight() int { return terminalHeight() }
