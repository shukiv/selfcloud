// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPanelFrameGoldenWidths(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  string
	}{
		{80, "a -> b\n\n  x     0 B / 100 B  ----------   0%\n" + strings.Repeat("-", 79) + "\n  0 / 1 files   0 B / 100 B  [----------------]   0%\n  sent 0 - skipped 0 - failed 0 - folders made 0\n  - - ETA -\n"},
		{61, "a -> b\n\n  x     0 B / 100 B   0%\n" + strings.Repeat("-", 60) + "\n  0 / 1 files   0 B / 100 B   0%\n  sent 0 - skipped 0 - failed 0 - folders made 0\n  - - ETA -\n"},
		{120, "a -> b\n\n  x     0 B / 100 B  ----------   0%\n" + strings.Repeat("-", 119) + "\n  0 / 1 files   0 B / 100 B  [----------------]   0%\n  sent 0 - skipped 0 - failed 0 - folders made 0\n  - - ETA -\n"},
	} {
		var out bytes.Buffer
		p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return tc.width }, Height: func() int { return 24 }})
		p.Start("x", 100)
		if got := out.String(); got != tc.want {
			t.Errorf("width %d frame = %q, want %q", tc.width, got, tc.want)
		}
		p.Stop()
	}
}

func TestPanelResumeNoteAndAlignedBytePairs(t *testing.T) {
	for _, width := range []int{80, 61, 120} {
		var out bytes.Buffer
		clock := newFakeClock()
		p := NewPanel(&out, &out, "a -> b", 1, 47_400_000_000, Options{Width: func() int { return width }, Height: func() int { return 24 }, Now: clock.Now})
		s := p.Start("Videos/a-long-name.mp4", 47_400_000_000)
		clock.Advance(250 * time.Millisecond)
		s.Set(1_400_000_000)
		frames := strings.Split(out.String(), "\x1b[7A\x1b[J")
		row := strings.Split(frames[len(frames)-1], "\n")[2]
		if width == 61 {
			if !strings.Contains(row, "1.3 GiB / 44.1 GiB") || strings.Contains(row, "----------") {
				t.Errorf("width %d did not drop the bar while keeping the byte pair: %q", width, row)
			}
		} else if !strings.Contains(row, "1.3 GiB / 44.1 GiB") {
			t.Errorf("width %d row omitted done/size: %q", width, row)
		}
		p.Stop()
	}
	var out bytes.Buffer
	clock := newFakeClock()
	p := NewPanel(&out, &out, "a -> b", 1, 1000, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: clock.Now})
	s := p.Start("resume.bin", 1000)
	clock.Advance(250 * time.Millisecond)
	s.Set(512)
	clock.Advance(250 * time.Millisecond)
	s.(Noter).Note("going on from 512 B")
	if !strings.Contains(out.String(), "resume.bin: going on from 512 B") {
		t.Fatalf("resume note missing: %q", out.String())
	}
	clock.Advance(250 * time.Millisecond)
	s.Add(1)
	if strings.Contains(out.String()[strings.LastIndex(out.String(), "a -> b"):], "going on from") {
		t.Fatalf("resume note survived the next Add: %q", out.String())
	}
	p.Stop()
}

func TestPanelItemIsAboveRedrawnFrameAndFinishClears(t *testing.T) {
	var out bytes.Buffer
	clock := newFakeClock()
	p := NewPanel(&out, &out, "local -> remote", 1, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: clock.Now})
	p.Start("x", 100)
	clock.Advance(250 * time.Millisecond)
	p.Item("sent\tx\tid")
	if !strings.Contains(out.String(), "sent\tx\tid\nlocal -> remote\n") {
		t.Fatalf("item not above the redrawn frame: %q", out.String())
	}
	before := out.Len()
	p.Finish()
	if got := strings.Count(out.String(), "\x1b[J"); got != 2 {
		t.Fatalf("clear sequence count %d, want 2", got)
	}
	if !strings.Contains(out.String()[before:], "\x1b[7A\x1b[J") || !strings.HasSuffix(out.String(), "\x1b[7A\x1b[J") {
		t.Fatalf("Finish did not clear the whole frame: %q", out.String()[before:])
	}
}

func TestPanelThrottledNoteRedrawsWithoutFurtherProgress(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }})
	s := p.Start("x", 100)
	time.Sleep(100 * time.Millisecond)
	s.(Noter).Note("waiting 30 s: server busy")
	time.Sleep(300 * time.Millisecond)
	p.mu.Lock()
	got := out.String()
	p.mu.Unlock()
	if !strings.Contains(got, "waiting 30 s: server busy") {
		t.Fatalf("throttled note was not redrawn: %q", got)
	}
	p.Stop()
}

