// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func safe(t *testing.T, label, text string) {
	t.Helper()
	if strings.Contains(text, "\x1b") {
		t.Errorf("%s printed an escape: %q", label, text)
	}
	if !strings.Contains(text, "?") {
		t.Errorf("%s printed no ?, so nothing was made safe: %q", label, text)
	}
}

func TestEveryNameIsSanitized(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "bad\x1b[31m", "file"), node(testNodeB, "dir\x1b[0m", "dir"))
	f.folders = []map[string]any{folder(testFolder, "My\x1b[31m files", "personal", "manager")}
	s, out, _ := testSession(t, f)
	s.folderName = "My\x1b[31m files"

	safe(t, "prompt", s.prompt())

	out.Reset()
	if code, _ := s.exec("ls"); code != 0 {
		t.Fatalf("ls exit %d", code)
	}
	safe(t, "ls", out.String())

	out.Reset()
	if code, _ := s.exec("ls -l"); code != 0 {
		t.Fatalf("ls -l exit %d", code)
	}
	safe(t, "ls -l", out.String())

	out.Reset()
	if code, _ := s.exec("folders"); code != 0 {
		t.Fatalf("folders exit %d", code)
	}
	safe(t, "folders", out.String())

	out.Reset()
	if code, _ := s.exec("pwd"); code != 0 {
		t.Fatalf("pwd exit %d", code)
	}
	safe(t, "pwd", out.String())

	out.Reset()
	s.c.Profile = "p\x1b[31m"
	s.printBanner()
	safe(t, "banner", out.String())
}

func TestEveryNameInTheNewOutputIsSanitized(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "bad\x1b[31m", "file"), node(testNodeB, "sub\x1b[0m.txt", "dir"))
	s, out, errOut := testSession(t, f)
	s.interactive = true
	typeInput(s, "")

	out.Reset()
	s.autoComplete("ls bad", 6, '\t')
	s.autoComplete("ls bad", 6, '\t')
	safe(t, "completion", out.String())

	out.Reset()
	if code, _ := s.exec("mget *.txt"); code != 0 {
		t.Fatalf("mget exit %d", code)
	}
	safe(t, "mget skipped", out.String())

	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Mkdir(filepath.Join(dir, "d\x1b[0m.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code, _ := s.exec("mput *.txt"); code != 0 {
		t.Fatalf("mput exit %d", code)
	}
	safe(t, "mput skipped", out.String())

	errOut.Reset()
	s.exec("l")
	if strings.Contains(errOut.String(), "\x1b") {
		t.Errorf("ambiguous list holds an escape: %q", errOut.String())
	}
}
