// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/width"
)

// Panel draws per-file and whole-tree progress in a terminal. Item lines are
// permanent and are inserted above the live frame.
type Panel struct {
	mu                              sync.Mutex
	w, out                          io.Writer
	name                            string
	files                           int
	total                           int64
	width                           func() int
	height                          func() int
	now                             func() time.Time
	start                           time.Time
	done                            int64
	moved                           int64
	finished, skipped, failed, dirs int
	active                          map[int64]*groupFile
	fallback                        *Group
	panelSinks                      map[int64]*panelSink
	doneByName                      map[string]int64
	nextID                          int64
	samples                         []sample
	lastDraw                        time.Time
	frameLines                      int
	drew, ended                     bool
	verb                            string
	limit                           int64
	redrawTimer                     *time.Timer
}

// NewPanel creates a live tree panel. Header is the local and remote tree paths.
func NewPanel(w, out io.Writer, header string, files int, bytes int64, o Options) *Panel {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	widthFn := o.Width
	if widthFn == nil {
		widthFn = terminalWidth
	}
	heightFn := o.Height
	if heightFn == nil {
		heightFn = terminalHeight
	}
	return &Panel{w: w, out: out, name: Sanitize(header), files: max(files, 0), total: maxBytes(bytes, 0), width: widthFn, height: heightFn, now: now, start: now(), active: make(map[int64]*groupFile), panelSinks: make(map[int64]*panelSink), doneByName: make(map[string]int64), verb: "sent", limit: o.Limit}
}

// Show draws the initial frame before the first file starts.
func (p *Panel) Show() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drawLocked(true)
}

func (p *Panel) Start(name string, size int64) Sink {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	f := &groupFile{id: p.nextID, key: name, name: Sanitize(name), size: maxBytes(size, 0)}
	p.active[f.id] = f
	var fallback Sink
	if p.fallback != nil {
		fallback = p.fallback.Start(name, size)
	}
	sink := &panelSink{p: p, file: f, fallback: fallback}
	p.panelSinks[f.id] = sink
	p.drawLocked(false)
	return sink
}

func (p *Panel) Item(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		return
	}
	if p.fallback != nil {
		p.fallback.Item(line)
		return
	}
	p.clearLocked()
	_, _ = fmt.Fprintln(p.out, sanitizeLine(line))
	p.drawLocked(false)
}

// Verb sets the transfer count label to sent or got.
func (p *Panel) Verb(verb string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if verb == "got" {
		p.verb = "got"
	} else {
		p.verb = "sent"
	}
}

// Counts updates completed file and directory counts shown in the frame.
func (p *Panel) Counts(done, skipped, failed, dirs int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished, p.skipped, p.failed, p.dirs = done, skipped, failed, dirs
	p.drawLocked(false)
}

// Exclude removes bytes belonging to a skipped or failed file from the remaining total and completed count.
func (p *Panel) Exclude(name string, n int64) {
	if n <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fallback != nil {
		p.fallback.Exclude(name, n)
		return
	}
	p.total -= n
	if p.total < 0 {
		p.total = 0
	}
	moved := p.doneByName[name]
	if moved > 0 {
		p.done -= moved
		if p.done < 0 {
			p.done = 0
		}
		p.doneByName[name] = 0
	}
	if p.done > p.total {
		p.done = p.total
	}
	p.drawLocked(false)
}

func (p *Panel) Finish() { p.stop() }
func (p *Panel) Stop()   { p.stop() }
func (p *Panel) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		return
	}
	p.ended = true
	if p.redrawTimer != nil {
		p.redrawTimer.Stop()
		p.redrawTimer = nil
	}
	if p.fallback != nil {
		p.fallback.Finish()
		return
	}
	p.clearLocked()
}

func (p *Panel) clearLocked() {
	if !p.drew {
		return
	}
	if p.frameLines > 0 {
		_, _ = fmt.Fprintf(p.w, "\x1b[%dA\x1b[J", p.frameLines)
	}
	p.drew = false
}

