// SPDX-License-Identifier: AGPL-3.0-or-later

// Package shell is `selfcloud shell`: a prompt for browsing and moving files. For every command that
// already exists as a one-shot command it builds that command's words and calls the same function, so
// its behaviour and exit code are the one-shot command's own.
package shell

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/shukiv/selfcloud/internal/names"
)

// stdin is where the prompt and a batch read. Tests replace it.
var stdin io.Reader = os.Stdin

// isTerminal reports whether a file descriptor is a terminal. Tests replace it.
var isTerminal = term.IsTerminal

// run calls the one-shot commands. Tests replace it to record the words.
var run = map[string]func([]string, io.Writer, io.Writer) int{
	"get":    files.Get,
	"put":    files.Put,
	"mkdir":  files.Mkdir,
	"rm":     files.Rm,
	"mv":     files.Mv,
	"cp":     files.Cp,
	"stat":   files.Stat,
	"login":  signin.Login,
	"logout": signin.Logout,
}

// session is the shell's whole state.
type session struct {
	g      conn.Global
	gflags []string

	c          *conn.Conn
	folderID   string
	folderName string
	path       string
	prev       string

	interactive bool
	stdout      io.Writer
	stderr      io.Writer
	term        *term.Terminal

	// confirming is set while a yes/no question reads its answer, so the answer never enters the history.
	confirming bool
	// hist is the session's history, nil in batch mode.
	hist *history
	// dirs caches remote listings for completion, keyed by folder and path.
	dirs map[string]cachedDir
	// tab remembers the last Tab so a second one in a row can list the matches.
	tab     bool
	tabLine string
	tabPos  int
}

// Run is `selfcloud shell [connection flags]`.
func Run(args []string, stdout, stderr io.Writer) int {
	set := conn.NewFlagSet("shell")
	var g conn.Global
	g.Register(set)
	pos, err := conn.Parse(set, args, stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		return output.Fail(stderr, g.JSON, err)
	}
	if len(pos) != 0 {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("shell takes no arguments"))
	}
	s := &session{
		g:      g,
		gflags: append([]string(nil), args...),
		path:   "/",
		stdout: stdout,
		stderr: newPrefixWriter(stderr),
	}
	s.interactive = isTerminal(int(os.Stdin.Fd())) && isTerminal(int(os.Stdout.Fd()))
	s.start()
	if s.interactive {
		return s.interactiveLoop()
	}
	return s.batch()
}

// start dials with the flags and shows where the session begins.
func (s *session) start() {
	s.c = nil
	s.folderID, s.folderName = "", ""
	s.path, s.prev = "/", ""
	c, err := files.Dial(s.g, s.stderr)
	if err != nil {
		if s.interactive {
			fmt.Fprintln(s.stdout, "Not signed in. Type open ADDRESS to sign in, or help.")
		}
		return
	}
	s.c = c
	ctx := context.Background()
	if c.Kind == profile.KindDevice {
		if id, err := files.OwnFolderID(ctx, c); err == nil {
			s.folderID = id
			if folders, err := files.Folders(ctx, c); err == nil {
				for _, f := range folders {
					if f.ID == id {
						s.folderName = f.Name
						break
					}
				}
			}
		}
	}
	if s.interactive {
		s.printBanner()
	}
	if s.folderID == "" {
		if code := s.printFolders(); code != 0 {
			return
		}
		fmt.Fprintln(s.stdout, "Choose one with use NAME or use N.")
	}
}

