// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// cmdMget gets every remote name that matches each glob in the current directory.
func (s *session) cmdMget(args []string) int {
	if len(args) == 0 {
		return s.fail(exitcode.Usagef("mget takes one or more patterns"))
	}
	for _, glob := range args {
		if strings.Contains(glob, "/") {
			return s.fail(exitcode.Usagef("mget takes names in this directory, without /"))
		}
		if _, err := path.Match(glob, ""); err != nil {
			return s.fail(exitcode.Usagef("bad pattern: %s", progress.Sanitize(glob)))
		}
	}
	entries, err := files.ReadDir(context.Background(), s.c, s.folderID, s.path)
	if err != nil {
		return s.fail(err)
	}
	code := exitcode.OK
	for index, glob := range args {
		var matches []files.Entry
		for _, entry := range entries {
			if ok, _ := path.Match(glob, entry.Name); ok {
				matches = append(matches, entry)
			}
		}
		if len(matches) == 0 {
			return s.fail(exitcode.Usagef("no match: %s", progress.Sanitize(glob)))
		}
		sort.SliceStable(matches, func(i, j int) bool {
			a, b := sortKey(matches[i].Name), sortKey(matches[j].Name)
			if a != b {
				return a < b
			}
			return matches[i].Name < matches[j].Name
		})
		for i, entry := range matches {
			if entry.Kind == "dir" {
				_, _ = fmt.Fprintf(s.stdout, "skipped %s: a directory; use get -r\n", progress.Sanitize(entry.Name))
				continue
			}
			item := s.quietOutput(func(stdout io.Writer) int {
				return s.cmdGetTo([]string{s.join(entry.Name)}, stdout)
			})
			if item == exitcode.Interrupted {
				remaining := countGetFiles(matches[i+1:])
				for _, later := range args[index+1:] {
					for _, candidate := range entries {
						if candidate.Kind == "file" {
							if ok, _ := path.Match(later, candidate.Name); ok {
								remaining++
							}
						}
					}
				}
				_, _ = fmt.Fprintf(s.stdout, "stopped; %d not started\n", remaining)
				return exitcode.Interrupted
			}
			if item != exitcode.OK && code == exitcode.OK {
				code = item
			}
		}
	}
	return code
}

func countGetFiles(entries []files.Entry) int {
	n := 0
	for _, entry := range entries {
		if entry.Kind == "file" {
			n++
		}
	}
	return n
}

func countPutFiles(paths []string) int {
	n := 0
	for _, p := range paths {
		if info, err := os.Lstat(p); err == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			n++
		}
	}
	return n
}

// cmdMput puts every local file that matches each glob in the current local directory.
func (s *session) cmdMput(args []string) int {
	if len(args) == 0 {
		return s.fail(exitcode.Usagef("mput takes one or more patterns"))
	}
	code := exitcode.OK
	for index, glob := range args {
		if strings.Contains(glob, "/") {
			return s.fail(exitcode.Usagef("mput takes names in this directory, without /"))
		}
		matches, err := filepath.Glob(glob)
		if err != nil {
			return s.fail(exitcode.Usagef("bad pattern: %s", progress.Sanitize(glob)))
		}
		if len(matches) == 0 {
			return s.fail(exitcode.Usagef("no match: %s", progress.Sanitize(glob)))
		}
		for i, local := range matches {
			info, err := os.Lstat(local)
			if err != nil {
				return s.fail(fmt.Errorf("cannot read %s: %w", local, err))
			}
			if info.Mode()&os.ModeSymlink != 0 {
				name := progress.Sanitize(local)
				_, _ = fmt.Fprintf(s.stdout, "skipped %s: a symbolic link; put %s by name to send what it points to\n",
					name, name)
				continue
			}
			if info.IsDir() {
				_, _ = fmt.Fprintf(s.stdout, "skipped %s: a directory; use put -r\n", progress.Sanitize(local))
				continue
			}
			item := s.quietOutput(func(stdout io.Writer) int {
				return s.cmdPutTo([]string{localWord(local)}, stdout)
			})
			if item == exitcode.Interrupted {
				remaining := countPutFiles(matches[i+1:])
				for _, later := range args[index+1:] {
					if strings.Contains(later, "/") {
						continue
					}
					more, err := filepath.Glob(later)
					if err == nil {
						remaining += countPutFiles(more)
					}
				}
				_, _ = fmt.Fprintf(s.stdout, "stopped; %d not started\n", remaining)
				return exitcode.Interrupted
			}
			if item != exitcode.OK && code == exitcode.OK {
				code = item
			}
		}
	}
	return code
}
