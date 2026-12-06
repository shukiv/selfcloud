// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"fmt"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// shellHelp lists one line per shell command.
var shellHelp = []struct{ name, form string }{
	{"ls", "ls [-l] [NAME...]"},
	{"cd", "cd PATH | cd .. | cd / | cd - | cd"},
	{"pwd", "pwd"},
	{"lcd", "lcd [DIR]"},
	{"lpwd", "lpwd"},
	{"lls", "lls [-l] [NAME]"},
	{"folders", "folders"},
	{"use", "use NAME | use N"},
	{"get", "get NAME [LOCAL] | get -r NAME [LOCAL_DIR]"},
	{"put", "put LOCAL [NAME] | put -r LOCAL_DIR"},
	{"mkdir", "mkdir [-p] NAME"},
	{"rm", "rm [-y] NAME..."},
	{"mv", "mv FROM TO"},
	{"cp", "cp FROM TO"},
	{"rename", "rename FROM NEWNAME"},
	{"stat", "stat NAME"},
	{"open", "open ADDRESS | login ADDRESS"},
	{"close", "close | logout"},
	{"help", "help [COMMAND]"},
	{"quit", "quit | exit | bye"},
}

// cmdHelp prints the command list or one command's form.
func (s *session) cmdHelp(args []string) int {
	if len(args) > 1 {
		return s.fail(exitcode.Usagef("help takes one command"))
	}
	if len(args) == 0 {
		for _, h := range shellHelp {
			_, _ = fmt.Fprintf(s.stdout, "%s\n", h.form)
		}
		return exitcode.OK
	}
	want := args[0]
	switch want {
	case "login":
		want = "open"
	case "logout":
		want = "close"
	case "exit", "bye":
		want = "quit"
	}
	for _, h := range shellHelp {
		if h.name == want {
			_, _ = fmt.Fprintln(s.stdout, h.form)
			return exitcode.OK
		}
	}
	return s.fail(exitcode.Usagef("no such command: %s", args[0]))
}
