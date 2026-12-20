// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/progress"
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
	case "release":
		fmt.Fprint(stdout, releaseHelp)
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

// sanitizeCommandWord replaces every rune that is not printable, every invalid UTF-8 byte and the bidi controls with a
// question mark, as the progress package does for a transfer's names.
func sanitizeCommandWord(s string) string { return progress.Sanitize(s) }
