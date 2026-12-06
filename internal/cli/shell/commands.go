// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/version"
)

// refused are the commands that need an account key, or that name another program.
var refused = map[string]bool{
	"share": true, "link": true, "access": true, "account": true,
	"folder": true, "group": true, "user": true,
}

// exec runs one line. quit is true when the shell must end.
func (s *session) exec(line string) (code int, quit bool) {
	words, err := splitWords(line)
	if err != nil {
		return s.fail(err), false
	}
	if len(words) == 0 || strings.HasPrefix(words[0], "#") {
		return exitcode.OK, false
	}
	typed, args := words[0], words[1:]

	// A refused word and a local escape check the word as typed, before shortening.
	if strings.HasPrefix(typed, "!") {
		return s.fail(exitcode.Usagef("there is no local shell escape in the shell")), false
	}
	if refused[typed] {
		safe := progress.Sanitize(typed)
		return s.fail(exitcode.Usagef("%s is not in the shell; run selfcloud %s ...", safe, safe)), false
	}

	_, name, preset, err := resolveCommand(typed)
	if err != nil {
		return s.fail(err), false
	}
	if name == "" {
		return s.fail(exitcode.Usagef("no such command: %s (help lists them)", progress.Sanitize(typed))), false
	}
	args = append(append([]string(nil), preset...), args...)

	switch name {
	case "quit":
		return exitcode.OK, true
	case "help":
		code = s.cmdHelp(args)
	case "ls":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdLs(args)
	case "cd":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdCd(args)
	case "pwd":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		_, _ = fmt.Fprintln(s.stdout, s.shownPath())
		code = exitcode.OK
	case "folders":
		if err := s.needConn(); err != nil {
			return s.fail(err), false
		}
		code = s.printFolders()
	case "use":
		if err := s.needConn(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdUse(args)
	case "lcd":
		code = s.cmdLcd(args)
	case "lpwd":
		code = s.cmdLpwd()
	case "lls":
		code = s.cmdLls(args)
	case "get":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdGet(args)
	case "mget":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdMget(args)
	case "put":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdPut(args)
	case "mput":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdMput(args)
	case "mkdir":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdMkdir(args)
	case "rm":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdRm(args)
	case "rmdir":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdRmdir(args)
	case "mv":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdMove(false, args)
	case "cp":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdMove(true, args)
	case "rename":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdRename(args)
	case "stat":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		code = s.cmdStat(args)
	case "open":
		code = s.cmdOpen(args)
	case "close":
		code = s.cmdClose()
	case "version":
		_, _ = fmt.Fprintln(s.stdout, version.String())
		code = exitcode.OK
	default:
		code = s.fail(exitcode.Usagef("no such command: %s (help lists them)", progress.Sanitize(typed)))
	}
	if changingCommands[name] {
		s.dirs = nil
	}
	return code, false
}

// localZone is the time zone a long listing shows modified times in. Tests replace it.
var localZone = time.Local

// cmdLs lists the current directory, or each NAME.
func (s *session) cmdLs(args []string) int {
	long := false
	var names []string
	for _, a := range args {
		if a == "-l" {
			long = true
			continue
		}
		names = append(names, a)
	}
	if len(names) == 0 {
		entries, err := files.ReadDir(context.Background(), s.c, s.folderID, s.path)
		if err != nil {
			return s.fail(err)
		}
		return s.showEntries(entries, long)
	}
	code := exitcode.OK
	for _, name := range names {
		p := s.join(name)
		entry, err := files.Lookup(context.Background(), s.c, s.folderID, p)
		if err != nil {
			return s.fail(err)
		}
		entries := []files.Entry{entry}
		if entry.Kind == "dir" {
			if entries, err = files.ReadDir(context.Background(), s.c, s.folderID, p); err != nil {
				return s.fail(err)
			}
		}
		if len(names) > 1 {
			_, _ = fmt.Fprintf(s.stdout, "%s:\n", progress.Sanitize(name))
		}
		if code = s.showEntries(entries, long); code != 0 {
			return code
		}
	}
	return code
}

// showEntries sorts and prints one directory's items.
func (s *session) showEntries(entries []files.Entry, long bool) int {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := sortKey(entries[i].Name), sortKey(entries[j].Name)
		if a != b {
			return a < b
		}
		return entries[i].Name < entries[j].Name
	})
	if long {
		rows := make([][]string, 0, len(entries))
		for _, e := range entries {
			size := "-"
			if e.Kind != "dir" {
				size = progress.FormatBytes(e.Size)
			}
			modified := progress.Sanitize(e.Modified)
			if at, err := time.Parse(time.RFC3339, e.Modified); err == nil {
				modified = at.In(localZone).Format("2006-01-02 15:04")
			}
			rows = append(rows, []string{progress.Sanitize(e.Kind), size, modified, progress.Sanitize(e.Name)})
		}
		if err := output.Table(s.stdout, []string{"KIND", "SIZE", "MODIFIED", "NAME"}, rows); err != nil {
			return s.fail(err)
		}
		return exitcode.OK
	}
	shown := make([]string, 0, len(entries))
	for _, e := range entries {
		name := progress.Sanitize(e.Name)
		if e.Kind == "dir" {
			name += "/"
		}
		shown = append(shown, name)
	}
	s.printColumns(shown)
	return exitcode.OK
}

