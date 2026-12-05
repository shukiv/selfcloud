// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestGroupKeepsItemLinesAboveItsLine(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, 2, 10, Options{Width: fixedWidth(80), Now: clock.Now})
	a := g.Start("a.txt", 5)
	clock.Advance(time.Second)
	a.Add(5)
	a.Finish()
	g.Item("sent a.txt")
	b := g.Start("b.txt", 5)
	clock.Advance(time.Second)
	b.Add(5)
	b.Finish()
	g.Finish()
	text := out.String()
	if !strings.Contains(text, "\x1b[Ksent a.txt\n") {
		t.Fatalf("the item line is not above the group's line: %q", text)
	}
	if strings.Contains(text, "sent a.txt\r") {
		t.Fatalf("an item landed inside the group's line: %q", text)
	}
	if !strings.Contains(text, "2 files, 10 B") {
		t.Fatalf("the finish line has no file count: %q", text)
	}
	if got := g.Done(); got != 2 {
		t.Fatalf("Done = %d, want 2", got)
	}
}

func TestGroupAtThirtyColumnsLeavesOutTheSpeedAndEstimate(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, 1, 1<<20, Options{Width: fixedWidth(30), Now: clock.Now})
	s := g.Start("long-file-name.bin", 1<<20)
	clock.Advance(time.Second)
	s.Add(1 << 19)
	last := drawnLines(out.String())
	if len(last) == 0 {
		t.Fatal("no group line was drawn")
	}
	line := last[len(last)-1]
	if strings.Contains(line, "ETA") || strings.Contains(line, "/s") {
		t.Fatalf("a 30-column line names a speed or estimate: %q", line)
	}
	if n := utf8.RuneCountInString(line); n > 30 {
		t.Fatalf("the line has %d runes, want at most 30: %q", n, line)
	}
}
