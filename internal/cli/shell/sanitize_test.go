// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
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
