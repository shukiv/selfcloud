// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// argv starts a one-shot command's words with the shell's own connection flags.
func (s *session) argv() []string { return append([]string(nil), s.gflags...) }

// localWord puts ./ before a local name that starts with -, since the one-shot parser reads flags anywhere.
func localWord(p string) string {
	if strings.HasPrefix(p, "-") {
		return "./" + p
	}
	return p
}

// quietOutput runs write with a buffer as its stdout. A success drops the output; a failure writes it to the shell's
// stdout, so the error's own text still reaches the person.
func (s *session) quietOutput(write func(stdout io.Writer) int) int {
	var buf bytes.Buffer
	code := write(&buf)
	if code != exitcode.OK {
		_, _ = io.Copy(s.stdout, &buf)
	}
	return code
}

// movedOutput is quietOutput with the number of moved items said on success.
func (s *session) movedOutput(items int, write func(stdout io.Writer) int) int {
	var buf bytes.Buffer
	code := write(&buf)
	if code != exitcode.OK {
		_, _ = io.Copy(s.stdout, &buf)
		return code
	}
	word := "items"
	if items == 1 {
		word = "item"
	}
	_, _ = fmt.Fprintf(s.stdout, "Moved %d %s to the trash.\n", items, word)
	return code
}

// treeOutput drops the per-item machine lines of a tree transfer and passes every other line through unchanged.
type treeOutput struct {
	out     io.Writer
	buf     []byte
	verbose bool
}

func newTreeOutput(out io.Writer, verbose bool) *treeOutput {
	return &treeOutput{out: out, verbose: verbose}
}

// Write holds an incomplete line until its newline arrives, then sends it on or drops it.
func (t *treeOutput) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		if err := t.emit(t.buf[:i+1]); err != nil {
			return len(p), err
		}
		t.buf = t.buf[i+1:]
	}
}

// Close sends a last line that has no newline.
func (t *treeOutput) Close() error {
	if len(t.buf) == 0 {
		return nil
	}
	line := t.buf
	t.buf = nil
	return t.emit(line)
}

func (t *treeOutput) emit(line []byte) error {
	if !t.verbose {
		for _, prefix := range [][]byte{[]byte("made\t"), []byte("sent\t"), []byte("got\t")} {
			if bytes.HasPrefix(line, prefix) {
				return nil
			}
		}
	}
	_, err := t.out.Write(line)
	return err
}

// cmdGet runs files.Get for NAME. A tree's machine lines are filtered; a single file is quiet on success.
func (s *session) cmdGet(args []string) int {
	if hasRecursive(args) {
		out := newTreeOutput(s.stdout, hasFlag(args, "--verbose", "-v"))
		defer func() { _ = out.Close() }()
		return s.cmdGetTo(args, out)
	}
	return s.quietOutput(func(stdout io.Writer) int { return s.cmdGetTo(args, stdout) })
}

// cmdGetTo runs files.Get with stdout as its standard output.
func (s *session) cmdGetTo(args []string, stdout io.Writer) int {
	verbose := hasFlag(args, "--verbose", "-v")
	args = withoutFlag(args, "--verbose", "-v")
	recursive := false
	if hasRecursive(args) {
		recursive = true
		args = withoutFirstFlag(args, "-r")
	}
	if len(args) < 1 || len(args) > 2 {
		if recursive {
			return s.fail(exitcode.Usagef("get -r takes a directory, and a local directory to put it in"))
		}
		return s.fail(exitcode.Usagef("get takes a name, and a local destination"))
	}
	p := s.join(args[0])
	argv := s.argv()
	if verbose {
		argv = append(argv, "--verbose")
	}
	if recursive {
		argv = append(argv, "-r")
	}
	argv = append(argv, "--folder", s.folderID, p)
	if len(args) == 2 {
		argv = append(argv, localWord(args[1]))
	}
	if !s.interactive {
		argv = append(argv, "--quiet")
	}
	return run["get"](argv, stdout, s.stderr)
}

// cmdPut runs files.Put for LOCAL. A tree's machine lines are filtered; a single file is quiet on success.
func (s *session) cmdPut(args []string) int {
	if hasRecursive(args) {
		out := newTreeOutput(s.stdout, hasFlag(args, "--verbose", "-v"))
		defer func() { _ = out.Close() }()
		return s.cmdPutTo(args, out)
	}
	return s.quietOutput(func(stdout io.Writer) int { return s.cmdPutTo(args, stdout) })
}

