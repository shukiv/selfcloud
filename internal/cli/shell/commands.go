// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"context"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/names"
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
	name, args := words[0], words[1:]
	switch name {
	case "quit", "exit", "bye":
		return exitcode.OK, true
	case "help":
		return s.cmdHelp(args), false
	case "ls":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdLs(args), false
	case "cd":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdCd(args), false
	case "pwd":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		_, _ = fmt.Fprintln(s.stdout, s.shownPath())
		return exitcode.OK, false
	case "folders":
		if err := s.needConn(); err != nil {
			return s.fail(err), false
		}
		return s.printFolders(), false
	case "use":
		if err := s.needConn(); err != nil {
			return s.fail(err), false
		}
		return s.cmdUse(args), false
	case "lcd":
		return s.cmdLcd(args), false
	case "lpwd":
		return s.cmdLpwd(), false
	case "lls":
		return s.cmdLls(args), false
	case "get":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdGet(args), false
	case "put":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdPut(args), false
	case "mkdir":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdMkdir(args), false
	case "rm":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdRm(args), false
	case "mv":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdMove(false, args), false
	case "cp":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdMove(true, args), false
	case "rename":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdRename(args), false
	case "stat":
		if err := s.needFolder(); err != nil {
			return s.fail(err), false
		}
		return s.cmdStat(args), false
	case "open", "login":
		return s.cmdOpen(args), false
	case "close", "logout":
		return s.cmdClose(), false
	}
	if refused[name] || strings.HasPrefix(name, "!") {
		return s.fail(exitcode.Usagef("%s is not in the shell; run selfcloud %s ...", name, name)), false
	}
	return s.fail(exitcode.Usagef("no such command: %s (help lists them)", name)), false
}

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
			rows = append(rows, []string{e.Kind, strconv.FormatInt(e.Size, 10),
				progress.Sanitize(e.Modified), progress.Sanitize(e.Name)})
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
	width := s.width()
	if width <= 0 || len(names) == 0 {
		for _, n := range names {
			_, _ = fmt.Fprintln(s.stdout, n)
		}
		return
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
		_, _ = fmt.Fprintln(s.stdout, b.String())
	}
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
