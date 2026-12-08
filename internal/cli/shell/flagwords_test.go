// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// hostileNames are local and remote names that look like the one-shot commands' flags.
var hostileNames = []string{
	"-r", "--url=x", "--replace", "--resume=upl_x", "--folder=f", "--name=y", "-", "--", "-y",
}

// typedWord writes a name so the shell reads it as a name, never as its own option.
func typedWord(name string) string { return "./" + name }

// wordForm is how the table types a hostile name: the ./ form the shell reads as a name, and the raw form
// exactly as the name is on disk or on the server.
type wordForm struct {
	name string
	word func(name string) string
	raw  bool
}

var wordForms = []wordForm{
	{name: "typed", word: typedWord},
	{name: "raw", word: func(name string) string { return name }, raw: true},
}

func localFile(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func localDir(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
		t.Fatal(err)
	}
}

func remoteFile(f *fakeDrive, name string) { f.on("/", node(testNodeA, name, "file")) }
func remoteDir(f *fakeDrive, name string)  { f.on("/", node(testNodeA, name, "dir")) }

// flagWordAdapter is one shell command in the table: how it is typed, the one-shot call it makes, and the words it
// must pass after the shell's own connection flags.
type flagWordAdapter struct {
	name    string
	command string
	local   func(t *testing.T, dir, name string)
	remote  func(f *fakeDrive, name string)
	// line builds the shell line from the already formed word.
	line func(word string) string
	// want is the words after the shell's connection flags. name is the name as it is on disk or on the
	// server; word is the form typed in the line.
	want  func(name, word string) []string
	check func(t *testing.T, s *session, out *bytes.Buffer, name string)
	// fromGlob marks a command whose names come from a glob, so the line holds no word to type and there is
	// no raw form to run.
	fromGlob bool
	// rawDiff, for the raw form only, replaces the usual expectations. It gets the line's exit code and the
	// recorded calls, and asserts what the raw word does instead.
	rawDiff map[string]func(t *testing.T, s *session, out *bytes.Buffer, calls *[][]string, code int)
}

// noCall checks that a raw word was refused as an option: a usage error and no one-shot call.
func noCall(t *testing.T, calls *[][]string, code int) {
	t.Helper()
	if code != exitcode.Usage {
		t.Errorf("exit %d, want %d", code, exitcode.Usage)
	}
	if len(*calls) != 0 {
		t.Errorf("called the one-shot command: %v", *calls)
	}
}

