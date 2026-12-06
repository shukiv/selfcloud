// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// outputRun replaces one entry of run with a function that writes out and returns code.
func outputRun(t *testing.T, command, out string, code int) {
	t.Helper()
	old, ok := run[command]
	if !ok {
		t.Fatalf("%s is not in run", command)
	}
	run[command] = func(args []string, stdout, stderr io.Writer) int {
		_, _ = io.WriteString(stdout, out)
		return code
	}
	t.Cleanup(func() { run[command] = old })
}

func TestMkdirIsQuietOnSuccessAndKeepsAFailure(t *testing.T) {
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)

	outputRun(t, "mkdir", "made\t/x\n", exitcode.OK)
	if code, _ := s.exec("mkdir x"); code != exitcode.OK {
		t.Fatalf("mkdir exit %d", code)
	}
	if out.Len() != 0 {
		t.Errorf("mkdir printed %q on success", out.String())
	}

	out.Reset()
	outputRun(t, "mkdir", "selfcloud: x is already there\n", exitcode.Failed)
	if code, _ := s.exec("mkdir x"); code != exitcode.Failed {
		t.Fatalf("refused mkdir exit %d, want %d", code, exitcode.Failed)
	}
	if !strings.Contains(out.String(), "x is already there") {
		t.Errorf("refused mkdir printed %q", out.String())
	}
}

func TestRmSaysHowManyItMoved(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"), node(testNodeB, "b", "file"))
	s, out, _ := testSession(t, f)

	outputRun(t, "rm", "", exitcode.OK)
	if code, _ := s.exec("rm -y a b"); code != exitcode.OK {
		t.Fatalf("rm exit %d", code)
	}
	if out.String() != "Moved 2 items to the trash.\n" {
		t.Errorf("rm printed %q", out.String())
	}

	out.Reset()
	outputRun(t, "rm", "selfcloud: a is locked\n", exitcode.Failed)
	if code, _ := s.exec("rm -y a"); code != exitcode.Failed {
		t.Fatalf("refused rm exit %d, want %d", code, exitcode.Failed)
	}
	if !strings.Contains(out.String(), "a is locked") || strings.Contains(out.String(), "Moved") {
		t.Errorf("refused rm printed %q", out.String())
	}
}

func TestSingleGetIsQuietOnSuccess(t *testing.T) {
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)

	outputRun(t, "get", "path=/x\nsize=1\nsha256=abc\nchecked=size\n", exitcode.OK)
	if code, _ := s.exec("get a"); code != exitcode.OK {
		t.Fatalf("get exit %d", code)
	}
	if strings.Contains(out.String(), "path=") {
		t.Errorf("get printed %q", out.String())
	}

	out.Reset()
	outputRun(t, "get", "path=/x\nsize=1\n", exitcode.NotFound)
	if code, _ := s.exec("get a"); code != exitcode.NotFound {
		t.Fatalf("failed get exit %d, want %d", code, exitcode.NotFound)
	}
	if !strings.Contains(out.String(), "path=/x") {
		t.Errorf("failed get printed %q", out.String())
	}
}

func TestPutTreeKeepsOnlyThePeopleLines(t *testing.T) {
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)

	outputRun(t, "put", "made\ttree/\nsent\ttree/a.txt\tid\nrenamed x y\ngot\ttree/a.txt\t3\n"+
		"failed\ttree/b.txt\trefused\n", exitcode.OK)
	if code, _ := s.exec("put -r tree"); code != exitcode.OK {
		t.Fatalf("put -r exit %d", code)
	}
	if strings.Contains(out.String(), "made\t") || strings.Contains(out.String(), "sent\t") ||
		strings.Contains(out.String(), "got\t") {
		t.Errorf("put -r printed a machine line: %q", out.String())
	}
	if !strings.Contains(out.String(), "renamed x y\n") || !strings.Contains(out.String(), "failed\ttree/b.txt\trefused\n") {
		t.Errorf("put -r dropped a people line: %q", out.String())
	}
}

func TestLongListingShowsLocalTimeAndSizes(t *testing.T) {
	old := localZone
	localZone = time.FixedZone("test", 2*60*60)
	t.Cleanup(func() { localZone = old })

	file := node(testNodeA, "a.txt", "file")
	file["size"] = 14
	file["modified_at"] = "2026-12-06T09:58:56.874Z"
	dir := node(testNodeB, "Docs", "dir")
	dir["modified_at"] = "2026-12-06T09:58:56.874Z"
	f := newFakeDrive(t)
	f.on("/", file, dir)
	s, out, _ := testSession(t, f)

	if code, _ := s.exec("ls -l"); code != exitcode.OK {
		t.Fatalf("ls -l exit %d", code)
	}
	if !strings.Contains(out.String(), "2026-12-06 11:58") {
		t.Errorf("ls -l modified time: %q", out.String())
	}
	if !strings.Contains(out.String(), "14 B") {
		t.Errorf("ls -l file size: %q", out.String())
	}
	if !strings.Contains(out.String(), "-") {
		t.Errorf("ls -l directory size: %q", out.String())
	}
}