// printBanner writes the one signed-in line.
func (s *session) printBanner() {
	host := s.c.URL
	if u, err := url.Parse(s.c.URL); err == nil && u.Host != "" {
		host = u.Host
	}
	host = progress.Sanitize(host)
	if info, notFound, err := files.Whoami(context.Background(), s.c); err == nil && !notFound && info != nil {
		switch info.Kind {
		case "user":
			if info.User != nil {
				fmt.Fprintf(s.stdout, "%s, signed in as %s. Type help for commands.\n",
					host, progress.Sanitize(info.User.Name))
				return
			}
		case "account_key":
			if info.Key != nil {
				fmt.Fprintf(s.stdout, "%s, signed in with the account key %s. Type help for commands.\n",
					host, progress.Sanitize(info.Key.Name))
				return
			}
		case "admin_key":
			if info.Key != nil {
				fmt.Fprintf(s.stdout, "%s, signed in with the admin key %s. Type help for commands.\n",
					host, progress.Sanitize(info.Key.Name))
				return
			}
		}
	}
	if s.c.Profile != "" {
		fmt.Fprintf(s.stdout, "%s, signed in (profile %s). Type help for commands.\n",
			host, progress.Sanitize(s.c.Profile))
		return
	}
	fmt.Fprintf(s.stdout, "%s, signed in. Type help for commands.\n", host)
}

// printFolders writes the numbered list of folders the credential reaches.
func (s *session) printFolders() int {
	folders, err := files.Folders(context.Background(), s.c)
	if err != nil {
		return s.fail(err)
	}
	rows := make([][]string, 0, len(folders))
	for i, f := range folders {
		rows = append(rows, []string{strconv.Itoa(i + 1), progress.Sanitize(f.Name), f.Kind, f.Role})
	}
	if err := output.Table(s.stdout, []string{"#", "NAME", "KIND", "ROLE"}, rows); err != nil {
		return s.fail(err)
	}
	return 0
}

// prompt builds the prompt from the session's state.
func (s *session) prompt() string {
	if s.c == nil {
		return "drive> "
	}
	if s.folderID == "" {
		return "drive:> "
	}
	parts := s.pathParts()
	shown := parts
	if len(parts) > 3 {
		shown = append([]string{parts[0], "..."}, parts[len(parts)-2:]...)
	}
	var b strings.Builder
	b.WriteString("drive:/")
	for i, p := range shown {
		if i > 0 {
			b.WriteByte('/')
		}
		b.WriteString(progress.Sanitize(p))
	}
	b.WriteString("> ")
	return b.String()
}

// pathParts returns the folder's name and the names of the path below it.
func (s *session) pathParts() []string {
	parts := []string{s.folderName}
	if s.path != "/" {
		parts = append(parts, strings.Split(strings.TrimPrefix(s.path, "/"), "/")...)
	}
	return parts
}

// shownPath is /FOLDER/PATH with every name made safe to print.
func (s *session) shownPath() string {
	parts := s.pathParts()
	for i := range parts {
		parts[i] = progress.Sanitize(parts[i])
	}
	return "/" + strings.Join(parts, "/")
}

// join makes a command's NAME absolute from the folder root.
func (s *session) join(name string) string {
	if strings.HasPrefix(name, "/") {
		return path.Clean(name)
	}
	return path.Clean(path.Join(s.path, name))
}

// fail reports a failure of the shell's own and returns its exit code.
func (s *session) fail(err error) int { return output.Fail(s.stderr, s.g.JSON, err) }

// needConn refuses a command that needs a connection.
func (s *session) needConn() error {
	if s.c == nil {
		return exitcode.Usagef("not signed in: open ADDRESS signs in")
	}
	return nil
}

// needFolder refuses a command that needs a folder.
func (s *session) needFolder() error {
	if err := s.needConn(); err != nil {
		return err
	}
	if s.folderID == "" {
		return exitcode.Usagef("choose a folder first: folders, then use NAME")
	}
	return nil
}

// choose moves the session into a folder at its root.
func (s *session) choose(f files.FolderEntry) {
	s.folderID, s.folderName = f.ID, f.Name
	s.path, s.prev = "/", ""
}

// sortKey is the order the shell lists names in.
func sortKey(name string) string {
	_, key, err := names.Clean(name)
	if err != nil {
		return name
	}
	return key
}