var flagWordAdapters = []flagWordAdapter{
	{
		name: "put", command: "put", local: localFile,
		line: func(word string) string { return "put " + word },
		want: func(_, word string) []string { return []string{localWord(word), "/", "--folder", testFolder} },
		// Raw -r is the shell's own recursive option with no directory after it: a usage error, no call.
		rawDiff: map[string]func(t *testing.T, s *session, out *bytes.Buffer, calls *[][]string, code int){
			"-r": func(t *testing.T, _ *session, _ *bytes.Buffer, calls *[][]string, code int) {
				t.Helper()
				noCall(t, calls, code)
			},
		},
	},
	{
		name: "put -r", command: "put", local: localDir,
		line: func(word string) string { return "put -r " + word },
		want: func(_, word string) []string { return []string{"-r", localWord(word), "/", "--folder", testFolder} },
	},
	{
		name: "mput", command: "put", local: localFile, fromGlob: true,
		line: func(string) string { return "mput *" },
		want: func(name, _ string) []string {
			return []string{localWord(name), "/", "--folder", testFolder}
		},
	},
	{
		name: "get", command: "get", remote: remoteFile,
		line: func(word string) string { return "get " + word },
		want: func(name, _ string) []string { return []string{"--folder", testFolder, "/" + name} },
		// Raw -r is the shell's own recursive option with no directory after it: a usage error, no call.
		rawDiff: map[string]func(t *testing.T, s *session, out *bytes.Buffer, calls *[][]string, code int){
			"-r": func(t *testing.T, _ *session, _ *bytes.Buffer, calls *[][]string, code int) {
				t.Helper()
				noCall(t, calls, code)
			},
		},
	},
	{
		name: "get -r", command: "get", remote: remoteDir,
		line: func(word string) string { return "get -r " + word },
		want: func(name, _ string) []string { return []string{"-r", "--folder", testFolder, "/" + name} },
	},
	{
		name: "mget", command: "get", remote: remoteFile, fromGlob: true,
		line: func(string) string { return "mget *" },
		want: func(name, _ string) []string { return []string{"--folder", testFolder, "/" + name} },
	},
	{
		name: "mkdir", command: "mkdir",
		line: func(word string) string { return "mkdir " + word },
		want: func(name, _ string) []string { return []string{"--folder", testFolder, "/" + name} },
	},
	// The shell reads only the first -y, so a raw -y after it is the operand, not a second option.
	{
		name: "rm", command: "rm", remote: remoteFile,
		line: func(word string) string { return "rm -y " + word },
		want: func(string, string) []string { return []string{testNodeA, "--yes"} },
	},
	{
		name: "rmdir", command: "rm", remote: remoteDir,
		line: func(word string) string { return "rmdir -y " + word },
		want: func(string, string) []string { return []string{testNodeA, "--yes"} },
	},
	{
		name: "cp", command: "cp", remote: remoteFile,
		line: func(word string) string { return "cp " + word + " dest" },
		want: func(string, string) []string { return []string{testNodeA, "--name=dest"} },
	},
	{
		name: "mv", command: "mv", remote: remoteFile,
		line: func(word string) string { return "mv " + word + " dest" },
		want: func(string, string) []string { return []string{testNodeA, "--name=dest"} },
	},
	{
		name: "rename", command: "mv", remote: remoteFile,
		line: func(word string) string { return "rename " + word + " new" },
		want: func(string, string) []string { return []string{testNodeA, "--name=new"} },
	},
	{
		name: "stat", command: "stat", remote: remoteFile,
		line: func(word string) string { return "stat " + word },
		want: func(string, string) []string { return []string{testNodeA} },
	},
	{
		name: "cd", remote: remoteDir,
		line: func(word string) string { return "cd " + word },
		check: func(t *testing.T, s *session, _ *bytes.Buffer, name string) {
			if want := "/" + name; s.path != want {
				t.Errorf("path %q, want %q", s.path, want)
			}
		},
		// Raw - is the shell's previous-directory option, not a directory named -: with no previous
		// directory the shell goes to the root, as cd - always does.
		rawDiff: map[string]func(t *testing.T, s *session, out *bytes.Buffer, calls *[][]string, code int){
			"-": func(t *testing.T, s *session, _ *bytes.Buffer, _ *[][]string, code int) {
				t.Helper()
				if code != exitcode.OK {
					t.Errorf("exit %d, want %d", code, exitcode.OK)
				}
				if s.path != "/" {
					t.Errorf("path after raw - is %q, want /", s.path)
				}
			},
		},
	},
	{
		// None of the nine hostile names is ls's own -l, so every raw word here is a name.
		name: "ls", remote: remoteFile,
		line: func(word string) string { return "ls " + word },
		check: func(t *testing.T, _ *session, out *bytes.Buffer, name string) {
			if !strings.Contains(out.String(), name) {
				t.Errorf("listing %q does not name %q", out.String(), name)
			}
		},
	},
}

func TestAdaptersNeverReadANameAsAFlag(t *testing.T) {
	for _, adapter := range flagWordAdapters {
		forms := wordForms
		if adapter.fromGlob {
			forms = wordForms[:1]
		}
		for _, form := range forms {
			for _, name := range hostileNames {
				t.Run(adapter.name+"/"+form.name+"/"+name, func(t *testing.T) {
					dir := t.TempDir()
					t.Chdir(dir)
					if adapter.local != nil {
						adapter.local(t, dir, name)
					}
					f := newFakeDrive(t)
					if adapter.remote != nil {
						adapter.remote(f, name)
					}
					s, out, _ := testSession(t, f)
					s.interactive = true
					var calls *[][]string
					if adapter.command != "" {
						calls = record(t, adapter.command, 0)
					}

					word := form.word(name)
					line := adapter.line(word)
					code, _ := s.exec(line)
					if form.raw && adapter.rawDiff[name] != nil {
						adapter.rawDiff[name](t, s, out, calls, code)
						return
					}
					if code != 0 {
						t.Fatalf("%q exit %d", line, code)
					}
					if calls == nil {
						adapter.check(t, s, out, name)
						return
					}
					if len(*calls) != 1 {
						t.Fatalf("%q called the one-shot command %d times: %v", line, len(*calls), *calls)
					}
					want := append(append([]string{}, s.gflags...), adapter.want(name, word)...)
					if !slices.Equal((*calls)[0], want) {
						t.Errorf("%q words %v; want %v", line, (*calls)[0], want)
					}
					for _, word := range (*calls)[0][len(s.gflags):] {
						if word == "--" {
							t.Errorf("%q passed a bare -- before a name: %v", line, (*calls)[0])
						}
					}
				})
			}
		}
	}
}