func (p *Panel) drawLocked(force bool) {
	if p.ended {
		return
	}
	if p.fallback != nil {
		return
	}
	now := p.now()
	if !force && !p.lastDraw.IsZero() && now.Sub(p.lastDraw) < 250*time.Millisecond {
		p.scheduleRedrawLocked(250*time.Millisecond - now.Sub(p.lastDraw))
		return
	}
	if p.redrawTimer != nil {
		p.redrawTimer.Stop()
		p.redrawTimer = nil
	}
	width := p.width()
	if width < 60 || p.height() < 12 {
		if p.redrawTimer != nil {
			p.redrawTimer.Stop()
			p.redrawTimer = nil
		}
		p.clearLocked()
		p.fallback = NewGroup(p.w, p.out, p.files, p.total, Options{Width: p.width, Now: p.now})
		for id, f := range p.active {
			s := p.fallback.Start(f.key, f.size)
			s.Set(f.done)
			p.panelSinks[id].fallback = s
		}
		p.fallback.done = p.done
		p.fallback.moved = p.moved
		p.fallback.finished = p.finished
		p.fallback.samples = append(p.fallback.samples, p.samples...)
		p.fallback.doneByName = maps.Clone(p.doneByName)
		return
	}
	if p.drew {
		p.clearLocked()
	}
	lines := p.linesLocked(now, width)
	var frame strings.Builder
	for _, line := range lines {
		frame.WriteString(line)
		frame.WriteByte('\n')
	}
	_, _ = io.WriteString(p.w, frame.String())
	p.frameLines = len(lines)
	p.drew = true
	p.lastDraw = now
}

func (p *Panel) scheduleRedrawLocked(delay time.Duration) {
	if p.redrawTimer != nil || p.ended || p.fallback != nil {
		return
	}
	if delay < 0 {
		delay = 0
	}
	p.redrawTimer = time.AfterFunc(delay, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.redrawTimer = nil
		p.drawLocked(true)
	})
}

