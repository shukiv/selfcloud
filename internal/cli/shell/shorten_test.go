// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/version"
)

func TestShortenedCommands(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "from", "file"))
	s, out, errOut := testSession(t, f)

	if code, _ := s.exec("pw"); code != exitcode.OK {
		t.Fatalf("pw exit %d", code)
	}
	if !strings.Contains(out.String(), "/My files") {
		t.Errorf("pw output %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code, _ := s.exec("l"); code != exitcode.Usage {
		t.Fatalf("l exit %d, want %d", code, exitcode.Usage)
	}
	message := errOut.String()
	if !strings.Contains(message, "ambiguous command: l (could be: ") {
		t.Errorf("l stderr %q", message)
	}
	for _, want := range []string{"lcd", "lls", "login", "logout", "lpwd", "ls"} {
		if !strings.Contains(message, want) {
			t.Errorf("l stderr %q lacks %q", message, want)
		}
	}

	for _, word := range []string{"rmd", "rmdi"} {
		errOut.Reset()
		if code, _ := s.exec(word + " x"); code != exitcode.Usage {
			t.Fatalf("%s exit %d, want %d", word, code, exitcode.Usage)
		}
		if !strings.Contains(errOut.String(), "type rmdir in full") {
			t.Errorf("%s stderr %q", word, errOut.String())
		}
	}

	errOut.Reset()
	if code, _ := s.exec("r x"); code != exitcode.Usage {
		t.Fatalf("r exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "type rm or rmdir in full") {
		t.Errorf("r stderr %q", errOut.String())
	}

	calls := record(t, "mv", 0)
	if code, _ := s.exec("ren from renamed"); code != exitcode.OK {
		t.Fatalf("ren exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), testNodeA, "--name", "renamed")
	if len(*calls) != 1 || !slices.Equal((*calls)[0], want) {
		t.Errorf("ren words %v; want %v", *calls, want)
	}
}

func TestBatchStopsAtAnUnsafeShortening(t *testing.T) {
	f := newFakeDrive(t)
	s, _, errOut := testSession(t, f)
	stdin = strings.NewReader("rmd x\n")
	if code := s.batch(); code != exitcode.Usage {
		t.Fatalf("batch exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "type rmdir in full") {
		t.Errorf("stderr %q", errOut.String())
	}
	for _, call := range f.calls {
		if strings.Contains(call, "trash") || strings.Contains(call, "DELETE") {
			t.Errorf("the server saw a trash call: %v", f.calls)
		}
	}
}

func TestHelpListAndColumns(t *testing.T) {
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)
	s.interactive = true
	if code, _ := s.exec("help"); code != exitcode.OK {
		t.Fatalf("help exit %d", code)
	}
	lines := strings.Split(out.String(), "\n")
	if lines[0] != helpIntro {
		t.Errorf("first line %q", lines[0])
	}
	if lines[1] != "" {
		t.Errorf("second line %q, want blank", lines[1])
	}
	for _, want := range []string{"dir", "ls", "mget", "mput", "pdir", "pls", "rmdir", "version"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help %q lacks %q", out.String(), want)
		}
	}
	columns := false
	for _, line := range lines[2:] {
		if len(strings.Fields(line)) > 1 {
			columns = true
			break
		}
	}
	if !columns {
		t.Errorf("help names are not in columns:\n%s", out.String())
	}

	s2, out2, _ := testSession(t, f)
	s2.interactive = false
	if code, _ := s2.exec("help"); code != exitcode.OK {
		t.Fatalf("batch help exit %d", code)
	}
	for _, line := range strings.Split(out2.String(), "\n")[2:] {
		if line != "" && len(strings.Fields(line)) != 1 {
			t.Errorf("batch help line %q has more than one name", line)
		}
	}
}

func TestShellPackageNamesNoOtherProgram(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	word := "nc" + "ftp"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(".", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), word) {
			t.Errorf("%s names %s", entry.Name(), word)
		}
	}
}

func TestDirPlsPdirVersion(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a.txt", "file"))
	s, out, _ := testSession(t, f)

	if code, _ := s.exec("dir"); code != exitcode.OK {
		t.Fatalf("dir exit %d", code)
	}
	if !strings.Contains(out.String(), "KIND") || !strings.Contains(out.String(), "a.txt") {
		t.Errorf("dir output %q", out.String())
	}

	out.Reset()
	if code, _ := s.exec("pls"); code != exitcode.OK {
		t.Fatalf("pls exit %d", code)
	}
	if strings.Contains(out.String(), "KIND") || !strings.Contains(out.String(), "a.txt") {
		t.Errorf("pls output %q", out.String())
	}

	out.Reset()
	if code, _ := s.exec("pdir"); code != exitcode.OK {
		t.Fatalf("pdir exit %d", code)
	}
	if !strings.Contains(out.String(), "KIND") {
		t.Errorf("pdir output %q", out.String())
	}

	out.Reset()
	if code, _ := s.exec("version"); code != exitcode.OK {
		t.Fatalf("version exit %d", code)
	}
	if out.String() != version.String()+"\n" {
		t.Errorf("version output %q, want %q", out.String(), version.String()+"\n")
	}
}

func TestRmdirRefusesAFileBeforeAsking(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "file", "file"))
	s, out, errOut := testSession(t, f)
	s.interactive = true
	calls := record(t, "rm", 0)
	typeInput(s, "y\r")
	if code, _ := s.exec("rmdir file"); code != exitcode.Usage {
		t.Fatalf("rmdir file exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "file is not a directory") {
		t.Errorf("stderr %q", errOut.String())
	}
	if strings.Contains(out.String(), "Move") {
		t.Errorf("the shell asked: %q", out.String())
	}
	if len(*calls) != 0 {
		t.Errorf("rm was called %v", *calls)
	}
}

func TestRmdirBatchNeedsYesAndRemovesADirectory(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "dir", "dir"))
	s, _, errOut := testSession(t, f)
	calls := record(t, "rm", 0)

	if code, _ := s.exec("rmdir dir"); code != exitcode.Usage {
		t.Fatalf("rmdir without -y exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "needs -y") {
		t.Errorf("stderr %q", errOut.String())
	}
	if len(*calls) != 0 {
		t.Fatalf("rm was called %v", *calls)
	}

	if code, _ := s.exec("rmdir -y dir"); code != exitcode.OK {
		t.Fatalf("rmdir -y exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), testNodeA, "--yes")
	if len(*calls) != 1 || !slices.Equal((*calls)[0], want) {
		t.Errorf("rmdir words %v; want %v", *calls, want)
	}
}
