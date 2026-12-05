// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTreeFile(t *testing.T, dir, rel, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (l *live) childrenOf(path string) []nodeView {
	l.t.Helper()
	resp, body := l.call("GET", "/api/v1/folders/"+l.folder+"/children?path="+path, nil, nil)
	if resp.StatusCode != 200 {
		l.t.Fatalf("children at %s: %d %s", path, resp.StatusCode, body)
	}
	var page struct {
		Items []nodeView `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		l.t.Fatal(err)
	}
	return page.Items
}

func (l *live) nodeAt(path string) nodeView {
	l.t.Helper()
	dir, base := pathpkgSplit(path)
	items := l.childrenOf(dir)
	for _, v := range items {
		if v.Name == base {
			return v
		}
	}
	l.t.Fatalf("%s is not in %s", base, dir)
	return nodeView{}
}

func pathpkgSplit(p string) (string, string) {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "/", strings.TrimPrefix(p, "/")
	}
	return p[:i], p[i+1:]
}

func TestPutRecursiveSendsATreeOnceAndSkipsItAfter(t *testing.T) {
	oldLimit := hashSkipLimit
	hashSkipLimit = 1
	t.Cleanup(func() { hashSkipLimit = oldLimit })
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "sub/b.txt", "two")
	if err := os.Mkdir(filepath.Join(local, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--folder", l.folder, local)
	l.wantCode(res, 0)
	for _, want := range []string{"made\t" + top + "/", "made\t" + top + "/sub/", "made\t" + top + "/empty/",
		"sent\t" + top + "/a.txt\t", "sent\t" + top + "/sub/b.txt\t"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if got := l.nodeAt("/" + top + "/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("a.txt on the server is %q", l.content(got.ID))
	}
	before := len(l.childrenOf("/" + top))
	res = l.run(Put, "-r", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if strings.Contains(res.stdout, "\tsent\t") {
		t.Errorf("the second put sent again:\n%s", res.stdout)
	}
	if got := strings.Count(res.stdout, "skipped\t"+top+"/"); got != 2 {
		t.Errorf("%d files skipped, want 2:\n%s", got, res.stdout)
	}
	if after := len(l.childrenOf("/" + top)); after != before {
		t.Errorf("the second put changed the tree: %d nodes, was %d", after, before)
	}
}

func TestPutRecursiveReportsAConflictAndSkipsALink(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	l.upload("/tree", "a.txt", []byte("OTHER"), "fail")
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	if err := os.Symlink("a.txt", filepath.Join(local, "link")); err != nil {
		t.Fatal(err)
	}
	top := "tree"
	// The local directory takes the name tree, where a.txt already has other contents.
	res := l.run(Put, "-r", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if !strings.Contains(res.stdout, "failed\t"+top+"/a.txt\t"+top+"/a.txt exists with other contents") {
		t.Errorf("no conflict for a.txt:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, "sent\t"+top+"/b.txt\t") {
		t.Errorf("b.txt was not sent:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, "skipped\t"+top+"/link\tsymbolic link, not followed") {
		t.Errorf("the link was not skipped:\n%s", res.stdout)
	}
}

func TestPutRecursiveNeedsParentsForItsDestination(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--folder", l.folder, local, "/missing")
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "does not exist; pass --parents") {
		t.Errorf("stderr %q does not say how to make the destination", res.stderr)
	}
	res = l.run(Put, "-r", "--parents", "--folder", l.folder, local, "/missing")
	l.wantCode(res, 0)
	if got := l.nodeAt("/missing/" + filepath.Base(local) + "/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("a.txt is %q", l.content(got.ID))
	}
}

func TestPutRecursiveRefusesResumeAndJobsOutsideTheRange(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	res := l.run(Put, "-r", "--resume", "upl_aaaaaaaaaaaaaaaaaaaaaaaaaa", "--folder", l.folder, local)
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "--resume goes on with one file") {
		t.Errorf("stderr %q does not refuse resume with -r", res.stderr)
	}
	res = l.run(Put, "-r", "-j", "9", "--folder", l.folder, local)
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "1 to 8") {
		t.Errorf("stderr %q does not name the jobs range", res.stderr)
	}
}

func TestGetRecursiveFetchesSkipsAndOverwrites(t *testing.T) {
	oldLimit := hashSkipLimit
	hashSkipLimit = 1
	t.Cleanup(func() { hashSkipLimit = oldLimit })
	l := newLive(t, nil, nil)
	l.isolate()
	l.upload("/top", "a.txt", []byte("one"), "fail")
	l.upload("/top/sub", "b.txt", []byte("two"), "fail")
	top := l.nodeAt("/top")
	dest := t.TempDir()
	res := l.run(Get, "-r", top.ID, dest)
	l.wantCode(res, 0)
	for _, want := range []string{"made\ttop/", "made\ttop/sub/", "got\ttop/a.txt\t", "got\ttop/sub/b.txt\t"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dest, "top", "sub", "b.txt")); err != nil || string(b) != "two" {
		t.Errorf("top/sub/b.txt is %q, %v", b, err)
	}
	res = l.run(Get, "-r", top.ID, dest)
	l.wantCode(res, 0)
	if got := strings.Count(res.stdout, "skipped\ttop/"); got != 2 {
		t.Errorf("%d files skipped, want 2:\n%s", got, res.stdout)
	}
	if err := os.WriteFile(filepath.Join(dest, "top", "a.txt"), []byte("much longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = l.run(Get, "-r", top.ID, dest)
	l.wantCode(res, 7)
	if !strings.Contains(res.stdout, "failed\ttop/a.txt\ttop/a.txt exists with other contents; use --overwrite") {
		t.Errorf("no conflict for top/a.txt:\n%s", res.stdout)
	}
	res = l.run(Get, "-r", "--overwrite", top.ID, dest)
	l.wantCode(res, 0)
	if b, _ := os.ReadFile(filepath.Join(dest, "top", "a.txt")); string(b) != "one" {
		t.Errorf("top/a.txt is %q after --overwrite", b)
	}
}

func TestGetRecursiveRefusesALinkAtTheDestination(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	l.upload("/top", "a.txt", []byte("one"), "fail")
	top := l.nodeAt("/top")
	dest := t.TempDir()
	if err := os.Mkdir(filepath.Join(dest, "top"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dest, "top", "a.txt")); err != nil {
		t.Fatal(err)
	}
	res := l.run(Get, "-r", top.ID, dest)
	l.wantCode(res, 1)
	if !strings.Contains(res.stdout, "symbolic link at the destination") {
		t.Errorf("the link was followed or not named:\n%s", res.stdout)
	}
	if _, err := os.Lstat(filepath.Join(dest, "top", "a.txt")); err != nil {
		t.Errorf("the link was removed: %v", err)
	}
}

func TestRecursiveJSONHasOnlyTheReport(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--json", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if strings.Contains(res.stdout, "sent\t") || strings.Contains(res.stdout, "made\t") {
		t.Errorf("the JSON answer also has plain lines:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, `"sent"`) || !strings.Contains(res.stdout, `"made"`) {
		t.Errorf("the JSON answer has no report:\n%s", res.stdout)
	}
}

func TestGetRecursiveRefusesTheShareLinkPasswordFlag(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	res := l.run(Get, "-r", "--password-stdin", "nod_aaaaaaaaaaaaaaaaaaaaaaaaaa", t.TempDir())
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "--password-stdin goes with a share link") {
		t.Errorf("stderr %q does not refuse the password flag", res.stderr)
	}
}
