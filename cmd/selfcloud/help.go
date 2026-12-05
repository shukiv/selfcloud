// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// helpCommand prints the help for one word typed after `selfcloud help`.
func helpCommand(word string, stdout, stderr io.Writer) int {
	switch word {
	case "admin":
		return admin([]string{"help"}, stdout, stderr)
	case "serve":
		serve([]string{"-h"}, stdout, stdout)
		return 0
	case "migrate":
		migrate([]string{"-h"}, stdout, stdout)
		return 0
	case "healthcheck":
		healthcheck([]string{"-h"}, stdout)
		return 0
	case "fsck":
		fsckCommand([]string{"-h"}, stdout, stdout)
		return 0
	case "backup":
		backupCommand([]string{"-h"}, stdout, stdout)
		return 0
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	var helps []string
	for _, c := range remoteCommands {
		if strings.Fields(c.name)[0] == word {
			helps = append(helps, c.help)
		}
	}
	if len(helps) > 0 {
		fmt.Fprintf(stdout, "Usage of selfcloud %s:\n\n", word)
		for _, h := range helps {
			fmt.Fprint(stdout, h)
		}
		if word == "version" {
			fmt.Fprintln(stdout, "  version                        this program's version")
		}
		return 0
	}
	fmt.Fprintf(stderr, "selfcloud: %s: no such command. Run selfcloud help for the list.\n", sanitizeCommandWord(word))
	return 2
}

// sanitizeCommandWord replaces every rune that is not printable, and every bidi control that would change how the
// word reads, with '?'. An invalid UTF-8 byte is one such rune.
func sanitizeCommandWord(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || !unicode.IsPrint(r) || isBidiControl(r) {
			b.WriteByte('?')
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// isBidiControl reports whether r is one of the Unicode bidi controls that reorder how a line reads.
func isBidiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
