// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// argv starts a one-shot command's words with the shell's own connection flags.
func (s *session) argv() []string { return append([]string(nil), s.gflags...) }

// cmdGet runs files.Get for NAME.
func (s *session) cmdGet(args []string) int {
	recursive := false
	if len(args) > 0 && args[0] == "-r" {
		recursive = true
		args = args[1:]
	}
	if len(args) < 1 || len(args) > 2 {
		if recursive {
			return s.fail(exitcode.Usagef("get -r takes a directory, and a local directory to put it in"))
		}
		return s.fail(exitcode.Usagef("get takes a name, and a local destination"))
	}
	p := s.join(args[0])
	argv := s.argv()
	if recursive {
		argv = append(argv, "-r")
	}
	argv = append(argv, "--folder", s.folderID, p)
	if len(args) == 2 {
		argv = append(argv, args[1])
	}
	if !s.interactive {
		argv = append(argv, "--quiet")
	}
	return run["get"](argv, s.stdout, s.stderr)
}

// cmdPut runs files.Put for LOCAL.
func (s *session) cmdPut(args []string) int {
	recursive := false
	if len(args) > 0 && args[0] == "-r" {
		recursive = true
		args = args[1:]
	}
	if recursive {
		if len(args) != 1 {
			return s.fail(exitcode.Usagef("put -r takes one local directory"))
		}
	} else if len(args) < 1 || len(args) > 2 {
		return s.fail(exitcode.Usagef("put takes a local file, and a name"))
	}
	argv := s.argv()
	if recursive {
		argv = append(argv, "-r", args[0], s.path, "--folder", s.folderID)
	} else {
		argv = append(argv, args[0], s.path, "--folder", s.folderID)
		if len(args) == 2 {
			argv = append(argv, "--name", args[1])
		}
	}
	if !s.interactive {
		argv = append(argv, "--quiet")
	}
	return run["put"](argv, s.stdout, s.stderr)
}

// cmdMkdir runs files.Mkdir for NAME.
func (s *session) cmdMkdir(args []string) int {
	parents := false
	if len(args) > 0 && args[0] == "-p" {
		parents = true
		args = args[1:]
	}
	if len(args) != 1 {
		return s.fail(exitcode.Usagef("mkdir takes one name"))
	}
	argv := append(s.argv(), "--folder", s.folderID)
	if parents {
		argv = append(argv, "--parents")
	}
	argv = append(argv, s.join(args[0]))
	return run["mkdir"](argv, s.stdout, s.stderr)
}

// cmdRm looks every name up, asks when it must, then runs files.Rm.
func (s *session) cmdRm(args []string) int {
	yes := false
	if len(args) > 0 && args[0] == "-y" {
		yes = true
		args = args[1:]
	}
	if len(args) < 1 {
		return s.fail(exitcode.Usagef("rm takes one or more names"))
	}
	ids := make([]string, 0, len(args))
	for _, name := range args {
		entry, err := files.Lookup(context.Background(), s.c, s.folderID, s.join(name))
		if err != nil {
			return s.fail(err)
		}
		ids = append(ids, entry.ID)
	}
	if !yes {
		if !s.interactive {
			return s.fail(exitcode.Usagef("rm in a script needs -y"))
		}
		word := "items"
		if len(ids) == 1 {
			word = "item"
		}
		s.confirming = true
		answer, err := s.readLine(fmt.Sprintf("Move %d %s to the trash? [y/N] ", len(ids), word))
		s.confirming = false
		if err != nil || !confirmed(answer) {
			_, _ = fmt.Fprintln(s.stdout, "Nothing was moved.")
			return exitcode.OK
		}
	}
	argv := append(s.argv(), ids...)
	argv = append(argv, "--yes")
	return run["rm"](argv, s.stdout, s.stderr)
}