func TestPanelThrottledItemRestoresFrameWithoutFurtherProgress(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }})
	p.Start("x", 100)
	time.Sleep(100 * time.Millisecond)
	p.Item("failed\tx\terror")
	time.Sleep(300 * time.Millisecond)
	p.mu.Lock()
	got := out.String()
	p.mu.Unlock()
	if strings.Count(got, "a -> b") < 2 {
		t.Fatalf("throttled item left the frame cleared: %q", got)
	}
	p.Stop()
}

func TestPanelEndCancelsPendingThrottledRedraw(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }})
	s := p.Start("x", 100)
	time.Sleep(100 * time.Millisecond)
	s.(Noter).Note("waiting")
	p.Finish()
	p.mu.Lock()
	final := out.String()
	p.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	p.mu.Lock()
	got := out.String()
	p.mu.Unlock()
	if got != final {
		t.Fatalf("bytes written after End: final %q, later %q", final, got)
	}
}

func TestPanelMiddleShorteningAndDisplayWidth(t *testing.T) {
	name := strings.Repeat("א", 300) + "界e\u0301.txt"
	short := shortenDisplay(Sanitize(name), 20)
	if displayWidth(short) > 20 || !strings.Contains(short, "…") {
		t.Fatalf("shortened name width=%d text=%q", displayWidth(short), short)
	}
	if got := Sanitize("\x1b[2J\r\b\u202e\u2066\u0085"); strings.ContainsAny(got, "\x1b\r\b") || strings.Contains(got, "\u202e") || strings.Contains(got, "\u2066") || strings.Contains(got, "\u0085") {
		t.Fatalf("unsafe text survived: %q", got)
	}
}

func TestPanelCJKNameUsesAllAvailableCellsAt61Columns(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return 61 }, Height: func() int { return 24 }})
	p.Start(strings.Repeat("写真ファイル", 8), 100)
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if strings.Contains(line, "写真") && displayWidth(line) != 60 {
			t.Fatalf("CJK line width is %d, want 60: %q", displayWidth(line), line)
		}
	}
	p.Stop()
}

func TestPanelRedrawsAtMostFourTimesPerSecondAndResizeFallsBack(t *testing.T) {
	clock := newFakeClock()
	width := 80
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 1, 10, Options{Width: func() int { return width }, Height: func() int { return 24 }, Now: clock.Now})
	s := p.Start("x", 10)
	initial := strings.Count(out.String(), "a -> b")
	for i := 0; i < 2; i++ {
		clock.Advance(100 * time.Millisecond)
		s.Add(1)
	}
	if got := strings.Count(out.String(), "a -> b"); got != initial {
		t.Fatalf("redrew before 250ms: %d frames", got)
	}
	clock.Advance(50 * time.Millisecond)
	s.Add(1)
	if got := strings.Count(out.String(), "a -> b"); got != initial+1 {
		t.Fatalf("redraw count %d, want %d", got, initial+1)
	}
	width = 50
	clock.Advance(time.Second)
	s.Add(1)
	if !strings.Contains(out.String(), "files") {
		t.Fatal("narrow resize did not switch to the one-line group")
	}
	if strings.Contains(out.String()[len(out.String())-20:], "a -> b") {
		t.Fatal("narrow resize left a panel frame")
	}
	p.Stop()
}

func TestPanelKeepsWaitNoteOnItsFile(t *testing.T) {
	var out bytes.Buffer
	clock := newFakeClock()
	p := NewPanel(&out, &out, "a -> b", 2, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: clock.Now})
	a := p.Start("a", 50)
	b := p.Start("b", 50)
	if n, ok := b.(Noter); ok {
		n.Note("waiting for the server")
	} else {
		t.Fatal("panel sink has no note support")
	}
	clock.Advance(300 * time.Millisecond)
	a.Add(10)
	if !strings.Contains(out.String(), "b: waiting for the server") {
		t.Fatalf("a's progress erased b's wait: %q", out.String())
	}
	p.Stop()
}

func TestPanelFallbackDoesNotResumePanelDrawing(t *testing.T) {
	width := 80
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 2, 100, Options{Width: func() int { return width }, Height: func() int { return 24 }})
	a := p.Start("a", 50)
	width = 50
	a.Add(5)
	width = 80
	a.Add(5)
	if got := strings.Count(out.String(), "a -> b"); got != 1 {
		t.Fatalf("panel redrew after fallback: %d initial headers", got)
	}
	p.Stop()
}

