// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/id"
)

// withPrefix returns a valid node id whose random part starts with prefix (8 characters), using src for the rest.
func withPrefix(prefix, src string) string {
	rest := strings.TrimPrefix(src, "nod_")
	return "nod_" + prefix + rest[8:]
}

// TestLongNamesAreCutToFit: a name over 255 bytes is cut on a rune boundary, keeps a plausible extension, and carries
// eight id characters, so the same name always gives the same shown name.
func TestLongNamesAreCutToFit(t *testing.T) {
	ascii := Node{ID: id.New("nod"), Name: strings.Repeat("x", 296) + ".txt"}
	got := assignNames([]Node{ascii})[ascii.ID]
	if len(got) > maxNameBytes {
		t.Fatalf("ASCII name is %d bytes: %q", len(got), got)
	}
	if want := "~" + idPart(ascii.ID)[:8] + ".txt"; !strings.HasSuffix(got, want) {
		t.Fatalf("ASCII name %q does not end with %q", got, want)
	}

	hebrew := Node{ID: id.New("nod"), Name: strings.Repeat("א", 200) + ".txt"}
	got = assignNames([]Node{hebrew})[hebrew.ID]
	if len(got) > maxNameBytes || !utf8.ValidString(got) {
		t.Fatalf("Hebrew name is not valid UTF-8 within the limit: %q", got)
	}
	if !strings.HasSuffix(got, ".txt") {
		t.Fatalf("Hebrew name lost its extension: %q", got)
	}
	if again := assignNames([]Node{hebrew})[hebrew.ID]; again != got {
		t.Fatalf("same name shown as %q then %q", got, again)
	}
}

// TestTruncatedNameAvoidsARealSibling: a real name is placed first even when its node id sorts later, so a truncated
// name that would equal it takes nine id characters.
func TestTruncatedNameAvoidsARealSibling(t *testing.T) {
	src := id.New("nod")
	long := Node{ID: withPrefix("abcdefgh", src), Name: strings.Repeat("x", 296) + ".txt"}
	// The truncated name with eight id characters is the real sibling's name.
	realName := buildName(strings.Repeat("x", 296), idPart(long.ID)[:8], ".txt")
	real := Node{ID: withPrefix("zzzzzzzz", src), Name: realName}

	shown := assignNames([]Node{long, real})
	if shown[real.ID] != realName {
		t.Fatalf("real sibling shown as %q, want %q", shown[real.ID], realName)
	}
	want := "~" + idPart(long.ID)[:9] + ".txt"
	if !strings.HasSuffix(shown[long.ID], want) {
		t.Fatalf("truncated sibling shown as %q, want the suffix %q", shown[long.ID], want)
	}
}

// TestTwoTruncatedNamesStayUnique: two names that share the first eight id characters still get different shown
// names, in id order.
func TestTwoTruncatedNamesStayUnique(t *testing.T) {
	tail1, tail2 := id.New("nod"), id.New("nod")
	first := Node{ID: withPrefix("abcdefgh", tail1), Name: strings.Repeat("x", 296) + ".txt"}
	second := Node{ID: withPrefix("abcdefgh", tail2), Name: strings.Repeat("x", 296) + ".txt"}
	if first.ID == second.ID {
		t.Fatal("the two test ids are the same")
	}
	shown := assignNames([]Node{first, second})
	if shown[first.ID] == shown[second.ID] {
		t.Fatalf("both are shown as %q", shown[first.ID])
	}
}

// TestDuplicateRealNameInShared: of two shared roots with one name, the lower node id keeps it and the other takes the
// suffix.
func TestDuplicateRealNameInShared(t *testing.T) {
	src := id.New("nod")
	low := Node{ID: withPrefix("aaaaaaaa", src), Name: "a.txt"}
	high := Node{ID: withPrefix("zzzzzzzz", src), Name: "a.txt"}
	shown := assignNames([]Node{high, low})
	if shown[low.ID] != "a.txt" {
		t.Fatalf("lower id shown as %q, want a.txt", shown[low.ID])
	}
	if want := "a~" + idPart(high.ID)[:8] + ".txt"; shown[high.ID] != want {
		t.Fatalf("higher id shown as %q, want %q", shown[high.ID], want)
	}
}

// TestNamesThatCannotBeShown: the names and ids the mount leaves out are recognized.
func TestNamesThatCannotBeShown(t *testing.T) {
	good := id.New("nod")
	for _, name := range []string{"", ".", "..", "a/b", "a\x00b"} {
		if leftOutReason(Node{ID: good, Name: name}) == "" {
			t.Errorf("name %q was not left out", name)
		}
	}
	if reason := leftOutReason(Node{ID: "nod_bad", Name: "a.txt"}); reason == "" {
		t.Error("a bad node id was not left out")
	}
	if reason := leftOutReason(Node{ID: good, Name: "a.txt"}); reason != "" {
		t.Errorf("a good name was left out: %s", reason)
	}
}