// cmdPutTo runs files.Put with stdout as its standard output.
func (s *session) cmdPutTo(args []string, stdout io.Writer) int {
	verbose := hasFlag(args, "--verbose", "-v")
	args = withoutFlag(args, "--verbose", "-v")
	bwlimit := ""
	bwlimitSet := false
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "--bwlimit=") {
			if bwlimitSet {
				return s.fail(exitcode.Usagef("--bwlimit may be given once"))
			}
			bwlimitSet = true
			bwlimit = strings.TrimPrefix(args[i], "--bwlimit=")
			args = append(args[:i], args[i+1:]...)
			i--
			continue
		}
		if args[i] == "--bwlimit" {
			if bwlimitSet || i+1 >= len(args) {
				return s.fail(exitcode.Usagef("put --bwlimit takes a rate, such as 2M"))
			}
			bwlimitSet = true
			bwlimit = args[i+1]
			args = append(args[:i], args[i+2:]...)
			i--
		}
	}
	recursive := false
	if hasRecursive(args) {
		recursive = true
		args = withoutFirstFlag(args, "-r")
	}
	if recursive {
		if len(args) != 1 {
			return s.fail(exitcode.Usagef("put -r takes one local directory"))
		}
	} else if len(args) < 1 || len(args) > 2 {
		return s.fail(exitcode.Usagef("put takes a local file, and a name"))
	}
	argv := s.argv()
	if bwlimitSet {
		argv = append(argv, "--bwlimit", bwlimit)
	}
	if verbose {
		argv = append(argv, "--verbose")
	}
	if recursive {
		argv = append(argv, "-r", localWord(args[0]), s.path, "--folder", s.folderID)
	} else {
		argv = append(argv, localWord(args[0]), s.path, "--folder", s.folderID)
		if len(args) == 2 {
			argv = append(argv, "--name="+args[1])
		}
	}
	if !s.interactive {
		argv = append(argv, "--quiet")
	}
	return run["put"](argv, stdout, s.stderr)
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
	return s.quietOutput(func(stdout io.Writer) int { return run["mkdir"](argv, stdout, s.stderr) })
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
	return s.movedOutput(len(ids), func(stdout io.Writer) int { return run["rm"](argv, stdout, s.stderr) })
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
	return s.movedOutput(len(ids), func(stdout io.Writer) int { return run["rm"](argv, stdout, s.stderr) })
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
			argv = append(argv, from.ID, "--name="+base)
		} else {
			argv = append(argv, from.ID, parent, "--folder", s.folderID, "--name="+base)
		}
	}
	if copying {
		return s.quietOutput(func(stdout io.Writer) int { return run["cp"](argv, stdout, s.stderr) })
	}
	return s.quietOutput(func(stdout io.Writer) int { return run["mv"](argv, stdout, s.stderr) })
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
	argv := append(s.argv(), from.ID, "--name="+args[1])
	return s.quietOutput(func(stdout io.Writer) int { return run["mv"](argv, stdout, s.stderr) })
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
	if strings.TrimSpace(os.Getenv("SELFCLOUD_TOKEN")) != "" || strings.TrimSpace(os.Getenv("SELFCLOUD_URL")) != "" {
		return s.fail(exitcode.Usagef("open cannot change the server while SELFCLOUD_URL or SELFCLOUD_TOKEN is set; unset them and start the shell again"))
	}
	profile := s.g.Profile
	if profile == "" {
		profile = "default"
	}
	if code := run["login"](append(s.argv(), "--url", args[0]), s.stdout, s.stderr); code != exitcode.OK {
		return code
	}
	// The sign-in saved a profile; start from it, not from an old --url or profile pointer.
	s.g.URL = ""
	s.g.TokenFile = ""
	s.g.Profile = profile
	s.gflags = append(withoutConnectionFlags(s.gflags), "--profile", profile)
	s.start()
	return exitcode.OK
}

// withoutConnectionFlags removes connection overrides and their values from shell-start arguments.
func withoutConnectionFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			out = append(out, arg)
			continue
		}
		name := arg
		if before, _, ok := strings.Cut(arg, "="); ok {
			name = before
		}
		name = strings.TrimLeft(name, "-")
		switch name {
		case "url", "token-file", "profile":
			if !strings.Contains(arg, "=") && i+1 < len(args) {
				i++
			}
		default:
			out = append(out, arg)
		}
	}
	return out
}

// cmdClose signs out and starts again with no connection.
func (s *session) cmdClose() int {
	code := run["logout"](s.argv(), s.stdout, s.stderr)
	s.c = nil
	s.folderID, s.folderName = "", ""
	s.path, s.prev = "/", ""
	return code
}

func hasFlag(args []string, names ...string) bool {
	for _, a := range args {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}
func withoutFlag(args []string, names ...string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		drop := false
		for _, n := range names {
			if a == n {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, a)
		}
	}
	return out
}

func hasRecursive(args []string) bool {
	for _, arg := range args {
		if arg == "-r" {
			return true
		}
	}
	return false
}

func withoutFirstFlag(args []string, name string) []string {
	for i, arg := range args {
		if arg == name {
			return append(args[:i:i], args[i+1:]...)
		}
	}
	return args
}
