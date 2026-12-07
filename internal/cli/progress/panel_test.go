// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestPanelFrameGoldenWidths(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  string
	}{
		{80, "a -> b\n\n  x   100 B  ----------   0%\n" + strings.Repeat("-", 80) + "\n  0 / 1 files   0 B / 100 B  [----------------]   0%\n  sent 0 - skipped 0 - failed 0 - folders made 0\n  — - ETA —\n"},
		{61, "a -> b\n\n  x   100 B  ----------   0%\n" + strings.Repeat("-", 61) + "\n  0 / 1 files   0 B / 100 B  [----------------]   0%\n  sent 0 - skipped 0 - failed 0 - folders made 0\n  — - ETA —\n"},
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

func TestPanelItemIsAboveRedrawnFrameAndFinishClears(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "local -> remote", 1, 100, Options{Width: func() int { return 80 }, Height: func() int { return 24 }})
	p.Start("x", 100)
	p.Item("sent\tx\tid")
	if !strings.Contains(out.String(), "sent\tx\tid\nlocal -> remote\n") {
		t.Fatalf("item not above the redrawn frame: %q", out.String())
	}
	before := out.Len()
	p.Finish()
	if got := strings.Count(out.String(), "\x1b[2K"); got != 14 {
		t.Fatalf("clear sequence count %d, want 14", got)
	}
	if !strings.Contains(out.String()[before:], "\x1b[7A") || !strings.HasSuffix(out.String(), "\x1b[7A") {
		t.Fatalf("Finish did not clear the whole frame: %q", out.String()[before:])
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

func TestPanelStopClearsFrame(t *testing.T) {
	var out bytes.Buffer
	p := NewPanel(&out, &out, "local -> remote", 0, 0, Options{Width: func() int { return 80 }, Height: func() int { return 12 }})
	p.Show()
	p.Stop()
	if !strings.HasSuffix(out.String(), "\x1b[6A") {
		t.Fatalf("Stop left the frame or cursor displaced: %q", out.String())
	}
	if strings.Contains(out.String(), "\x1b[?25l") {
		t.Fatalf("panel hid the cursor: %q", out.String())
	}
}
