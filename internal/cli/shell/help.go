// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"fmt"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// helpIntro is the first line help prints.
const helpIntro = "Commands can be shortened to any unique start (rm and rmdir must be typed in full). help COMMAND shows one command's use."

// shellForms is one form line per command and alias name.
var shellForms = map[string]string{
	"ls":      "ls [-l] [NAME...]",
	"pls":     "pls [NAME...]",
	"dir":     "dir [NAME...]",
	"pdir":    "pdir [NAME...]",
	"cd":      "cd PATH | cd .. | cd / | cd - | cd",
	"pwd":     "pwd",
	"lcd":     "lcd [DIR]",
	"lpwd":    "lpwd",
	"lls":     "lls [-l] [NAME]",
	"folders": "folders",
	"use":     "use NAME | use N",
	"get":     "get NAME [LOCAL] | get -r NAME [LOCAL_DIR]",
	"mget":    "mget GLOB...",
	"put":     "put LOCAL [NAME] | put -r LOCAL_DIR",
	"mput":    "mput GLOB...",
	"mkdir":   "mkdir [-p] NAME",
	"rm":      "rm [-y] NAME...",
	"rmdir":   "rmdir [-y] NAME...",
	"mv":      "mv FROM TO",
	"cp":      "cp FROM TO",
	"rename":  "rename FROM NEWNAME",
	"stat":    "stat NAME",
	"open":    "open ADDRESS | login ADDRESS",
	"login":   "open ADDRESS | login ADDRESS",
	"close":   "close | logout",
	"logout":  "close | logout",
	"help":    "help [COMMAND]",
	"quit":    "quit | exit | bye",
	"exit":    "quit | exit | bye",
	"bye":     "quit | exit | bye",
	"version": "version",
}

// cmdHelp prints the command list or one command's form.
func (s *session) cmdHelp(args []string) int {
	if len(args) > 1 {
		return s.fail(exitcode.Usagef("help takes one command"))
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintln(s.stdout, helpIntro)
		_, _ = fmt.Fprintln(s.stdout)
		names := commandNameList()
		for i := range names {
			names[i] = progress.Sanitize(names[i])
		}
		s.printColumns(names)
		return exitcode.OK
	}
	word, canonical, _, err := resolveCommand(args[0])
	if err != nil {
		return s.fail(err)
	}
	if canonical == "" {
		return s.fail(exitcode.Usagef("no such command: %s", progress.Sanitize(args[0])))
	}
	form, ok := shellForms[word]
	if !ok {
		form = shellForms[canonical]
	}
	_, _ = fmt.Fprintln(s.stdout, form)
	return exitcode.OK
}
