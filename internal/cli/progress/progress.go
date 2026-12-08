// SPDX-License-Identifier: AGPL-3.0-or-later

// Package progress draws a transfer's progress on a terminal. A bar redraws at most four times a second, shows the
// bytes moved, a five-second moving average of the speed and an estimate of the time left, and ends with one permanent
// line or clears itself when the transfer stops. A name is never drawn with a control character: Sanitize replaces one
// with a question mark.
package progress

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Sink is where a transfer reports its progress.
type Sink interface {
	// Set says how many bytes are now in place, as a resumed transfer's starting offset or a retried piece's confirmed
	// one.
	Set(done int64)
	// Add says that n more bytes have moved.
	Add(n int64)
	// Finish replaces the line with one permanent line and a newline.
	Finish()
	// Stop clears the line and prints nothing else.
	Stop()
}

// Noter is a sink that can show a short note in place of the speed and time of its line, until the next Add or Set.
// Off does not implement it.
type Noter interface {
	Note(text string)
}

// Off is a sink that draws nothing.
var Off Sink = off{}

type off struct{}

func (off) Set(int64) {}
func (off) Add(int64) {}
func (off) Finish()   {}
func (off) Stop()     {}

// Options are the bar's sources of the width and the time. A nil Width uses the terminal's width on standard error,
// falling back to 80; a nil Now uses time.Now.
type Options struct {
	Width  func() int
	Height func() int
	Now    func() time.Time
	Limit  int64
}

// sample is how many bytes had moved at one moment.
type sample struct {
	at  time.Time
	cum int64
}

type bar struct {
	mu    sync.Mutex
	w     io.Writer
	name  string
	total int64
	width func() int
	now   func() time.Time
	start time.Time

	done     int64
	moved    int64
	note     string
	samples  []sample
	lastDraw time.Time
	drew     bool
	ended    bool
	limit    int64
}

// NewBar makes a progress line for a transfer of total bytes named name. It is safe for concurrent use.
func NewBar(w io.Writer, name string, total int64, o Options) Sink {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	width := o.Width
	if width == nil {
		width = terminalWidth
	}
	return &bar{
		w:     w,
		name:  Sanitize(name),
		total: total,
		width: width,
		now:   now,
		start: now(),
		limit: o.Limit,
	}
}

func (b *bar) Set(done int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	hadNote := b.note != ""
	b.done, b.note = done, ""
	if hadNote {
		b.drew = false
	}
	b.drawLocked()
}

func (b *bar) Add(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	hadNote := b.note != ""
	b.note = ""
	b.done += n
	if n > 0 {
		b.moved += n
	}
	b.samples = append(b.samples, sample{at: b.now(), cum: b.moved})
	b.pruneLocked()
	if hadNote {
		b.drew = false
	}
	b.drawLocked()
}

// Note replaces the speed and time of the line with text until the next Add or Set.
func (b *bar) Note(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	b.note = text
	b.drew = false
	b.drawLocked()
}

func (b *bar) Finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	b.ended = true
	elapsed := b.now().Sub(b.start)
	seconds := int64(elapsed / time.Second)
	if seconds < 0 {
		seconds = 0
	}
	var average float64
	if elapsed > 0 {
		average = float64(b.moved) / elapsed.Seconds()
	}
	limit := ""
	if b.limit > 0 {
		limit = ", limit " + formatRate(float64(b.limit))
	}
	fmt.Fprintf(b.w, "\r\x1b[K%s   %s in %s (%s%s)\n", b.name, formatBytes(b.total), formatClock(seconds),
		formatRate(average), limit)
}

func (b *bar) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	b.ended = true
	fmt.Fprint(b.w, "\r\x1b[K")
}

// pruneLocked keeps the samples inside the five-second window and the last one before it, which the moving average
// interpolates from.
func (b *bar) pruneLocked() {
	if len(b.samples) == 0 {
		return
	}
	cutoff := b.now().Add(-5 * time.Second)
	first := 0
	for first < len(b.samples) && !b.samples[first].at.After(cutoff) {
		first++
	}
	keep := first - 1
	if keep > 0 {
		b.samples = b.samples[keep:]
	}
}

func (b *bar) drawLocked() {
	now := b.now()
	if b.drew && now.Sub(b.lastDraw) < 250*time.Millisecond {
		return
	}
	fmt.Fprintf(b.w, "\r%s\x1b[K", b.lineLocked(now))
	b.drew = true
	b.lastDraw = now
}