// secondWordAdapter is a shell command whose second word is a hostile name: put's remote name, cp, mv and
// rename's target, or get's local destination. The first word is always a safe name.
type secondWordAdapter struct {
	name    string
	command string
	setup   func(t *testing.T, dir string, f *fakeDrive)
	line    func(name string) string
	want    func(name string) []string
}

var secondWordAdapters = []secondWordAdapter{
	{
		name: "put", command: "put",
		setup: func(t *testing.T, dir string, _ *fakeDrive) { localFile(t, dir, "a.txt") },
		line:  func(name string) string { return "put a.txt " + name },
		want: func(name string) []string {
			return []string{"a.txt", "/", "--folder", testFolder, "--name=" + name}
		},
	},
	{
		name: "cp", command: "cp",
		setup: func(_ *testing.T, _ string, f *fakeDrive) { f.on("/", node(testNodeA, "a", "file")) },
		line:  func(name string) string { return "cp ./a " + name },
		want:  func(name string) []string { return []string{testNodeA, "--name=" + name} },
	},
	{
		name: "mv", command: "mv",
		setup: func(_ *testing.T, _ string, f *fakeDrive) { f.on("/", node(testNodeA, "a", "file")) },
		line:  func(name string) string { return "mv ./a " + name },
		want:  func(name string) []string { return []string{testNodeA, "--name=" + name} },
	},
	{
		name: "rename", command: "mv",
		setup: func(_ *testing.T, _ string, f *fakeDrive) { f.on("/", node(testNodeA, "a", "file")) },
		line:  func(name string) string { return "rename ./a " + name },
		want:  func(name string) []string { return []string{testNodeA, "--name=" + name} },
	},
	{
		name: "get", command: "get",
		line: func(name string) string { return "get ./a " + name },
		// Every hostile name starts with -, so localWord puts ./ before the local destination.
		want: func(name string) []string {
			return []string{"--folder", testFolder, "/a", "./" + name}
		},
	},
}

// TestHostileSecondOperandsAreNames checks that a name in the second word is never read as an option: the
// shell embeds it in --name=, or puts it through localWord, exactly as for the ./ form. -r is reserved as
// the shell's recursive switch anywhere in put/get arguments.
func TestHostileSecondOperandsAreNames(t *testing.T) {
	for _, adapter := range secondWordAdapters {
		for _, name := range hostileNames {
			if name == "-r" && (adapter.name == "put" || adapter.name == "get") {
				continue
			}
			t.Run(adapter.name+"/"+name, func(t *testing.T) {
				dir := t.TempDir()
				t.Chdir(dir)
				f := newFakeDrive(t)
				if adapter.setup != nil {
					adapter.setup(t, dir, f)
				}
				s, _, _ := testSession(t, f)
				s.interactive = true
				calls := record(t, adapter.command, 0)

				line := adapter.line(name)
				if code, _ := s.exec(line); code != 0 {
					t.Fatalf("%q exit %d", line, code)
				}
				if len(*calls) != 1 {
					t.Fatalf("%q called the one-shot command %d times: %v", line, len(*calls), *calls)
				}
				want := append(append([]string{}, s.gflags...), adapter.want(name)...)
				if !slices.Equal((*calls)[0], want) {
					t.Errorf("%q words %v; want %v", line, (*calls)[0], want)
				}
				for _, word := range (*calls)[0][len(s.gflags):] {
					if word == "--" {
						t.Errorf("%q passed a bare -- before a name: %v", line, (*calls)[0])
					}
				}
			})
		}
	}
}

func TestLocalWord(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"-r", "./-r"},
		{"--replace", "./--replace"},
		{"--url=https://x.invalid", "./--url=https://x.invalid"},
		{"a.txt", "a.txt"},
		{"./-r", "./-r"},
		{"", ""},
	} {
		if got := localWord(tc.in); got != tc.want {
			t.Errorf("localWord(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
