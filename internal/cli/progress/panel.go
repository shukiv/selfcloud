// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"fmt"
	"io"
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
	nextID                          int64
	samples                         []sample
	lastDraw                        time.Time
	frameLines                      int
	drew, ended                     bool
	status                          string
	verb                            string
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
	return &Panel{w: w, out: out, name: Sanitize(header), files: max(files, 0), total: maxBytes(bytes, 0), width: widthFn, height: heightFn, now: now, start: now(), active: make(map[int64]*groupFile), panelSinks: make(map[int64]*panelSink), verb: "sent"}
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
	f := &groupFile{id: p.nextID, name: Sanitize(name), size: maxBytes(size, 0)}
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
	p.drawLocked(true)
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

// Status shows a temporary wait or retry message in the frame.
func (p *Panel) Status(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = Sanitize(text)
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
		_, _ = fmt.Fprintf(p.w, "\x1b[%dA", p.frameLines)
	}
	for i := 0; i < p.frameLines; i++ {
		_, _ = fmt.Fprint(p.w, "\x1b[2K")
		_, _ = fmt.Fprint(p.w, "\n")
	}
	if p.frameLines > 0 {
		_, _ = fmt.Fprintf(p.w, "\x1b[%dA", p.frameLines)
	}
	p.drew = false
}

func (p *Panel) drawLocked(force bool) {
	if p.ended {
		return
	}
	now := p.now()
	if p.drew && !force && now.Sub(p.lastDraw) < 250*time.Millisecond {
		return
	}
	width := p.width()
	if width < 60 || p.height() < 12 {
		p.clearLocked()
		if p.fallback == nil {
			p.fallback = NewGroup(p.w, p.out, p.files, p.total, Options{Width: p.width, Now: p.now})
			for id, f := range p.active {
				s := p.fallback.Start(f.name, f.size)
				s.Set(f.done)
				p.panelSinks[id].fallback = s
			}
		}
		return
	}
	if p.drew {
		p.clearLocked()
	}
	lines := p.linesLocked(now, width)
	for _, line := range lines {
		_, _ = fmt.Fprintln(p.w, line)
	}
	p.frameLines = len(lines)
	p.drew = true
	p.lastDraw = now
}

func (p *Panel) linesLocked(now time.Time, width int) []string {
	lines := []string{fit(p.name, width), ""}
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
	limit := min(len(files), 6)
	for _, f := range files[:limit] {
		pct := int64(0)
		if f.size > 0 {
			pct = min(int64(100), f.done*100/f.size)
		}
		sizeText := formatBytes(f.size)
		suffix := fmt.Sprintf(" %3d%%", pct)
		nameWidth := width - displayWidth("  ") - displayWidth("   "+sizeText+"  ") - 10 - displayWidth(suffix)
		short := shortenDisplay(f.name, max(nameWidth, 1))
		prefix := fmt.Sprintf("  %s   %s  ", short, sizeText)
		lines = append(lines, fit(prefix+strings.Trim(progressBar(int(pct), 10), "[]")+suffix, width))
	}
	lines = append(lines, strings.Repeat("-", max(1, width)))
	pct := int64(0)
	if p.total > 0 {
		pct = min(100, p.done*100/p.total)
	}
	lines = append(lines, fit(fmt.Sprintf("  %s / %s files   %s / %s  %s %3d%%", commaProgress(p.finished), commaProgress(p.files), formatBytes(p.done), formatBytes(p.total), progressBar(int(pct), 16), pct), width))
	lines = append(lines, fit(fmt.Sprintf("  %s %s - skipped %s - failed %s - folders made %s", p.verb, commaProgress(p.finished), commaProgress(p.skipped), commaProgress(p.failed), commaProgress(p.dirs)), width))
	speed, known := p.speedLocked(now)
	eta := "—"
	if known && speed > 0 {
		left := maxBytes(p.total-p.done, 0)
		eta = formatETA(int64(float64(left) / speed))
	}
	sp := "—"
	if known {
		sp = formatRate(speed)
	}
	lines = append(lines, fit("  "+sp+" - ETA "+eta, width))
	if p.status != "" {
		lines = append(lines, fit("  "+p.status, width))
	}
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
	s.p.status = ""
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
	s.p.status = ""
	s.p.done += n
	if n > 0 {
		s.p.moved += n
		s.p.samples = append(s.p.samples, sample{at: s.p.now(), cum: s.p.moved})
		cut := s.p.now().Add(-10 * time.Second)
		i := 0
		for i < len(s.p.samples) && s.p.samples[i].at.Before(cut) {
			i++
		}
		if i > 1 {
			s.p.samples = append([]sample(nil), s.p.samples[i-1:]...)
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
	s.p.status = Sanitize(text)
	s.p.drawLocked(true)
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
	left := (n - 1) / 2
	right := n - 1 - left
	for displayWidth(string(rs[:left])) > left {
		left--
	}
	start := len(rs) - right
	for displayWidth(string(rs[start:])) > right {
		start++
	}
	return string(rs[:left]) + "…" + string(rs[start:])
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
	minutes := (seconds + 59) / 60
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
