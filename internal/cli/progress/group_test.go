// SPDX-License-Identifier: AGPL-3.0-or-later

package progress

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestGroupKeepsItemLinesOnStandardOutput(t *testing.T) {
	clock := newFakeClock()
	var progressOut, stdout bytes.Buffer
	g := NewGroup(&progressOut, &stdout, 2, 10, Options{Width: fixedWidth(80), Now: clock.Now})
	a := g.Start("a.txt", 5)
	clock.Advance(time.Second)
	a.Add(5)
	a.Finish()
	g.Item("sent a.txt")
	b := g.Start("b.txt", 5)
	clock.Advance(time.Second)
	b.Add(5)
	b.Finish()
	g.Item("sent b.txt")
	g.Finish()
	if got, want := stdout.String(), "sent a.txt\nsent b.txt\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	text := progressOut.String()
	if strings.Contains(text, "sent a.txt") || strings.Contains(text, "sent b.txt") {
		t.Fatalf("an item line landed on the progress writer: %q", text)
	}
	if !strings.Contains(text, "\r") || !strings.HasSuffix(text, "\r\x1b[K") {
		t.Fatalf("the progress line was not drawn and cleared: %q", text)
	}
	if strings.Contains(text, "files:") {
		t.Fatalf("the group printed a summary of its own: %q", text)
	}
	if got := g.Done(); got != 2 {
		t.Fatalf("Done = %d, want 2", got)
	}
}

// TestGroupSinkNoteReplacesTheSpeedAndTime: the sink a group hands out shows a note in place of the group line's speed
// and estimate, and its next Add puts them back.
func TestGroupSinkNoteReplacesTheSpeedAndTime(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, &out, 1, 10, Options{Width: fixedWidth(80), Now: clock.Now})
	s := g.Start("note.bin", 10)
	noter, ok := s.(Noter)
	if !ok {
		t.Fatal("the group's per-file sink is not a Noter")
	}
	noter.Note("waiting for the server's upload limit, 23 s")
	if !strings.Contains(out.String(), "waiting for the server's upload limit, 23 s") {
		t.Fatalf("the group does not show the note: %q", out.String())
	}
	s.Add(1)
	lines := drawnLines(out.String())
	if strings.Contains(lines[len(lines)-1], "waiting for the server's upload limit") {
		t.Fatalf("the note is still shown after an Add: %q", out.String())
	}
	if !strings.Contains(lines[len(lines)-1], "ETA") {
		t.Fatalf("the speed and estimate did not come back: %q", out.String())
	}
}

func TestGroupAtThirtyColumnsLeavesOutTheSpeedAndEstimate(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, &out, 1, 1<<20, Options{Width: fixedWidth(30), Now: clock.Now})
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

func TestGroupLineShowsCurrentFilePercentAfterItsName(t *testing.T) {
	clock := newFakeClock()
	var out bytes.Buffer
	g := NewGroup(&out, &out, 2, 1000, Options{Width: fixedWidth(100), Now: clock.Now})
	s := g.Start("Videos/Apoc….mp4", 100)
	clock.Advance(time.Second)
	s.Set(3)
	line := drawnLines(out.String())
	if len(line) == 0 || !strings.Contains(line[len(line)-1], "Videos/Apoc….mp4 3%  0/2 files  0%") {
		t.Fatalf("group line omits current file percent: %q", out.String())
	}
	g.Finish()
}
