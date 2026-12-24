// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"fmt"
	"log"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

func TestSummarizeOrdersBlockedFirstThenPath(t *testing.T) {
	pending, blocked, files := summarize([]climount.PendingWrite{
		{Path: "b.txt", Size: 10, Sent: 4},
		{Path: "z.txt", RetryBlocked: true, Reason: "conflict"},
		{Path: "a.txt"},
		{Path: "m.txt", RetryBlocked: true, Reason: "too large"},
	})
	if pending != 4 || blocked != 2 {
		t.Fatalf("pending=%d blocked=%d, want 4 and 2", pending, blocked)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	if want := []string{"m.txt", "z.txt", "a.txt", "b.txt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if !files[0].Blocked || files[0].Reason != "too large" || files[3].Size != 10 || files[3].Sent != 4 {
		t.Fatalf("fields lost: %+v", files)
	}
}

func TestSummarizeCapsFilesButCountsAll(t *testing.T) {
	var writes []climount.PendingWrite
	for i := 0; i < 25; i++ {
		writes = append(writes, climount.PendingWrite{Path: fmt.Sprintf("f%02d", i), RetryBlocked: i == 24})
	}
	pending, blocked, files := summarize(writes)
	if pending != 25 || blocked != 1 || len(files) != 20 {
		t.Fatalf("pending=%d blocked=%d files=%d", pending, blocked, len(files))
	}
	if files[0].Path != "f24" {
		t.Fatalf("blocked file must lead the capped list, got %q", files[0].Path)
	}
}

func TestSummarizeEmpty(t *testing.T) {
	if p, b, f := summarize(nil); p != 0 || b != 0 || len(f) != 0 {
		t.Fatalf("empty = %d %d %v", p, b, f)
	}
}

func TestNoteRingKeepsLastFiveAndLogsAll(t *testing.T) {
	var logged strings.Builder
	ring := &noteRing{logger: log.New(&logged, "", 0)}
	for i := 1; i <= 7; i++ {
		_, _ = fmt.Fprintf(ring, "note %d\n", i)
	}
	want := []string{"note 3", "note 4", "note 5", "note 6", "note 7"}
	if got := ring.Last(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Last = %v, want %v", got, want)
	}
	if !strings.Contains(logged.String(), "note 1") || !strings.Contains(logged.String(), "note 7") {
		t.Fatalf("logger missed lines: %q", logged.String())
	}
	got := ring.Last()
	got[0] = "changed"
	if ring.Last()[0] != "note 3" {
		t.Fatal("Last must return a copy")
	}
}

func TestNoteRingTrimsAndSkipsEmpty(t *testing.T) {
	ring := &noteRing{}
	_, _ = ring.Write([]byte("  \n\n  spaced  \n\t\n"))
	if got, want := ring.Last(), []string{"spaced"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Last = %q, want %q", got, want)
	}
}

func TestNoteRingReplacesControlCharsAndCapsBytes(t *testing.T) {
	ring := &noteRing{}
	_, _ = ring.Write([]byte("a\x1b[31mb\x00c"))
	if got := ring.Last()[0]; got != "a\uFFFD[31mb\uFFFDc" {
		t.Fatalf("control chars: %q", got)
	}
	_, _ = ring.Write([]byte(strings.Repeat("é", 400)))
	long := ring.Last()[1]
	if len(long) > 300 || !utf8.ValidString(long) || len(long) < 298 {
		t.Fatalf("long note %d bytes, valid=%v", len(long), utf8.ValidString(long))
	}
}

func TestUnavailableSpooledIsZero(t *testing.T) {
	if n, err := (Unavailable{}).Spooled("abc"); n != 0 || err != nil {
		t.Fatalf("Spooled = %d, %v", n, err)
	}
}

func TestSpooledInRejectsBadID(t *testing.T) {
	if _, err := spooledIn("../x"); err == nil {
		t.Fatal("path-like id accepted")
	}
}
