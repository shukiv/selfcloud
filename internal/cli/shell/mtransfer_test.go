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

func TestMputSkipsSymbolicLinks(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("a.txt", []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, "l.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", "d.txt"); err != nil {
		t.Fatal(err)
	}

	const live = "skipped l.txt: a symbolic link; put l.txt by name to send what it points to\n"
	const dangling = "skipped d.txt: a symbolic link; put d.txt by name to send what it points to\n"
	for _, tc := range []struct{ glob, want string }{
		{"[al].txt", live},
		{"*.txt", dangling + live},
	} {
		t.Run(tc.glob, func(t *testing.T) {
			s, out, errOut := testSession(t, newFakeDrive(t))
			calls := record(t, "put", 0)
			if code, _ := s.exec("mput " + tc.glob); code != exitcode.OK {
				t.Errorf("mput exit %d: %s", code, errOut.String())
			}
			var got []string
			for _, call := range *calls {
				got = append(got, call[len(s.gflags)])
			}
			if !slices.Equal(got, []string{"a.txt"}) {
				t.Errorf("mput put %q, want only a.txt", got)
			}
			if out.String() != tc.want {
				t.Errorf("stdout %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestCountPutFilesSkipsLinksAndDirectories(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if got := countPutFiles([]string{file, link, dir}); got != 1 {
		t.Errorf("countPutFiles = %d, want 1", got)
	}
}

func TestMgetIsQuietOnSuccess(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"), node(testNodeB, "b.txt", "file"))
	s, out, _ := testSession(t, f)
	s.interactive = true
	outputRun(t, "get", "path=/x\nsize=1\nsha256=abc\nid=abc\n", exitcode.OK)

	if code, _ := s.exec("mget *.txt"); code != exitcode.OK {
		t.Fatalf("mget exit %d", code)
	}
	if strings.Contains(out.String(), "path=") {
		t.Errorf("mget printed %q on success", out.String())
	}
}

func TestMputIsQuietOnSuccess(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)
	outputRun(t, "put", "path=/x\nsize=1\nid=abc\n", exitcode.OK)

	if code, _ := s.exec("mput *.txt"); code != exitcode.OK {
		t.Fatalf("mput exit %d", code)
	}
	if strings.Contains(out.String(), "id=") {
		t.Errorf("mput printed %q on success", out.String())
	}
}

func TestMgetKeepsAFailingItemsOutput(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"), node(testNodeB, "b.txt", "file"))
	s, out, _ := testSession(t, f)
	s.interactive = true
	outputRun(t, "get", "path=/a.txt\nsize=1\nfailed\n", exitcode.Failed)

	if code, _ := s.exec("mget *.txt"); code != exitcode.Failed {
		t.Fatalf("mget exit %d, want %d", code, exitcode.Failed)
	}
	if !strings.Contains(out.String(), "path=/a.txt") {
		t.Errorf("mget dropped a failing item's output: %q", out.String())
	}
}

func TestMgetInterruptStopsTheWholeCommand(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"), node(testNodeB, "b.txt", "file"),
		node(testNodeC, "c.txt", "file"), node(testNodeA, "d.txt", "file"), node(testNodeB, "z.txt", "dir"))
	s, out, _ := testSession(t, f)
	old := run["get"]
	var calls int
	requestsAtInterrupt := -1
	run["get"] = func([]string, io.Writer, io.Writer) int {
		calls++
		if calls == 2 {
			requestsAtInterrupt = len(f.calls)
			return exitcode.Interrupted
		}
		return 0
	}
	t.Cleanup(func() { run["get"] = old })
	if code, _ := s.exec("mget *.txt z*"); code != exitcode.Interrupted || calls != 2 ||
		!strings.Contains(out.String(), "stopped; 2 not started") || len(f.calls) != requestsAtInterrupt {
		t.Fatalf("mget exit %d, calls %d, output %q", code, calls, out.String())
	}
}

func TestMputInterruptStopsTheWholeCommand(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "z.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)
	old := run["put"]
	var calls int
	run["put"] = func([]string, io.Writer, io.Writer) int {
		calls++
		if calls == 2 {
			return exitcode.Interrupted
		}
		return 0
	}
	t.Cleanup(func() { run["put"] = old })
	if code, _ := s.exec("mput *.txt z*"); code != exitcode.Interrupted || calls != 2 || !strings.Contains(out.String(), "stopped; 2 not started") {
		t.Fatalf("mput exit %d, calls %d, output %q", code, calls, out.String())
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

func TestMputPassesDashedLocalNamesAsPaths(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"-r", "--replace", "--url=x", "a.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	calls := record(t, "put", 0)

	if code, _ := s.exec("mput *"); code != exitcode.OK {
		t.Fatalf("mput exit %d", code)
	}
	var got []string
	for _, call := range *calls {
		got = append(got, call[len(s.gflags)])
	}
	want := []string{"./--replace", "./--url=x", "./-r", "a.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("mput put local words %q, want %q", got, want)
	}
	for _, call := range *calls {
		for _, word := range call[len(s.gflags):] {
			if word == "-r" || word == "--replace" || strings.HasPrefix(word, "--url") {
				t.Errorf("mput put call holds %q as a flag: %v", word, call)
			}
		}
	}
}

func TestMgetPassesDashedRemoteNamesAsPaths(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "-r", "file"), node(testNodeB, "b.txt", "file"))
	s, _, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "get", 0)

	if code, _ := s.exec("mget *"); code != exitcode.OK {
		t.Fatalf("mget exit %d", code)
	}
	var got []string
	for _, call := range *calls {
		got = append(got, call[len(call)-1])
	}
	if !slices.Equal(got, []string{"/-r", "/b.txt"}) {
		t.Errorf("mget get words %q, want [/-r /b.txt]", got)
	}
	for _, call := range *calls {
		for _, word := range call {
			if word == "-r" {
				t.Errorf("mget get call holds a bare -r: %v", call)
			}
		}
	}
}
