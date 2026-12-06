// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"strings"
	"testing"
)

func TestPathsAndPrompt(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "Docs", "dir"))
	f.on("/a", node(testNodeB, "b", "dir"))
	s, _, _ := testSession(t, f)

	if code, _ := s.exec("cd Docs"); code != 0 || s.path != "/Docs" {
		t.Fatalf("cd Docs: exit %d, path %q", code, s.path)
	}
	s.path, s.prev = "/", ""
	if code, _ := s.exec("cd .."); code != 0 || s.path != "/" {
		t.Fatalf("cd .. at the root: exit %d, path %q", code, s.path)
	}
	if code, _ := s.exec("cd /a/b"); code != 0 || s.path != "/a/b" || s.prev != "/" {
		t.Fatalf("cd /a/b: exit %d, path %q, previous %q", code, s.path, s.prev)
	}
	if code, _ := s.exec("cd -"); code != 0 || s.path != "/" || s.prev != "/a/b" {
		t.Fatalf("cd -: exit %d, path %q, previous %q", code, s.path, s.prev)
	}

	s.folderName, s.path = "My files", "/2024/2025/Trips"
	if got := s.prompt(); got != "drive:/My files/.../2025/Trips> " {
		t.Errorf("prompt = %q", got)
	}
	s.folderName = "\x1b[31m"
	if got := s.prompt(); strings.Contains(got, "\x1b") || !strings.Contains(got, "?[31m") {
		t.Errorf("prompt %q is not made safe", got)
	}
}

func TestBatchStopsAtTheFirstFailure(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "Docs", "dir"))
	f.on("/Docs")
	s, out, _ := testSession(t, f)
	calls := record(t, "mkdir", 0)
	statCalls := record(t, "stat", 0)
	stdin = strings.NewReader("cd Docs\nstat missing\nmkdir x\n")
	code := s.batch()
	if code != 4 {
		t.Fatalf("batch exit %d, want 4", code)
	}
	if len(*calls) != 0 || len(*statCalls) != 0 {
		t.Fatalf("mkdir %v, stat %v; want neither called", *calls, *statCalls)
	}
	if strings.Contains(out.String(), "drive") {
		t.Errorf("batch output holds a prompt: %q", out.String())
	}
}

func TestBatchRunsEveryGoodLine(t *testing.T) {
	f := newFakeDrive(t)
	s, out, _ := testSession(t, f)
	calls := record(t, "mkdir", 0)
	stdin = strings.NewReader("# note\n\n   \npwd\nmkdir x\n")
	if code := s.batch(); code != 0 {
		t.Fatalf("batch exit %d, want 0", code)
	}
	if len(*calls) != 1 {
		t.Fatalf("mkdir calls %v; want one", *calls)
	}
	if !strings.Contains(out.String(), "/My files") {
		t.Errorf("pwd output %q", out.String())
	}
}
