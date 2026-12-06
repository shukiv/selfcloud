// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"strings"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// splitWords splits a shell line into words. Spaces and tabs separate words. A single-quoted word is
// literal. A double-quoted word keeps its spaces and honours \" and \\. Outside quotes a backslash
// escapes the next character. Two quotes make an empty word. There are no variables and no globbing.
func splitWords(line string) ([]string, error) {
	var words []string
	var cur strings.Builder
	started := false
	inSingle, inDouble, escaped := false, false, false
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		i += size
		if escaped {
			cur.WriteRune(r)
			started = true
			escaped = false
			continue
		}
		switch {
		case inSingle:
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
				started = true
			}
		case inDouble:
			switch r {
			case '"':
				inDouble = false
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
				started = true
			}
		default:
			switch r {
			case ' ', '\t':
				if started {
					words = append(words, cur.String())
					cur.Reset()
					started = false
				}
			case '\'':
				inSingle = true
				started = true
			case '"':
				inDouble = true
				started = true
			case '\\':
				escaped = true
				started = true
			default:
				cur.WriteRune(r)
				started = true
			}
		}
	}
	if inSingle || inDouble {
		return nil, exitcode.Usagef("unterminated quote")
	}
	if escaped {
		return nil, exitcode.Usagef("nothing after \\")
	}
	if started {
		words = append(words, cur.String())
	}
	return words, nil
}
