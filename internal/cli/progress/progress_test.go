// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeClock is a clock the test moves by hand.
type fakeClock struct{ now time.Time }

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }
func fixedWidth(n int) func() int            { return func() int { return n } }

func drawnLines(out string) []string {
	parts := strings.Split(out, "\r")
	var lines []string
	for _, p := range parts {
		p = strings.TrimSuffix(p, "\x1b[K")
		if p != "" {
			lines = append(lines, p)
		}
	}
	return lines
}

func TestOneDrawnLine(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	const gib = int64(1) << 30
	const mib = int64(1) << 20
	sink := NewBar(&out, "report.bin", 3*gib, Options{Width: fixedWidth(80), Now: clock.Now})
	sink.Set(3*gib/2 - 75*mib)
	sink.Add(0)
	clock.Advance(5 * time.Second)
	sink.Add(75 * mib)

	want := "\rreport.bin   50%  1.5 GiB / 3.0 GiB   15.0 MiB/s   ETA 1:42\x1b[K"
	if !strings.HasSuffix(out.String(), want) {
		t.Fatalf("the last line is not the wanted one:\n got %q\nwant %q", out.String(), want)
	}
}

// TestBarNoteReplacesTheSpeedAndTime: a bar shows a note in place of its speed and estimate, and the next Add puts them
// back.
func TestBarNoteReplacesTheSpeedAndTime(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	sink := NewBar(&out, "note.bin", 10, Options{Width: fixedWidth(80), Now: clock.Now})
	noter, ok := sink.(Noter)
	if !ok {
		t.Fatal("the single-file bar is not a Noter")
	}
	noter.Note("waiting for the server's upload limit, 23 s")
	if !strings.Contains(out.String(), "waiting for the server's upload limit, 23 s") {
		t.Fatalf("the bar does not show the note: %q", out.String())
	}
	if strings.Contains(drawnLines(out.String())[len(drawnLines(out.String()))-1], "ETA") {
		t.Fatalf("the note did not replace the speed and estimate: %q", out.String())
	}
	sink.Add(1)
	lines := drawnLines(out.String())
	if strings.Contains(lines[len(lines)-1], "waiting for the server's upload limit") {
		t.Fatalf("the note is still shown after an Add: %q", out.String())
	}
	if !strings.Contains(lines[len(lines)-1], "ETA") {
		t.Fatalf("the speed and estimate did not come back: %q", out.String())
	}
}

func TestSizes(t *testing.T) {
	const (
		kib = int64(1) << 10
		mib = int64(1) << 20
		gib = int64(1) << 30
		tib = int64(1) << 40
	)
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1023, "1023 B"},
		{1 * kib, "1.0 KiB"},
		{3 * mib / 2, "1.5 MiB"},
		{3328599654, "3.1 GiB"},
		{1 * tib, "1.0 TiB"},
	}
	for _, c := range cases {
		if got := formatBytes(c.n); got != c.want {
			t.Errorf("formatBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestClockText(t *testing.T) {
	cases := []struct {
		seconds int64
		want    string
	}{
		{5, "0:05"},
		{98, "1:38"},
		{3723, "1:02:03"},
	}
	for _, c := range cases {
		if got := formatClock(c.seconds); got != c.want {
			t.Errorf("formatClock(%d) = %q, want %q", c.seconds, got, c.want)
		}
	}
}

func TestTotalZeroIsOneHundredPercent(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	sink := NewBar(&out, "empty.bin", 0, Options{Width: fixedWidth(80), Now: clock.Now})
	sink.Add(0)
	if !strings.Contains(out.String(), "100%") {
		t.Fatalf("a total of zero is not 100 percent: %q", out.String())
	}
}

func TestRedrawIsThrottled(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	sink := NewBar(&out, "many.bin", 1<<30, Options{Width: fixedWidth(80), Now: clock.Now})
	for i := 0; i < 1000; i++ {
		clock.Advance(time.Millisecond)
		sink.Add(1)
	}
	if got := strings.Count(out.String(), "\r"); got > 5 {
		t.Fatalf("%d redraws in one second, want at most 5", got)
	}
}

func TestUnknownSpeedBeforeOneSecond(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	const mib = int64(1) << 20
	sink := NewBar(&out, "early.bin", 10*mib, Options{Width: fixedWidth(80), Now: clock.Now})
	clock.Advance(500 * time.Millisecond)
	sink.Add(1 * mib)
	if !strings.Contains(out.String(), "   --   ETA --:--") {
		t.Fatalf("the early line does not say the speed is unknown: %q", out.String())
	}
}

func TestSpeedForgetsBytesOlderThanFiveSeconds(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	const mib = int64(1) << 20
	sink := NewBar(&out, "window.bin", 32*mib, Options{Width: fixedWidth(80), Now: clock.Now})
	sink.Add(0)
	sink.Add(10 * mib)
	clock.Advance(6 * time.Second)
	sink.Add(6 * mib)
	if !strings.Contains(out.String(), "1.0 MiB/s") {
		t.Fatalf("the moving average did not forget the old bytes: %q", out.String())
	}
}

func TestLongNameIsShortenedInTheMiddle(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	name := strings.Repeat("a", 57) + ".md"
	sink := NewBar(&out, name, 3, Options{Width: fixedWidth(40), Now: clock.Now})
	sink.Add(0)
	lines := drawnLines(out.String())
	if len(lines) == 0 {
		t.Fatal("no line was drawn")
	}
	for _, line := range lines {
		if n := utf8.RuneCountInString(line); n > 39 {
			t.Errorf("the line has %d runes, want at most 39: %q", n, line)
		}
		if !strings.Contains(line, "…") {
			t.Errorf("the shortened name has no ellipsis: %q", line)
		}
		if !strings.Contains(line, "….md") {
			t.Errorf("the shortened name lost its extension: %q", line)
		}
	}
}

func TestFinishLine(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	const mib = int64(1) << 20
	sink := NewBar(&out, "file.bin", 3*mib, Options{Width: fixedWidth(80), Now: clock.Now})
	sink.Add(3 * mib)
	clock.Advance(2 * time.Second)
	sink.Finish()
	want := "\r\x1b[Kfile.bin   3.0 MiB in 0:02 (1.5 MiB/s)\n"
	if !strings.HasSuffix(out.String(), want) {
		t.Fatalf("the finish line is not the wanted one:\n got %q\nwant suffix %q", out.String(), want)
	}
}

func TestBandwidthLimitAppearsInProgressAndFinish(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	sink := NewBar(&out, "file.bin", 3<<20, Options{Width: fixedWidth(100), Now: clock.Now, Limit: 2 << 20})
	sink.Set(0)
	if !strings.Contains(out.String(), "limit 2.0 MiB/s") {
		t.Fatalf("progress line omits bandwidth limit: %q", out.String())
	}
	sink.Add(3 << 20)
	clock.Advance(2 * time.Second)
	sink.Finish()
	if !strings.Contains(out.String(), "limit 2.0 MiB/s") {
		t.Fatalf("finish line omits bandwidth limit: %q", out.String())
	}
}

func TestGroupExcludeAdjustsRemainingByteTotal(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, &out, 2, 100, Options{Width: fixedWidth(80), Now: clock.Now})
	s := g.Start("file", 100)
	g.Exclude("file", 40)
	clock.Advance(250 * time.Millisecond)
	s.Add(1)
	if !strings.Contains(out.String(), "60 B") {
		t.Fatalf("excluded bytes remain in group total: %q", out.String())
	}
	g.Stop()
}

func TestGroupExcludeRemovesFailedFilesMovedBytes(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, &out, 2, 200, Options{Width: fixedWidth(80), Now: clock.Now})
	s := g.Start("failed", 100)
	s.Add(50)
	g.Exclude("failed", 100)
	clock.Advance(250 * time.Millisecond)
	s2 := g.Start("remaining", 100)
	s2.Add(0)
	if !strings.Contains(out.String(), "0 B / 100 B") {
		t.Fatalf("failed file bytes remained in group done count: %q", out.String())
	}
	g.Stop()
}