// lineLocked builds the line. shortcut: the width counts runes, not the cells a terminal draws them in.
func (b *bar) lineLocked(now time.Time) string {
	percent := int64(100)
	if b.total > 0 {
		percent = b.done * 100 / b.total
	}
	if percent < 0 {
		percent = 0
	}
	speed, known := b.speedLocked(now)
	speedText, eta := "--", "--:--"
	if known {
		speedText = formatRate(speed)
		if speed > 0 {
			left := b.total - b.done
			if left < 0 {
				left = 0
			}
			eta = formatClock(int64(float64(left) / speed))
		}
	}
	fields := fmt.Sprintf("%d%%  %s / %s   %s   ETA %s", percent, formatBytes(b.done), formatBytes(b.total),
		speedText, eta)
	if b.limit > 0 {
		fields += "   limit " + formatRate(float64(b.limit))
	}
	if b.note != "" {
		fields = fmt.Sprintf("%d%%  %s / %s   %s", percent, formatBytes(b.done), formatBytes(b.total), b.note)
	}
	maxName := b.width() - 1 - utf8.RuneCountInString(fields) - 3
	if maxName < 1 {
		maxName = 1
	}
	return shortenName(b.name, maxName) + "   " + fields
}

// speedLocked is the bytes moved in the last five seconds, divided by that time. It is unknown until one second of
// samples has passed.
func (b *bar) speedLocked(now time.Time) (float64, bool) {
	if len(b.samples) == 0 {
		return 0, false
	}
	first := b.samples[0]
	if now.Sub(first.at) < time.Second {
		return 0, false
	}
	cutoff := now.Add(-5 * time.Second)
	baseCum, baseAt := float64(first.cum), first.at
	last := b.samples[len(b.samples)-1]
	switch {
	case !cutoff.After(first.at):
		baseCum, baseAt = float64(first.cum), first.at
	case cutoff.After(last.at):
		baseCum, baseAt = float64(last.cum), cutoff
	default:
		i := 0
		for i+1 < len(b.samples) && !b.samples[i+1].at.After(cutoff) {
			i++
		}
		a, c := b.samples[i], b.samples[i+1]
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
	v := (float64(b.moved) - baseCum) / elapsed
	if v < 0 {
		v = 0
	}
	return v, true
}

// Sanitize replaces every rune that is not printable, every format character, every byte of invalid UTF-8, and bidi
// controls with a question mark.
func Sanitize(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			out.WriteByte('?')
			s = s[1:]
			continue
		}
		switch r {
		case '\u200e', '\u200f':
		default:
			if printable(r) {
				out.WriteRune(r)
			} else {
				out.WriteByte('?')
			}
		}
		s = s[size:]
	}
	return out.String()
}

func printable(r rune) bool {
	switch {
	case r == '\u200c' || r == '\u200d':
		return true
	case unicode.Is(unicode.Cf, r):
		return false
	case r >= '\u202a' && r <= '\u202e':
		return false
	case r >= '\u2066' && r <= '\u2069':
		return false
	}
	return unicode.IsPrint(r)
}

// shortenName shortens a name in the middle, keeping its start and its extension. shortcut: it counts runes, not
// display cells.
func shortenName(name string, max int) string {
	runes := []rune(name)
	if len(runes) <= max {
		return name
	}
	if max <= 0 {
		return ""
	}
	if max == 1 {
		return "…"
	}
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i > 0 && i < len(name)-1 {
		ext = name[i:]
	}
	extRunes := []rune(ext)
	if len(extRunes) >= max {
		keep := max - 1
		left := keep / 2
		right := keep - left
		return string(runes[:left]) + "…" + string(runes[len(runes)-right:])
	}
	keep := max - len(extRunes) - 1
	base := []rune(name[:len(name)-len(ext)])
	if keep > len(base) {
		keep = len(base)
	}
	return string(base[:keep]) + "…" + ext
}

// FormatBytes writes n as a binary size, as a progress line does.
func FormatBytes(n int64) string { return formatBytes(n) }

// FormatClock writes seconds as m:ss, or h:mm:ss past an hour.
func FormatClock(seconds int64) string { return formatClock(seconds) }

func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func formatRate(v float64) string {
	if v < 1024 {
		return fmt.Sprintf("%.0f B/s", v)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s/s", v, units[i])
}

// FormatRate formats a byte rate for progress and summary output.
func FormatRate(v float64) string { return formatRate(v) }

func formatClock(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	h := seconds / 3600
	m := seconds % 3600 / 60
	s := seconds % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}