// cmdRmdir looks every name up and requires a directory, then removes them as rm does.
func (s *session) cmdRmdir(args []string) int {
	yes := false
	if len(args) > 0 && args[0] == "-y" {
		yes = true
		args = args[1:]
	}
	if len(args) < 1 {
		return s.fail(exitcode.Usagef("rmdir takes one or more names"))
	}
	ids := make([]string, 0, len(args))
	for _, name := range args {
		entry, err := files.Lookup(context.Background(), s.c, s.folderID, s.join(name))
		if err != nil {
			return s.fail(err)
		}
		if entry.Kind != "dir" {
			return s.fail(exitcode.Usagef("%s is not a directory", progress.Sanitize(name)))
		}
		ids = append(ids, entry.ID)
	}
	if !yes {
		if !s.interactive {
			return s.fail(exitcode.Usagef("rmdir in a script needs -y"))
		}
		word := "items"
		if len(ids) == 1 {
			word = "item"
		}
		s.confirming = true
		answer, err := s.readLine(fmt.Sprintf("Move %d %s to the trash? [y/N] ", len(ids), word))
		s.confirming = false
		if err != nil || !confirmed(answer) {
			_, _ = fmt.Fprintln(s.stdout, "Nothing was moved.")
			return exitcode.OK
		}
	}
	argv := append(s.argv(), ids...)
	argv = append(argv, "--yes")
	return run["rm"](argv, s.stdout, s.stderr)
}

// confirmed reports whether an answer means yes.
func confirmed(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}

// cmdMove runs files.Mv or files.Cp for FROM and TO.
func (s *session) cmdMove(copying bool, args []string) int {
	if len(args) != 2 {
		name := "mv"
		if copying {
			name = "cp"
		}
		return s.fail(exitcode.Usagef("%s takes FROM and TO", name))
	}
	fromPath := s.join(args[0])
	from, err := files.Lookup(context.Background(), s.c, s.folderID, fromPath)
	if err != nil {
		return s.fail(err)
	}
	toPath := s.join(args[1])
	argv := s.argv()
	toDir := toPath == "/"
	if !toDir {
		to, err := files.Lookup(context.Background(), s.c, s.folderID, toPath)
		switch {
		case err == nil && to.Kind == "dir":
			toDir = true
		case err == nil:
			// An existing file is a name to move or copy to, not a directory to move into.
		case !errors.Is(err, files.ErrNoSuchItem):
			return s.fail(err)
		}
	}
	if toDir {
		argv = append(argv, from.ID, toPath, "--folder", s.folderID)
	} else {
		parent := path.Dir(toPath)
		ok := parent == "/"
		if !ok {
			if pe, perr := files.Lookup(context.Background(), s.c, s.folderID, parent); perr == nil && pe.Kind == "dir" {
				ok = true
			}
		}
		if !ok {
			return s.fail(exitcode.Usagef("%s: no such directory", parent))
		}
		base := path.Base(toPath)
		if path.Dir(fromPath) == parent {
			argv = append(argv, from.ID, "--name", base)
		} else {
			argv = append(argv, from.ID, parent, "--folder", s.folderID, "--name", base)
		}
	}
	if copying {
		return run["cp"](argv, s.stdout, s.stderr)
	}
	return run["mv"](argv, s.stdout, s.stderr)
}

// cmdRename renames FROM to NEWNAME.
func (s *session) cmdRename(args []string) int {
	if len(args) != 2 {
		return s.fail(exitcode.Usagef("rename takes FROM and NEWNAME"))
	}
	if strings.Contains(args[1], "/") {
		return s.fail(exitcode.Usagef("the new name may not contain /"))
	}
	from, err := files.Lookup(context.Background(), s.c, s.folderID, s.join(args[0]))
	if err != nil {
		return s.fail(err)
	}
	argv := append(s.argv(), from.ID, "--name", args[1])
	return run["mv"](argv, s.stdout, s.stderr)
}

// cmdStat shows NAME.
func (s *session) cmdStat(args []string) int {
	if len(args) != 1 {
		return s.fail(exitcode.Usagef("stat takes one name"))
	}
	entry, err := files.Lookup(context.Background(), s.c, s.folderID, s.join(args[0]))
	if err != nil {
		return s.fail(err)
	}
	return run["stat"](append(s.argv(), entry.ID), s.stdout, s.stderr)
}

// cmdOpen signs in at ADDRESS and starts again.
func (s *session) cmdOpen(args []string) int {
	if len(args) != 1 {
		return s.fail(exitcode.Usagef("open takes one address"))
	}
	if code := run["login"](append(s.argv(), "--url", args[0]), s.stdout, s.stderr); code != exitcode.OK {
		return code
	}
	// The sign-in saved a profile; start from it, not from an old --url or profile pointer.
	s.g.URL = ""
	if s.g.Profile == "" {
		s.g.Profile = "default"
	}
	s.start()
	return exitcode.OK
}

// cmdClose signs out and starts again with no connection.
func (s *session) cmdClose() int {
	code := run["logout"](s.argv(), s.stdout, s.stderr)
	s.c = nil
	s.folderID, s.folderName = "", ""
	s.path, s.prev = "/", ""
	return code
}