func (p *Panel) linesLocked(now time.Time, width int) []string {
	lines := []string{fit(p.name, width-1), ""}
	files := make([]*groupFile, 0, len(p.active))
	for _, f := range p.active {
		files = append(files, f)
	}
	// Stable order keeps the panel from jumping between concurrent workers.
	for i := 0; i < len(files); i++ {
		for j := i + 1; j < len(files); j++ {
			if files[j].id < files[i].id {
				files[i], files[j] = files[j], files[i]
			}
		}
	}
	lineBudget := max(p.height()-8, 0)
	limit := min(len(files), min(6, lineBudget))
	var hiddenNote *groupFile
	for _, f := range files[limit:] {
		if f.note != "" {
			hiddenNote = f
			if limit > 0 {
				limit--
			}
			break
		}
	}
	maxSizeWidth, maxTotalWidth := 0, 0
	for _, f := range files[:limit] {
		maxSizeWidth = max(maxSizeWidth, displayWidth(formatBytes(f.size)), displayWidth(formatBytes(f.done)))
		maxTotalWidth = max(maxTotalWidth, displayWidth(formatBytes(f.size)))
	}
	for _, f := range files[:limit] {
		pct := int64(0)
		if f.size > 0 {
			pct = min(int64(100), f.done*100/f.size)
		}
		pair := fmt.Sprintf("%*s / %*s", maxSizeWidth, formatBytes(f.done), maxSizeWidth, formatBytes(f.size))
		suffix := fmt.Sprintf(" %3d%%", pct)
		bar := strings.Trim(progressBar(int(pct), 10), "[]")
		showBar := width >= 72
		barWidth := 0
		if showBar {
			barWidth = 10
		}
		nameWidth := width - 1 - displayWidth("  ") - 3 - displayWidth(pair) - 2 - barWidth - displayWidth(suffix)
		if nameWidth < 20 {
			pair = fmt.Sprintf("%*s", maxTotalWidth, formatBytes(f.size))
			nameWidth = width - 1 - displayWidth("  ") - 3 - displayWidth(pair) - 2 - displayWidth(suffix)
		}
		if nameWidth < 20 {
			showBar = false
			nameWidth = width - 1 - displayWidth("  ") - 3 - displayWidth(pair) - 2 - displayWidth(suffix)
		}
		short := shortenDisplay(f.name, max(nameWidth, 1))
		row := fmt.Sprintf("  %s   %s", short, pair)
		if showBar {
			row += "  " + bar
		}
		row += suffix
		if f.note != "" {
			row = "  " + shortenDisplay(f.name, max(width/3, 1)) + ": " + f.note
		}
		row = fit(row, width-1)
		if f.note == "" && displayWidth(f.name) > nameWidth && displayWidth(row) < width-1 {
			row += strings.Repeat(" ", width-1-displayWidth(row))
		}
		lines = append(lines, row)
	}
	if hiddenNote != nil {
		lines = append(lines, fit("  "+hiddenNote.name+": "+hiddenNote.note, width-1))
	}
	lines = append(lines, strings.Repeat("-", max(1, width-1)))
	pct := int64(0)
	if p.total > 0 {
		pct = min(100, p.done*100/p.total)
	}
	barWidth := 16
	if width < 72 {
		barWidth = 0
	}
	first := max(p.finished-p.skipped-p.failed, 0)
	bytesLine := fmt.Sprintf("  %s / %s files   %s / %s", commaProgress(first), commaProgress(p.files), formatBytes(p.done), formatBytes(p.total))
	if barWidth > 0 {
		bytesLine += "  " + progressBar(int(pct), barWidth) + fmt.Sprintf(" %3d%%", pct)
	} else {
		bytesLine += fmt.Sprintf(" %3d%%", pct)
	}
	lines = append(lines, fit(bytesLine, width-1))
	lines = append(lines, fit(fmt.Sprintf("  %s %s - skipped %s - failed %s - folders made %s", p.verb, commaProgress(first), commaProgress(p.skipped), commaProgress(p.failed), commaProgress(p.dirs)), width-1))
	speed, known := p.speedLocked(now)
	eta := "-"
	if known && speed > 0 {
		left := maxBytes(p.total-p.done, 0)
		eta = formatETA(int64(float64(left) / speed))
	}
	sp := "-"
	if known {
		sp = formatRate(speed)
	}
	if p.limit > 0 {
		sp += " - limit " + formatRate(float64(p.limit))
	}
	lines = append(lines, fit("  "+sp+" - ETA "+eta, width-1))
	return lines
}

func (p *Panel) speedLocked(now time.Time) (float64, bool) {
	cut := now.Add(-10 * time.Second)
	i := 0
	for i < len(p.samples) && p.samples[i].at.Before(cut) {
		i++
	}
	if i > 0 {
		i--
	}
	if i >= len(p.samples) || len(p.samples) < 2 {
		return 0, false
	}
	a, b := p.samples[i], p.samples[len(p.samples)-1]
	d := b.at.Sub(a.at).Seconds()
	if d <= 0 {
		return 0, false
	}
	return float64(b.cum-a.cum) / d, true
}

type panelSink struct {
	p        *Panel
	file     *groupFile
	fallback Sink
}