func TestFinishLeavesOutTheResumedOffset(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	const mib = int64(1) << 20
	sink := NewBar(&out, "resume.bin", 3*mib, Options{Width: fixedWidth(80), Now: clock.Now})
	sink.Set(1 * mib)
	sink.Add(2 * mib)
	clock.Advance(2 * time.Second)
	sink.Finish()
	want := "\r\x1b[Kresume.bin   3.0 MiB in 0:02 (1.0 MiB/s)\n"
	if !strings.HasSuffix(out.String(), want) {
		t.Fatalf("the finish line counts the starting offset:\n got %q\nwant suffix %q", out.String(), want)
	}
}

func TestStopClearsAndSilencesTheSink(t *testing.T) {
	var out bytes.Buffer
	sink := NewBar(&out, "stop.bin", 1<<20, Options{Width: fixedWidth(80), Now: newFakeClock().Now})
	sink.Stop()
	if got := out.String(); got != "\r\x1b[K" {
		t.Fatalf("Stop wrote %q, want only a clear", got)
	}
	sink.Stop()
	sink.Set(1)
	sink.Add(1)
	sink.Finish()
	if got := out.String(); got != "\r\x1b[K" {
		t.Fatalf("a call after Stop wrote %q", got)
	}
}

func TestSanitize(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"plain.txt", "plain.txt"},
		{"שלום.txt", "שלום.txt"},
		{"\x1b[31mred", "?[31mred"},
		{"\x7f", "?"},
		{"\u009b", "?"},
		{"\u202e", "?"},
		{"\u2066", "?"},
		{"a\u200eb", "ab"},
		{"a\u200fb", "ab"},
		{"a\u200cb", "a\u200cb"},
		{"a\u200db", "a\u200db"},
		{"a\u202eb", "a?b"},
		{"a\u061cb", "a?b"},
		{"\xff", "?"},
		{"\t", "?"},
		{"\n", "?"},
		{"a\xffb", "a?b"},
	}
	for _, c := range cases {
		if got := Sanitize(c.in); got != c.want {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDrawnNameHasNoEscapeByte(t *testing.T) {
	var out bytes.Buffer
	sink := NewBar(&out, "evil\x1b[31m.bin", 10, Options{Width: fixedWidth(80), Now: newFakeClock().Now})
	sink.Add(0)
	if strings.Contains(out.String(), "\x1b[31m") {
		t.Fatalf("the drawn line carries the name's escape byte: %q", out.String())
	}
	if !strings.Contains(out.String(), "evil?[31m.bin") {
		t.Fatalf("the drawn line does not show the escape as ?: %q", out.String())
	}
}

func TestAddIsSafeForConcurrentUse(t *testing.T) {
	var out bytes.Buffer
	sink := NewBar(&out, "race.bin", 8*1000, Options{Width: fixedWidth(80), Now: time.Now})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				sink.Add(1)
			}
		}()
	}
	wg.Wait()
	b := sink.(*bar)
	b.mu.Lock()
	done := b.done
	b.mu.Unlock()
	if done != 8*1000 {
		t.Fatalf("done = %d, want %d", done, 8*1000)
	}
}
