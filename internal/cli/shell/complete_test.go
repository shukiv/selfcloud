// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCompletionOfACommand(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("pw", 2, '\t')
	if !ok || line != "pwd " || pos != 4 {
		t.Fatalf("Tab on pw = %q, %d, %v; want %q, 4, true", line, pos, ok, "pwd ")
	}
	if _, _, ok := s.autoComplete(line, pos, 'a'); ok {
		t.Errorf("a key other than Tab was completed")
	}
}

func TestCompletionQuotesARemoteName(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "My Docs", "dir"))
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, _, ok := s.autoComplete("cd My", 5, '\t')
	if !ok {
		t.Fatal("Tab changed nothing")
	}
	if line != `cd "My Docs"/` {
		t.Errorf("line %q, want %q", line, `cd "My Docs"/`)
	}
	words, err := splitWords(line)
	if err != nil {
		t.Fatalf("splitWords(%q): %v", line, err)
	}
	if !slices.Equal(words, []string{"cd", "My Docs/"}) {
		t.Errorf("words %q", words)
	}
}

func TestCompletionOfTwoNamesAndASecondTab(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "abc1", "file"), node(testNodeB, "abc2", "file"))
	s, out, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("ls ab", 5, '\t')
	if !ok || line != "ls abc" || pos != 6 {
		t.Fatalf("first Tab = %q, %d, %v; want %q, 6, true", line, pos, ok, "ls abc")
	}
	line2, _, ok2 := s.autoComplete(line, pos, '\t')
	if ok2 || line2 != line {
		t.Errorf("second Tab changed the line to %q, want %q", line2, line)
	}
	if !strings.Contains(out.String(), "abc1") || !strings.Contains(out.String(), "abc2") {
		t.Errorf("matches not written: %q", out.String())
	}
}

func TestCompletionCache(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "file1", "file"), node(testNodeB, "file2", "file"))
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	now := time.Now()
	old := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = old })

	children := func() int {
		n := 0
		for _, call := range f.calls {
			if strings.Contains(call, "/children") {
				n++
			}
		}
		return n
	}

	s.autoComplete("get fi", 6, '\t')
	if got := children(); got != 1 {
		t.Fatalf("first Tab listed %d times, want 1", got)
	}
	s.autoComplete("get fi", 6, '\t')
	if got := children(); got != 1 {
		t.Errorf("second Tab listed %d times, want the cache", got)
	}

	calls := record(t, "mkdir", 0)
	if code, _ := s.exec("mkdir x"); code != 0 {
		t.Fatalf("mkdir exit %d", code)
	}
	_ = calls
	s.autoComplete("get fi", 6, '\t')
	if got := children(); got != 2 {
		t.Errorf("after mkdir the cache was not dropped: %d listings", got)
	}

	now = now.Add(31 * time.Second)
	s.autoComplete("get fi", 6, '\t')
	if got := children(); got != 3 {
		t.Errorf("after 31 s the cache was not dropped: %d listings", got)
	}
}

func TestCompletionListsAnUnsafeNameButNeverInsertsIt(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "bad\x1b[31m", "file"))
	s, out, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("ls bad", 6, '\t')
	if ok || line != "ls bad" {
		t.Fatalf("unsafe name was inserted: %q, %v", line, ok)
	}
	line2, _, ok2 := s.autoComplete(line, pos, '\t')
	if ok2 || line2 != "ls bad" {
		t.Errorf("second Tab changed the line: %q", line2)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("the listing holds an escape: %q", out.String())
	}
	if !strings.Contains(out.String(), "bad?[31m") {
		t.Errorf("the listing is not sanitised: %q", out.String())
	}
}

func TestCompletionInsertsANameWithADirectionMark(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "ש\u200eם", "file"))
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("get ש", len("get ש"), '\t')
	if !ok || line != "get שם " || pos != len("get שם ") {
		t.Fatalf("Tab on a marked name = %q, %d, %v; want %q, %d, true", line, pos, ok, "get שם ", len("get שם "))
	}

	stdin = strings.NewReader("get שם\n")
	if code := s.batch(); code != 0 {
		t.Fatalf("batch exit %d", code)
	}
	want := "/api/v1/nodes/" + testNodeA + "/content"
	for _, call := range f.calls {
		if strings.Contains(call, want) {
			return
		}
	}
	t.Errorf("the server did not see the download of %s: %v", testNodeA, f.calls)
}

func TestCompletionCommonStartStripsDirectionMarks(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "ab\u200fc.txt", "file"), node(testNodeB, "abd.txt", "file"))
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("get a", 5, '\t')
	if !ok || line != "get ab" || pos != len("get ab") {
		t.Fatalf("Tab on two names = %q, %d, %v; want %q, %d, true", line, pos, ok, "get ab", len("get ab"))
	}
}

func TestCompletionNeverInsertsANameWithAMarkAndAnEscape(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "bad\u200f\x1b[31m", "file"))
	s, out, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("ls bad", 6, '\t')
	if ok || line != "ls bad" {
		t.Fatalf("an unsafe name was inserted: %q, %v", line, ok)
	}
	line2, _, ok2 := s.autoComplete(line, pos, '\t')
	if ok2 || line2 != "ls bad" {
		t.Errorf("second Tab changed the line: %q", line2)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("the listing holds an escape: %q", out.String())
	}
	if !strings.Contains(out.String(), "bad?[31m") {
		t.Errorf("the listing is not sanitised: %q", out.String())
	}
}

func TestCompletionOfALocalName(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "localfile"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, _, ok := s.autoComplete("put loc", 7, '\t')
	if !ok || line != "put localfile " {
		t.Fatalf("Tab on a local name = %q, %v; want %q", line, ok, "put localfile ")
	}
}

func TestCompletionInsertsADashedNameAsAPath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "-r", "file"))
	s, _, _ := testSession(t, f)
	typeInput(s, "")

	line, pos, ok := s.autoComplete("get -", 5, '\t')
	if !ok || line != "get ./-r " || pos != len("get ./-r ") {
		t.Fatalf("Tab on a dashed name = %q, %d, %v; want %q, %d, true", line, pos, ok, "get ./-r ", len("get ./-r "))
	}

	stdin = strings.NewReader("get ./-r\n")
	if code := s.batch(); code != 0 {
		t.Fatalf("batch exit %d", code)
	}
	want := "/api/v1/nodes/" + testNodeA + "/content"
	for _, call := range f.calls {
		if strings.Contains(call, want) {
			return
		}
	}
	t.Errorf("the server did not see the download of %s: %v", testNodeA, f.calls)
}

func TestGetDashRStaysARecursiveOption(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "X", "dir"))
	s, _, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "get", 0)

	if code, _ := s.exec("get -r X"); code != 0 {
		t.Fatalf("get -r X exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), "-r", "--folder", testFolder, "/X")
	if !slices.Equal((*calls)[0], want) {
		t.Errorf("get -r X words %v; want %v", (*calls)[0], want)
	}
}