func (s *panelSink) Set(n int64) {
	s.p.mu.Lock()
	if s.fallback != nil {
		fallback := s.fallback
		s.p.mu.Unlock()
		fallback.Set(n)
		return
	}
	if s.p.ended {
		s.p.mu.Unlock()
		return
	}
	d := n - s.file.done
	s.file.done = n
	s.p.doneByName[s.file.key] += d
	s.file.note = ""
	s.p.done += d
	s.p.drawLocked(false)
	s.p.mu.Unlock()
}
func (s *panelSink) Add(n int64) {
	s.p.mu.Lock()
	if s.fallback != nil {
		fallback := s.fallback
		s.p.mu.Unlock()
		fallback.Add(n)
		return
	}
	if s.p.ended {
		s.p.mu.Unlock()
		return
	}
	s.file.done += n
	s.p.doneByName[s.file.key] += n
	s.file.note = ""
	s.p.done += n
	if n > 0 {
		s.p.moved += n
		now := s.p.now()
		if len(s.p.samples) == 0 || now.Sub(s.p.samples[len(s.p.samples)-1].at) >= 250*time.Millisecond {
			s.p.samples = append(s.p.samples, sample{at: now, cum: s.p.moved})
			cut := now.Add(-10 * time.Second)
			i := 0
			for i < len(s.p.samples) && s.p.samples[i].at.Before(cut) {
				i++
			}
			if i > 1 {
				s.p.samples = s.p.samples[i-1:]
			}
		}
	}
	s.p.drawLocked(false)
	s.p.mu.Unlock()
}
func (s *panelSink) Finish() {
	s.p.mu.Lock()
	if s.p.ended {
		s.p.mu.Unlock()
		return
	}
	if s.fallback != nil {
		fallback := s.fallback
		delete(s.p.active, s.file.id)
		delete(s.p.panelSinks, s.file.id)
		s.p.mu.Unlock()
		fallback.Finish()
		return
	}
	delete(s.p.active, s.file.id)
	delete(s.p.panelSinks, s.file.id)
	s.p.finished++
	s.p.drawLocked(false)
	s.p.mu.Unlock()
}
func (s *panelSink) Stop() {
	s.p.mu.Lock()
	if s.p.ended {
		s.p.mu.Unlock()
		return
	}
	if s.fallback != nil {
		fallback := s.fallback
		delete(s.p.active, s.file.id)
		delete(s.p.panelSinks, s.file.id)
		s.p.mu.Unlock()
		fallback.Stop()
		return
	}
	delete(s.p.active, s.file.id)
	delete(s.p.panelSinks, s.file.id)
	s.p.drawLocked(false)
	s.p.mu.Unlock()
}
func (s *panelSink) Note(text string) {
	s.p.mu.Lock()
	if s.fallback != nil {
		fallback := s.fallback
		s.p.mu.Unlock()
		if n, ok := fallback.(Noter); ok {
			n.Note(text)
		}
		return
	}
	s.file.note = Sanitize(text)
	s.p.drawLocked(false)
	s.p.mu.Unlock()
}

func progressBar(pct, cells int) string {
	filled := (pct*cells + 50) / 100
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", cells-filled) + "]"
}
func fit(s string, n int) string { return shortenDisplay(s, n) }
func shortenDisplay(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if displayWidth(s) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	rs := []rune(s)
	leftBudget := (n - 1) / 2
	rightBudget := n - 1 - leftBudget
	left, used := 0, 0
	for left < len(rs) {
		w := displayWidth(string(rs[left]))
		if used+w > leftBudget {
			break
		}
		used += w
		left++
	}
	right := len(rs)
	used = 0
	for right > left {
		w := displayWidth(string(rs[right-1]))
		if used+w > rightBudget {
			break
		}
		used += w
		right--
	}
	return string(rs[:left]) + "…" + string(rs[right:])
}
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Mc, r) {
			continue
		}
		k := width.LookupRune(r).Kind()
		if k == width.EastAsianWide || k == width.EastAsianFullwidth {
			n += 2
		} else {
			n++
		}
	}
	return n
}
func commaProgress(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	var b strings.Builder
	b.WriteString(s[:first])
	for i := first; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func maxBytes(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func formatETA(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return fmt.Sprintf("%d s", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%d min", minutes)
	}
	hours := minutes / 60
	minutes %= 60
	if minutes == 0 {
		return fmt.Sprintf("%d h", hours)
	}
	return fmt.Sprintf("%d h %d min", hours, minutes)
}