// printColumns writes names in columns that fit the terminal, or one per line in batch mode.
func (s *session) printColumns(names []string) {
	_, _ = io.WriteString(s.stdout, columnsText(names, s.width()))
}

// columnsText lays names out in columns that fit width, or one per line when width is 0.
func columnsText(names []string, width int) string {
	if width <= 0 || len(names) == 0 {
		var b strings.Builder
		for _, n := range names {
			b.WriteString(n)
			b.WriteByte('\n')
		}
		return b.String()
	}
	maxLen := 0
	for _, n := range names {
		if l := utf8.RuneCountInString(n); l > maxLen {
			maxLen = l
		}
	}
	cols := width / (maxLen + 2)
	if cols < 1 {
		cols = 1
	}
	if cols > len(names) {
		cols = len(names)
	}
	rows := (len(names) + cols - 1) / cols
	var out strings.Builder
	for r := 0; r < rows; r++ {
		var b strings.Builder
		for c := 0; c < cols; c++ {
			i := c*rows + r
			if i >= len(names) {
				continue
			}
			b.WriteString(names[i])
			if c < cols-1 && i+rows < len(names) {
				b.WriteString(strings.Repeat(" ", maxLen+2-utf8.RuneCountInString(names[i])))
			}
		}
		out.WriteString(b.String())
		out.WriteByte('\n')
	}
	return out.String()
}

