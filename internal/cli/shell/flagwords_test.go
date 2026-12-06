// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hostileNames are local and remote names that look like the one-shot commands' flags.
var hostileNames = []string{
	"-r", "--url=x", "--replace", "--resume=upl_x", "--folder=f", "--name=y", "-", "--", "-y",
}

// typedWord writes a name so the shell reads it as a name, never as its own option.
func typedWord(name string) string { return "./" + name }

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
	line    func(name string) string
	want    func(name string) []string
	check   func(t *testing.T, s *session, out *bytes.Buffer, name string)
}

var flagWordAdapters = []flagWordAdapter{
	{
		name: "put", command: "put", local: localFile,
		line: func(name string) string { return "put " + typedWord(name) },
		want: func(name string) []string { return []string{typedWord(name), "/", "--folder", testFolder} },
	},
	{
		name: "put -r", command: "put", local: localDir,
		line: func(name string) string { return "put -r " + typedWord(name) },
		want: func(name string) []string { return []string{"-r", typedWord(name), "/", "--folder", testFolder} },
	},
	{
		name: "mput", command: "put", local: localFile,
		line: func(string) string { return "mput *" },
		want: func(name string) []string { return []string{typedWord(name), "/", "--folder", testFolder} },
	},
	{
		name: "get", command: "get", remote: remoteFile,
		line: func(name string) string { return "get " + typedWord(name) },
		want: func(name string) []string { return []string{"--folder", testFolder, "/" + name} },
	},
	{
		name: "get -r", command: "get", remote: remoteDir,
		line: func(name string) string { return "get -r " + typedWord(name) },
		want: func(name string) []string { return []string{"-r", "--folder", testFolder, "/" + name} },
	},
	{
		name: "mget", command: "get", remote: remoteFile,
		line: func(string) string { return "mget *" },
		want: func(name string) []string { return []string{"--folder", testFolder, "/" + name} },
	},
	{
		name: "mkdir", command: "mkdir",
		line: func(name string) string { return "mkdir " + typedWord(name) },
		want: func(name string) []string { return []string{"--folder", testFolder, "/" + name} },
	},
	{
		name: "rm", command: "rm", remote: remoteFile,
		line: func(name string) string { return "rm -y " + typedWord(name) },
		want: func(string) []string { return []string{testNodeA, "--yes"} },
	},
	{
		name: "rmdir", command: "rm", remote: remoteDir,
		line: func(name string) string { return "rmdir -y " + typedWord(name) },
		want: func(string) []string { return []string{testNodeA, "--yes"} },
	},
	{
		name: "cp", command: "cp", remote: remoteFile,
		line: func(name string) string { return "cp " + typedWord(name) + " dest" },
		want: func(string) []string { return []string{testNodeA, "--name=dest"} },
	},
	{
		name: "mv", command: "mv", remote: remoteFile,
		line: func(name string) string { return "mv " + typedWord(name) + " dest" },
		want: func(string) []string { return []string{testNodeA, "--name=dest"} },
	},
	{
		name: "rename", command: "mv", remote: remoteFile,
		line: func(name string) string { return "rename " + typedWord(name) + " new" },
		want: func(string) []string { return []string{testNodeA, "--name=new"} },
	},
	{
		name: "stat", command: "stat", remote: remoteFile,
		line: func(name string) string { return "stat " + typedWord(name) },
		want: func(string) []string { return []string{testNodeA} },
	},
	{
		name: "cd", remote: remoteDir,
		line: func(name string) string { return "cd " + typedWord(name) },
		check: func(t *testing.T, s *session, _ *bytes.Buffer, name string) {
			if want := "/" + name; s.path != want {
				t.Errorf("path %q, want %q", s.path, want)
			}
		},
	},
	{
		name: "ls", remote: remoteFile,
		line: func(name string) string { return "ls " + typedWord(name) },
		check: func(t *testing.T, _ *session, out *bytes.Buffer, name string) {
			if !strings.Contains(out.String(), name) {
				t.Errorf("listing %q does not name %q", out.String(), name)
			}
		},
	},
}

func TestAdaptersNeverReadANameAsAFlag(t *testing.T) {
	for _, adapter := range flagWordAdapters {
		for _, name := range hostileNames {
			t.Run(adapter.name+"/"+name, func(t *testing.T) {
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

				line := adapter.line(name)
				if code, _ := s.exec(line); code != 0 {
					t.Fatalf("%q exit %d", line, code)
				}
				if calls == nil {
					adapter.check(t, s, out, name)
					return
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
