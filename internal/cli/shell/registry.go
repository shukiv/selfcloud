// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"sort"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// commandRun is the command one typed name runs, and the words it adds before the typed ones.
type commandRun struct {
	canonical string
	preset    []string
}

// commandNames maps every command and alias name to the command it runs. A start of a name may name any one of them.
var commandNames = map[string]commandRun{
	"ls":      {canonical: "ls"},
	"pls":     {canonical: "ls"},
	"dir":     {canonical: "ls", preset: []string{"-l"}},
	"pdir":    {canonical: "ls", preset: []string{"-l"}},
	"cd":      {canonical: "cd"},
	"pwd":     {canonical: "pwd"},
	"lcd":     {canonical: "lcd"},
	"lpwd":    {canonical: "lpwd"},
	"lls":     {canonical: "lls"},
	"folders": {canonical: "folders"},
	"use":     {canonical: "use"},
	"get":     {canonical: "get"},
	"mget":    {canonical: "mget"},
	"put":     {canonical: "put"},
	"mput":    {canonical: "mput"},
	"mkdir":   {canonical: "mkdir"},
	"rm":      {canonical: "rm"},
	"rmdir":   {canonical: "rmdir"},
	"mv":      {canonical: "mv"},
	"cp":      {canonical: "cp"},
	"rename":  {canonical: "rename"},
	"stat":    {canonical: "stat"},
	"open":    {canonical: "open"},
	"login":   {canonical: "open"},
	"close":   {canonical: "close"},
	"logout":  {canonical: "close"},
	"help":    {canonical: "help"},
	"quit":    {canonical: "quit"},
	"exit":    {canonical: "quit"},
	"bye":     {canonical: "quit"},
	"version": {canonical: "version"},
}

// changingCommands are the commands after which the shell forgets what it listed for completion.
var changingCommands = map[string]bool{
	"put": true, "mput": true, "mkdir": true, "rm": true, "rmdir": true,
	"mv": true, "cp": true, "rename": true,
}

// commandNameList returns every command and alias name, sorted.
func commandNameList() []string {
	names := make([]string, 0, len(commandNames))
	for name := range commandNames {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// resolveCommand turns a typed word into the command it runs. An exact name runs at once; otherwise the word must be
// the start of exactly one name. A start never runs a deleting command: rm and rmdir must be typed in full.
func resolveCommand(word string) (name, canonical string, preset []string, err error) {
	if word == "" {
		return "", "", nil, nil
	}
	if r, ok := commandNames[word]; ok {
		return word, r.canonical, r.preset, nil
	}
	var matches []string
	for name := range commandNames {
		if strings.HasPrefix(name, word) {
			matches = append(matches, name)
		}
	}
	sort.Strings(matches)

	var deleting []string
	for _, name := range matches {
		if c := commandNames[name].canonical; c == "rm" || c == "rmdir" {
			deleting = append(deleting, name)
		}
	}
	if len(deleting) > 0 {
		safe := make([]string, len(deleting))
		for i, name := range deleting {
			safe[i] = progress.Sanitize(name)
		}
		return "", "", nil, exitcode.Usagef("type %s in full", strings.Join(safe, " or "))
	}

	switch len(matches) {
	case 0:
		return "", "", nil, nil
	case 1:
		r := commandNames[matches[0]]
		return matches[0], r.canonical, r.preset, nil
	default:
		safe := make([]string, len(matches))
		for i, name := range matches {
			safe[i] = progress.Sanitize(name)
		}
		return "", "", nil, exitcode.Usagef("ambiguous command: %s (could be: %s)",
			progress.Sanitize(word), strings.Join(safe, ", "))
	}
}