func TestPanelFallbackExcludeIsSafeWithConcurrentAdds(t *testing.T) {
	width := 80
	clock := newFakeClock()
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 5, 500, Options{Width: func() int { return width }, Height: func() int { return 24 }, Now: clock.Now})
	sinks := make([]Sink, 4)
	for i := range sinks {
		sinks[i] = p.Start(fmt.Sprintf("file-%d", i), 100)
	}
	width = 50
	clock.Advance(250 * time.Millisecond)
	sinks[0].Add(1) // Switch to the fallback with in-flight progress already recorded.

	var wg sync.WaitGroup
	for index, sink := range sinks {
		adds := 100
		if index == 0 {
			adds = 99 // The first sink already has one byte from the fallback transition.
		}
		wg.Add(1)
		go func(sink Sink, adds int) {
			defer wg.Done()
			for i := 0; i < adds; i++ {
				sink.Add(1)
			}
		}(sink, adds)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		p.Exclude("not-started", 100)
		p.Exclude("file-0", 100)
	}()
	wg.Wait()

	p.mu.Lock()
	g := p.fallback
	p.mu.Unlock()
	if g == nil {
		t.Fatal("panel did not create fallback")
	}
	clock.Advance(250 * time.Millisecond)
	g.mu.Lock()
	if g.done > g.total {
		g.mu.Unlock()
		t.Fatalf("fallback done %d exceeds total %d", g.done, g.total)
	}
	g.drawLocked()
	got := out.String()
	g.mu.Unlock()
	if !strings.Contains(got, "300 B / 300 B") {
		t.Fatalf("fallback line does not show excluded totals: %q", got)
	}
	p.Stop()
}

func TestFormatETA(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    string
	}{{9, "9 s"}, {60, "1 min"}, {3599, "59 min"}, {3600, "1 h"}, {3660, "1 h 1 min"}} {
		if got := formatETA(tc.seconds); got != tc.want {
			t.Errorf("formatETA(%d) = %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

func TestPanelExcludeAdjustsByteTotal(t *testing.T) {
	var out bytes.Buffer
	clock := newFakeClock()
	p := NewPanel(&out, &out, "a -> b", 2, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: clock.Now})
	p.Show()
	p.Exclude("file", 40)
	clock.Advance(300 * time.Millisecond)
	p.Counts(0, 0, 0, 0)
	if !strings.Contains(out.String(), "0 B / 60 B") {
		t.Fatalf("excluded bytes remain in panel total: %q", out.String())
	}
	p.Stop()
}

func TestPanelShowsBandwidthLimit(t *testing.T) {
	var out bytes.Buffer
	clock := newFakeClock()
	p := NewPanel(&out, &out, "a -> b", 1, 100, Options{Width: func() int { return 100 },
		Height: func() int { return 24 }, Now: clock.Now, Limit: 2 << 20})
	p.Show()
	if !strings.Contains(out.String(), "limit 2.0 MiB/s") {
		t.Fatalf("panel omits bandwidth limit: %q", out.String())
	}
	p.Stop()
}

func TestPanelExcludeRemovesFailedFilesMovedBytes(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	p := NewPanel(&out, &out, "a -> b", 2, 200, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: clock.Now})
	s := p.Start("failed", 100)
	s.Add(50)
	p.Exclude("failed", 100)
	clock.Advance(300 * time.Millisecond)
	p.Counts(0, 0, 0, 0)
	if !strings.Contains(out.String(), "0 B / 100 B") {
		t.Fatalf("failed file bytes remained in panel done count: %q", out.String())
	}
	p.Stop()
}

func BenchmarkPanelAdd100k(b *testing.B) {
	for n := 0; n < b.N; n++ {
		p := NewPanel(io.Discard, io.Discard, "a -> b", 1, 100000, Options{Width: func() int { return 80 }, Height: func() int { return 24 }, Now: func() time.Time { return time.Unix(1, 0) }})
		s := p.Start("x", 100000)
		for i := 0; i < 100000; i++ {
			s.Add(1)
		}
		p.Stop()
	}
}

func TestPanelStopClearsFrame(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "local -> remote", 0, 0, Options{Width: func() int { return 80 }, Height: func() int { return 12 }})
	p.Show()
	p.Stop()
	if !strings.HasSuffix(out.String(), "\x1b[6A\x1b[J") {
		t.Fatalf("Stop left the frame or cursor displaced: %q", out.String())
	}
	if strings.Contains(out.String(), "\x1b[?25l") {
		t.Fatalf("panel hid the cursor: %q", out.String())
	}
}
