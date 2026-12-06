// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

func TestMgetGetsEachFileAndSkipsADirectory(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"), node(testNodeB, "b.txt", "file"), node(testNodeC, "sub.txt", "dir"))
	s, out, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "get", 0)

	if code, _ := s.exec("mget *.txt"); code != exitcode.OK {
		t.Fatalf("mget exit %d", code)
	}
	var got []string
	for _, call := range *calls {
		got = append(got, call[len(call)-1])
	}
	if !slices.Equal(got, []string{"/a.txt", "/b.txt"}) {
		t.Errorf("mget got %q", got)
	}
	if !strings.Contains(out.String(), "skipped sub.txt: a directory; use get -r") {
		t.Errorf("output %q", out.String())
	}
}

func TestMputPutsEachLocalFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	calls := record(t, "put", 0)

	if code, _ := s.exec("mput *.txt"); code != exitcode.OK {
		t.Fatalf("mput exit %d", code)
	}
	var got []string
	for _, call := range *calls {
		got = append(got, call[len(s.gflags)])
	}
	if !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Errorf("mput put %q", got)
	}
}

func TestMgetWithNoMatchIsAUsageError(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"))
	s, _, errOut := testSession(t, f)
	if code, _ := s.exec("mget nomatch*"); code != exitcode.Usage {
		t.Fatalf("mget nomatch exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "no match: nomatch*") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestMgetTriesEveryItemAndKeepsTheFirstFailure(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"), node(testNodeB, "b.txt", "file"))
	s, _, _ := testSession(t, f)
	s.interactive = true
	old, ok := run["get"]
	if !ok {
		t.Fatal("get is not in run")
	}
	var calls []string
	run["get"] = func(args []string, stdout, stderr io.Writer) int {
		calls = append(calls, strings.Join(args, " "))
		for _, arg := range args {
			if strings.HasSuffix(arg, "a.txt") {
				return exitcode.Failed
			}
		}
		return exitcode.OK
	}
	t.Cleanup(func() { run["get"] = old })

	if code, _ := s.exec("mget *.txt"); code != exitcode.Failed {
		t.Fatalf("mget exit %d, want %d", code, exitcode.Failed)
	}
	if len(calls) != 2 {
		t.Errorf("mget tried %q, want both", calls)
	}

	s2, _, _ := testSession(t, f)
	stdin = strings.NewReader("mget *.txt\nhelp\n")
	s2.hist = nil
	if code := s2.batch(); code != exitcode.Failed {
		t.Errorf("batch exit %d, want %d", code, exitcode.Failed)
	}
}
