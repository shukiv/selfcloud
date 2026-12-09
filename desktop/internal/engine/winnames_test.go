// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/shukiv/selfcloud/internal/names"
)

func TestWinNamesMappedCharacters(t *testing.T) {
	table := []struct{ real, display string }{
		{`"`, "\uff02"}, {"*", "\uff0a"}, {":", "\uff1a"}, {"<", "\uff1c"},
		{">", "\uff1e"}, {"?", "\uff1f"}, {"|", "\uff5c"}, {"dot.", "dot\uff0e"},
	}
	for _, tc := range table {
		t.Run(fmt.Sprintf("%q", tc.real), func(t *testing.T) {
			if got := Encode(tc.real); got != tc.display {
				t.Fatalf("Encode(%q) = %q, want %q", tc.real, got, tc.display)
			}
			got, ok := Decode(tc.display)
			if !ok || got != tc.real {
				t.Fatalf("Decode(%q) = %q, %v", tc.display, got, ok)
			}
		})
	}
}

func TestWinNamesReservedDevices(t *testing.T) {
	reserved := []string{"CON", "PRN", "AUX", "NUL"}
	for _, prefix := range []string{"COM", "LPT"} {
		for n := '0'; n <= '9'; n++ {
			reserved = append(reserved, prefix+string(n))
		}
		reserved = append(reserved, prefix+"¹", prefix+"²", prefix+"³")
	}
	for _, name := range reserved {
		for _, real := range []string{name, name + ".txt", strings.ToLower(name), strings.ToLower(name) + ".txt", strings.ToUpper(name) + ".TXT"} {
			assertReservedDeviceEncoding(t, real)
		}
	}
	for _, real := range []string{"COM0", "COM0.txt", "cOm0.TxT", "LPT0", "LPT0.txt", "lPt0.TxT", "COM¹", "COM¹.txt", "cOm¹.TxT", "LPT³", "LPT³.txt", "lPt³.TxT", "CON .txt"} {
		assertReservedDeviceEncoding(t, real)
	}
}

func assertReservedDeviceEncoding(t *testing.T, real string) {
	t.Helper()
	want := []rune(real)
	want[2] = fullWidth(want[2])
	shown := string(want)
	if got := Encode(real); got != shown {
		t.Errorf("Encode(%q) = %q, want %q", real, got, shown)
	}
	if got, ok := Decode(shown); !ok || got != real {
		t.Errorf("Decode(%q) = %q, %v, want %q", shown, got, ok, real)
	}
}

func TestWinNamesEscapesEntireOutputAlphabet(t *testing.T) {
	for r := rune('\uff01'); r <= '\uff5e'; r++ {
		assertEscaped(t, string(r))
	}
	assertEscaped(t, "\u201b")
}

func assertEscaped(t *testing.T, real string) {
	t.Helper()
	shown := Encode(real)
	if !strings.HasPrefix(shown, "\u201b") {
		t.Errorf("Encode(%q) = %q, missing escape", real, shown)
	}
	if got, ok := Decode(shown); !ok || got != real {
		t.Errorf("Decode(%q) = %q, %v, want %q", shown, got, ok, real)
	}
}

func TestWinNamesDecodeRejectsNonCanonical(t *testing.T) {
	for _, display := range []string{"", "a.", "\\", "a/ b", "\u201ba", "Ａ", "CON", "NUL.txt"} {
		if got, ok := Decode(display); ok {
			t.Errorf("Decode(%q) = %q, true; want false", display, got)
		}
	}
}

func TestWinNamesUTF16Length(t *testing.T) {
	long := strings.Repeat("😀", 200)
	got := Encode(long)
	if n := len(utf16.Encode([]rune(got))); n > winNameLimit {
		t.Fatalf("encoded length = %d UTF-16 units", n)
	}
	if len(got) < 9 || got[len(got)-9] != '~' {
		t.Fatalf("shortened name %q has no ID suffix", got)
	}
	if _, err := hex.DecodeString(got[len(got)-8:]); err != nil {
		t.Fatalf("shortened name %q has a malformed ID suffix", got)
	}
	withExt := Encode(strings.Repeat("a", 300) + ".txt")
	if !strings.HasSuffix(withExt, ".txt") || !strings.Contains(withExt, "~") {
		t.Fatalf("shortened name did not preserve extension and suffix: %q", withExt)
	}
	for _, r := range got {
		if r >= 0xd800 && r <= 0xdfff {
			t.Fatalf("broken surrogate rune U+%04X", r)
		}
	}
	bmp := strings.Repeat("a", winNameLimit)
	if got := Encode(bmp); got != bmp {
		t.Fatalf("255-unit BMP name changed: length %d", len(got))
	}
}

func FuzzWinNames(f *testing.F) {
	for _, seed := range []string{"plain", `a:b.txt`, `CON`, "name.", "\uff02", "\u201b", strings.Repeat("a", 255)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		// Keep generated names in the requested ASCII plus complete output alphabet.
		alphabet := make([]rune, 0, 128+95+1+5)
		for r := rune(0); r < 128; r++ {
			alphabet = append(alphabet, r)
		}
		for r := rune('\uff01'); r <= '\uff5e'; r++ {
			alphabet = append(alphabet, r)
		}
		alphabet = append(alphabet, '\u201b', '0', '¹', '²', '³', ' ')
		var b strings.Builder
		for _, by := range []byte(input) {
			b.WriteRune(alphabet[int(by)%len(alphabet)])
		}
		name := b.String()
		clean, _, err := names.Clean(name)
		shown := Encode(name)
		if err == nil {
			for _, r := range shown {
				if strings.ContainsRune(`"*:/\\<>?|`, r) {
					t.Fatalf("encoded output contains forbidden %q", r)
				}
			}
			decoded, ok := Decode(shown)
			if !ok || decoded != clean {
				t.Fatalf("Decode(Encode(%q)) = %q, %v", clean, decoded, ok)
			}
			if utf16Units(shown) > winNameLimit {
				t.Fatalf("clean name encoded to %d UTF-16 units", utf16Units(shown))
			}
		}
		corpus := []string{"a:b", "a*b", "CON", "con", "wide\uff21", "wide\uff22", "escape\u201b", "dot."}
		seen := map[string]string{}
		for _, item := range append(corpus, name) {
			if _, _, e := names.Clean(item); e != nil {
				continue
			}
			out := Encode(item)
			if prior, exists := seen[out]; exists && prior != item {
				t.Fatalf("Encode collision: %q and %q -> %q", prior, item, out)
			}
			seen[out] = item
		}
	})
}