// width is the terminal's width, or 0 when names go one per line.
func (s *session) width() int {
	if !s.interactive {
		return 0
	}
	if f, ok := s.stdout.(*os.File); ok {
		if w, _, err := termSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	return 80
}

// termSize is the terminal's width and height. Tests replace it.
var termSize = term.GetSize

// cmdCd moves to PATH.
func (s *session) cmdCd(args []string) int {
	if len(args) > 1 {
		return s.fail(exitcode.Usagef("cd takes one path"))
	}
	if len(args) == 1 && args[0] == "-" {
		next := s.prev
		if next == "" {
			next = "/"
		}
		s.prev, s.path = s.path, next
		return exitcode.OK
	}
	arg := "/"
	if len(args) == 1 {
		arg = args[0]
	}
	p := s.join(arg)
	if p != "/" {
		entry, err := files.Lookup(context.Background(), s.c, s.folderID, p)
		if err != nil {
			return s.fail(err)
		}
		if entry.Kind != "dir" {
			return s.fail(exitcode.Usagef("%s is not a directory", arg))
		}
	}
	s.prev, s.path = s.path, p
	return exitcode.OK
}

// cmdUse chooses a folder by number or by name.
func (s *session) cmdUse(args []string) int {
	if len(args) != 1 {
		return s.fail(exitcode.Usagef("use takes one folder: a name or its number"))
	}
	folders, err := files.Folders(context.Background(), s.c)
	if err != nil {
		return s.fail(err)
	}
	if n, err := strconv.Atoi(args[0]); err == nil {
		if n < 1 || n > len(folders) {
			return s.fail(exitcode.NotFoundf("no folder numbered %d", n))
		}
		s.choose(folders[n-1])
		return exitcode.OK
	}
	_, key, err := names.Clean(args[0])
	if err != nil {
		return s.fail(exitcode.Usagef("the folder name is not valid: %s", err))
	}
	var matches []files.FolderEntry
	for _, f := range folders {
		if _, k, err := names.Clean(f.Name); err == nil && k == key {
			matches = append(matches, f)
		}
	}
	switch len(matches) {
	case 0:
		return s.fail(exitcode.NotFoundf("no folder is named %s", args[0]))
	case 1:
		s.choose(matches[0])
		return exitcode.OK
	default:
		return s.fail(exitcode.Usagef("two folders are named %s: use N", args[0]))
	}
}

// cmdLcd changes this computer's working directory.
func (s *session) cmdLcd(args []string) int {
	if len(args) > 1 {
		return s.fail(exitcode.Usagef("lcd takes one directory"))
	}
	dir := ""
	if len(args) == 1 {
		dir = args[0]
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return s.fail(fmt.Errorf("the home directory is not known: %w", err))
		}
		dir = home
	}
	if err := os.Chdir(dir); err != nil {
		return s.fail(fmt.Errorf("cannot change directory to %s: %w", dir, err))
	}
	return exitcode.OK
}

// cmdLpwd prints this computer's working directory.
func (s *session) cmdLpwd() int {
	dir, err := os.Getwd()
	if err != nil {
		return s.fail(fmt.Errorf("the working directory is not known: %w", err))
	}
	_, _ = fmt.Fprintln(s.stdout, progress.Sanitize(dir))
	return exitcode.OK
}

// localEntry is one item of a local directory.
type localEntry struct {
	name    string
	dir     bool
	size    int64
	modTime string
}

// cmdLls lists a local directory.
func (s *session) cmdLls(args []string) int {
	long := false
	var names []string
	for _, a := range args {
		if a == "-l" {
			long = true
			continue
		}
		names = append(names, a)
	}
	if len(names) > 1 {
		return s.fail(exitcode.Usagef("lls takes one name"))
	}
	target := "."
	if len(names) == 1 {
		target = names[0]
	}
	info, err := os.Stat(target)
	if err != nil {
		return s.fail(fmt.Errorf("cannot read %s: %w", target, err))
	}
	var entries []localEntry
	if info.IsDir() {
		list, err := os.ReadDir(target)
		if err != nil {
			return s.fail(fmt.Errorf("cannot read %s: %w", target, err))
		}
		for _, de := range list {
			it, err := de.Info()
			if err != nil {
				continue
			}
			entries = append(entries, localEntry{name: de.Name(), dir: de.IsDir(), size: it.Size(),
				modTime: it.ModTime().Format("2006-01-02 15:04:05")})
		}
	} else {
		entries = []localEntry{{name: path.Base(target), dir: false, size: info.Size(),
			modTime: info.ModTime().Format("2006-01-02 15:04:05")}}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := sortKey(entries[i].name), sortKey(entries[j].name)
		if a != b {
			return a < b
		}
		return entries[i].name < entries[j].name
	})
	if long {
		rows := make([][]string, 0, len(entries))
		for _, e := range entries {
			rows = append(rows, []string{progress.Sanitize(e.name), strconv.FormatInt(e.size, 10), e.modTime})
		}
		if err := output.Table(s.stdout, []string{"NAME", "SIZE", "MODIFIED"}, rows); err != nil {
			return s.fail(err)
		}
		return exitcode.OK
	}
	shown := make([]string, 0, len(entries))
	for _, e := range entries {
		name := progress.Sanitize(e.name)
		if e.dir {
			name += "/"
		}
		shown = append(shown, name)
	}
	s.printColumns(shown)
	return exitcode.OK
}
