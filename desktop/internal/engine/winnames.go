// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/names"
)

const winNameLimit = 255

var winForbidden = map[rune]rune{
	'"': '\uff02', '*': '\uff0a', ':': '\uff1a', '<': '\uff1c', '>': '\uff1e', '?': '\uff1f', '|': '\uff5c',
}

const winEscape = '\u201b'

// Encode maps a server name to a Windows-visible component. names.Clean limits regular names to
// 255 UTF-8 bytes, which also bounds their encoded UTF-16 length. Oversized direct inputs use a
// deterministic display suffix; the path adapter resolves these through the parent listing.
func Encode(real string) string {
	encoded := encodeWinName(real)
	if utf16Units(encoded) <= winNameLimit {
		return encoded
	}
	sum := sha256.Sum256([]byte(real))
	suffix := "~" + hex.EncodeToString(sum[:4])
	ext := filepath.Ext(encoded)
	if len(ext) < 2 || len(ext) > 32 {
		ext = ""
	}
	base := strings.TrimSuffix(encoded, ext)
	budget := winNameLimit - utf16Units(suffix) - utf16Units(ext)
	return truncateUTF16(base, budget) + suffix + ext
}

func encodeWinName(real string) string {
	runes := []rune(real)
	reserved := isReservedDevice(real)
	var b strings.Builder
	for i, r := range runes {
		if r >= '\uff01' && r <= '\uff5e' || r == winEscape {
			b.WriteRune(winEscape)
		}
		if mapped, ok := winForbidden[r]; ok {
			r = mapped
		}
		if r == '.' && i == len(runes)-1 {
			r = '\uff0e'
		}
		if reserved && i == lastBeforeDot(real) {
			r = fullWidth(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Decode returns false for malformed or non-canonical display names. Long names shortened by
// Encode are recovered by WinFS through the directory listing, which retains their real names.
func Decode(display string) (string, bool) {
	var b strings.Builder
	runes := []rune(display)
	reservedLast := reservedDisplayLast(runes)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == winEscape {
			i++
			if i >= len(runes) || !(runes[i] >= '\uff01' && runes[i] <= '\uff5e' || runes[i] == winEscape) {
				return "", false
			}
			b.WriteRune(runes[i])
			continue
		}
		if real, ok := inverseWinRune(r); ok {
			r = real
		} else if i == reservedLast {
			r = asciiFromFullWidth(r)
		}
		b.WriteRune(r)
	}
	decoded := b.String()
	if Encode(decoded) != display {
		return "", false
	}
	if _, _, err := names.Clean(decoded); err != nil {
		return "", false
	}
	return decoded, true
}

func reservedDisplayLast(runes []rune) int {
	end := len(runes)
	for i, r := range runes {
		if r == '.' || r == '\uff0e' {
			end = i
			break
		}
	}
	if end == 0 {
		return -1
	}
	last := runes[end-1]
	if last < '\uff01' || last > '\uff5e' {
		return -1
	}
	candidate := string(runes[:end-1]) + string(asciiFromFullWidth(last))
	if isReservedDevice(candidate) {
		return end - 1
	}
	return -1
}

func asciiFromFullWidth(r rune) rune {
	if r >= '\uff01' && r <= '\uff5e' {
		return r - '\uff01' + '!'
	}
	return r
}

func inverseWinRune(r rune) (rune, bool) {
	for real, shown := range winForbidden {
		if shown == r {
			return real, true
		}
	}
	if r == '\uff0e' {
		return '.', true
	}
	return r, false
}

func isReservedDevice(name string) bool {
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9'
}

func lastBeforeDot(name string) int {
	part := strings.SplitN(name, ".", 2)[0]
	return utf8.RuneCountInString(part) - 1
}

func fullWidth(r rune) rune {
	if r >= '!' && r <= '~' {
		return r - '!' + '\uff01'
	}
	return r
}

func utf16Units(s string) int { return len(utf16.Encode([]rune(s))) }

func truncateUTF16(s string, units int) string {
	if units <= 0 {
		return ""
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		n := 1
		if r > 0xffff {
			n = 2
		}
		if used+n > units {
			break
		}
		b.WriteRune(r)
		used += n
	}
	return b.String()
}
