// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/store"
)

func TestUploadKeyIncludesLocalFile(t *testing.T) {
	a := uploadRecord{Server: "server", Profile: "p", Folder: "f", Name: "same", Size: 1,
		Local: "/one/file", LocalModified: time.Unix(1, 0)}
	b := a
	b.Local = "/two/file"
	if uploadKey(a) == uploadKey(b) {
		t.Fatal("different local files share an upload key")
	}
}

func treeUploadWaitingForCommit(t *testing.T) (*live, []string) {
	t.Helper()
	cut := newCutter(false, 0, 512<<10)
	l := newLive(t, nil, cut)
	l.isolate()
	noWait(t)
	local := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(local, 0o700); err != nil {
		t.Fatal(err)
	}
	data := randomBytes(t, 2*mib)
	writeTreeFile(t, local, "a.bin", string(data))
	args := []string{"-r", "--name", "tree", "--folder", l.folder, "--piece-size", "1MiB", "-j", "1", local}
	first := l.run(Put, args...)
	if first.code == 0 {
		t.Fatalf("initial partial put unexpectedly succeeded: %s", first.stdout)
	}
	recs, _, err := listUploadRecords()
	if err != nil {
		t.Fatal(err)
	}
	var resumed uploadRecord
	for _, rec := range recs {
		if rec.Local == filepath.Join(local, "a.bin") {
			resumed = rec
			break
		}
	}
	if resumed.ID == "" || resumed.OnConflict != "fail" {
		t.Fatalf("initial upload record = %#v", resumed)
	}
	cut.setAfter(-1)
	var injected atomic.Bool
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && !injected.Load() {
			offset, _ := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
			if offset+r.ContentLength >= int64(len(data)) {
				l.upload("/tree", "a.bin", []byte("other bytes"), "fail")
				injected.Store(true)
			}
		}
		oldNext.ServeHTTP(w, r)
	}))
	waiting := l.run(Put, args...)
	l.wantCode(waiting, 3)
	if !injected.Load() {
		t.Fatalf("did not create a conflicting file during resume: %s", waiting.stderr)
	}
	return l, args
}

// commitCapture holds the body of the tree commit request, which the server's connection goroutine reads.
type commitCapture struct {
	mu     sync.Mutex
	bodies chan string
	count  int
}

func captureTreeCommitBody(l *live) *commitCapture {
	c := &commitCapture{bodies: make(chan string, 1)}
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commit") {
			b, _ := io.ReadAll(r.Body)
			c.mu.Lock()
			c.count++
			c.mu.Unlock()
			select {
			case c.bodies <- string(b):
			default:
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		oldNext.ServeHTTP(w, r)
	}))
	return c
}

// body waits for the commit request the server read, then fails if the run made more than one.
func (c *commitCapture) body(t *testing.T) string {
	t.Helper()
	var body string
	select {
	case body = <-c.bodies:
	case <-time.After(30 * time.Second):
		t.Fatal("no commit request was captured")
	}
	c.mu.Lock()
	count := c.count
	c.mu.Unlock()
	if count > 1 {
		t.Fatalf("captured %d commit requests, want one", count)
	}
	return body
}

func TestPutTreeResumeReplaceCommitsWithCurrentConflictChoice(t *testing.T) {
	l, args := treeUploadWaitingForCommit(t)
	capture := captureTreeCommitBody(l)
	res := l.run(Put, append(args, "--replace")...)
	l.wantCode(res, 0)
	body := capture.body(t)
	var doc map[string]string
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc["on_conflict"] != "replace" {
		t.Fatalf("commit body %q, error %v", body, err)
	}
}

func TestPutTreeDefaultResumeKeepsEmptyConflictCommit(t *testing.T) {
	l, args := treeUploadWaitingForCommit(t)
	conflict := l.nodeAt("/tree/a.bin")
	l.wantCode(l.run(Rm, conflict.ID, "--yes"), 0)
	capture := captureTreeCommitBody(l)
	res := l.run(Put, args...)
	l.wantCode(res, 0)
	body := capture.body(t)
	if body == "" {
		t.Fatal("no commit request was captured")
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil || len(doc) != 0 {
		t.Fatalf("commit body %q, error %v", body, err)
	}
}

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

func TestPutTreeBandwidthLimitSharedAcrossFiles(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	dir := filepath.Join(t.TempDir(), "music")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const each = 512 << 10
	for i := 0; i < 4; i++ {
		name := filepath.Join(dir, fmt.Sprintf("file-%d.bin", i))
		if err := os.WriteFile(name, randomBytes(t, each), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	res := l.run(Put, "-r", dir, "--folder", l.folder, "-j", "4", "--bwlimit", "256K")
	elapsed := time.Since(started)
	l.wantCode(res, 0)
	rate := float64(4*each) / elapsed.Seconds()
	t.Logf("shared upload rate: %d bytes in %s = %.0f bytes/s", 4*each, elapsed.Round(time.Millisecond), rate)
	// The floor proves the cap is shared (unshared, 4 files finish in about 2 s). The ceiling only catches a cap
	// applied twice (16 s or more): a busy machine running the race build adds seconds of upload work beyond 8 s.
	if elapsed < 6_400*time.Millisecond || elapsed > 14*time.Second {
		t.Fatalf("4 files, 2 MiB total at 256 KiB/s took %s (measured %.0f bytes/s), want 6.4-14s",
			elapsed, rate)
	}
}

func TestPutBandwidthLimitDoesNotTripShortStallWatch(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := writeLocal(t, "paced.bin", randomBytes(t, mib))
	res := l.run(Put, local, "--folder", l.folder, "--piece-size", "1MiB", "--stall-timeout", "2s",
		"--bwlimit", "64K")
	l.wantCode(res, 0)
	if got := countCalls(l.rec.all(), "PATCH /api/v1/uploads/{upl}"); got != 1 {
		t.Fatalf("PATCH attempts = %d, want one with pacing below the stall limit", got)
	}
}

func TestPutBandwidthTranscript(t *testing.T) {
	if os.Getenv("SELFCLOUD_BW1_TRANSCRIPT") != "1" {
		t.Skip("run only to record the requested terminal transcript")
	}
	l := newLive(t, nil, nil)
	l.isolate()
	oldTerminal := IsTerminal
	IsTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { IsTerminal = oldTerminal })
	dir := filepath.Join(t.TempDir(), "music")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		name := filepath.Join(dir, fmt.Sprintf("track-%d.bin", i))
		if err := os.WriteFile(name, randomBytes(t, 5*mib), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprintln(os.Stdout, "$ selfcloud put -r music --bwlimit 2M -j 4")
	args := []string{"-r", dir, "--folder", l.folder, "--bwlimit", "2M", "-j", "4", "--url", l.url}
	if code := Put(args, os.Stdout, os.Stderr); code != 0 {
		t.Fatalf("put -r exited %d", code)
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

func (l *live) childrenOfEscaped(path string) []nodeView {
	l.t.Helper()
	resp, body := l.call("GET", "/api/v1/folders/"+l.folder+"/children?path="+url.QueryEscape(path), nil, nil)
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

func (l *live) nodeAtEscaped(path string) nodeView {
	l.t.Helper()
	dir, base := pathpkgSplit(path)
	for _, v := range l.childrenOfEscaped(dir) {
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
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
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
	res = l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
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

func TestRecursiveDefaultNonTerminalOutputIsExact(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	top := filepath.Base(local)
	put := l.run(Put, "-r", "--name", top, "--folder", l.folder, local)
	l.wantCode(put, 0)
	if put.stdout != "" || put.stderr != "1 files: 1 sent, 0 skipped, 0 failed (3 B in 0:00)\n" {
		t.Fatalf("put default output = stdout %q stderr %q", put.stdout, put.stderr)
	}
	node := l.nodeAt("/" + top)
	dest := t.TempDir()
	get := l.run(Get, "-r", node.ID, dest)
	l.wantCode(get, 0)
	if get.stdout != "" || get.stderr != "1 files: 1 got, 0 skipped, 0 failed (3 B in 0:00)\n" {
		t.Fatalf("get default output = stdout %q stderr %q", get.stdout, get.stderr)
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
	res := l.run(Put, "-r", "--verbose", "--name", "tree", "--folder", l.folder, local)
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
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local, "/missing")
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "does not exist; pass --parents") {
		t.Errorf("stderr %q does not say how to make the destination", res.stderr)
	}
	res = l.run(Put, "-r", "--verbose", "--parents", "--folder", l.folder, local, "/missing")
	l.wantCode(res, 0)
	if got := l.nodeAt("/missing/" + filepath.Base(local) + "/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("a.txt is %q", l.content(got.ID))
	}
}

func TestPutRecursiveRefusesResumeAndJobsOutsideTheRange(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	res := l.run(Put, "-r", "--verbose", "--resume", "upl_aaaaaaaaaaaaaaaaaaaaaaaaaa", "--folder", l.folder, local)
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "--resume goes on with one file") {
		t.Errorf("stderr %q does not refuse resume with -r", res.stderr)
	}
	res = l.run(Put, "-r", "--verbose", "-j", "9", "--folder", l.folder, local)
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
	res := l.run(Get, "-r", "--verbose", top.ID, dest)
	l.wantCode(res, 0)
	for _, want := range []string{"made\ttop/", "made\ttop/sub/", "got\ttop/a.txt\t3\n", "got\ttop/sub/b.txt\t3\n"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if strings.Contains(res.stdout, "got\ttop/a.txt\t3\t") {
		t.Errorf("the got line carries the SHA-256 and checked fields:\n%s", res.stdout)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "top", "sub", "b.txt")); err != nil || string(b) != "two" {
		t.Errorf("top/sub/b.txt is %q, %v", b, err)
	}
	res = l.run(Get, "-r", "--verbose", top.ID, dest)
	l.wantCode(res, 0)
	if got := strings.Count(res.stdout, "skipped\ttop/"); got != 2 {
		t.Errorf("%d files skipped, want 2:\n%s", got, res.stdout)
	}
	if err := os.WriteFile(filepath.Join(dest, "top", "a.txt"), []byte("much longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = l.run(Get, "-r", "--verbose", top.ID, dest)
	l.wantCode(res, 7)
	if !strings.Contains(res.stdout, "failed\ttop/a.txt\ttop/a.txt exists with other contents; use --overwrite") {
		t.Errorf("no conflict for top/a.txt:\n%s", res.stdout)
	}
	res = l.run(Get, "-r", "--verbose", "--overwrite", top.ID, dest)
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
	res := l.run(Get, "-r", "--verbose", top.ID, dest)
	l.wantCode(res, 2)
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
	res := l.run(Put, "-r", "--verbose", "--json", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if strings.Contains(res.stdout, "sent\t") || strings.Contains(res.stdout, "made\t") {
		t.Errorf("the JSON answer also has plain lines:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, `"sent"`) || !strings.Contains(res.stdout, `"made"`) {
		t.Errorf("the JSON answer has no report:\n%s", res.stdout)
	}
}

func TestPutRecursiveRetriesAPieceWithRetryAfter(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	oldNext := l.rec.getNext()
	var patches atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && patches.Add(1) <= 2 {
			w.Header().Set("Retry-After", "0")
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if got := patches.Load(); got != 3 {
		t.Fatalf("%d PATCHes, want 3", got)
	}
	if !strings.Contains(res.stdout, "sent\ttree/a.txt\t") {
		t.Errorf("a.txt was not sent:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 files: 1 sent, 0 skipped, 0 failed") {
		t.Errorf("the summary does not count the sent file: %q", res.stderr)
	}
}

func TestPutRecursiveFailsAFileAfterMaxTries(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	oldNext := l.rec.getNext()
	var patches atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && patches.Add(1) <= maxTries {
			w.Header().Set("Retry-After", "0")
			writeErr(w, http.StatusInternalServerError, "failed", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := patches.Load(); got != maxTries+1 {
		t.Fatalf("%d PATCHes, want %d failures and one success", got, maxTries)
	}
	if !strings.Contains(res.stdout, "sent\ttree/b.txt\t") {
		t.Errorf("b.txt was not sent:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\t") {
		t.Errorf("a.txt did not fail:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 sent, 0 skipped, 1 failed") ||
		!strings.Contains(res.stderr, "failed: tree/a.txt: ") {
		t.Errorf("the summary and failure line are not on stderr: %q", res.stderr)
	}
}

func TestPutRecursiveSummaryIsOnStandardError(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	if err := os.Symlink("a.txt", filepath.Join(local, "link")); err != nil {
		t.Fatal(err)
	}
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 0)
	for _, line := range strings.Split(strings.TrimSuffix(res.stdout, "\n"), "\n") {
		if !strings.HasPrefix(line, "made\t") && !strings.HasPrefix(line, "sent\t") &&
			!strings.HasPrefix(line, "skipped\t") {
			t.Errorf("stdout line %q is not an item line", line)
		}
	}
	if want := "2 files: 1 sent, 1 skipped, 0 failed (3 B in 0:00)\n"; res.stderr != want {
		t.Fatalf("stderr = %q, want %q", res.stderr, want)
	}
}

func TestPutRecursiveFailedSummarySanitizesTheName(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	// The ESC is a control character, which is dropped from the local name, so the name becomes ".." and is refused. The
	// failed path is the original local name, which the output must sanitize.
	writeTreeFile(t, local, "\x1b..", "one")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--quiet", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if strings.ContainsRune(res.stderr, '\x1b') {
		t.Fatalf("stderr has an ESC byte: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "failed: tree/?..: ") {
		t.Errorf("the failed path is not sanitized: %q", res.stderr)
	}
}

func TestPutRecursiveMadeDirectoryMakesAPartialFailure(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			writeErr(w, http.StatusBadRequest, "invalid", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--quiet", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if !strings.Contains(res.stdout, "made\ttree/") {
		t.Errorf("the directory was not made:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 files: 0 sent, 0 skipped, 1 failed") {
		t.Errorf("the summary does not show the failed file: %q", res.stderr)
	}
}

func TestCommaGroupsThousands(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1340: "1,340", 1234567: "1,234,567"} {
		if got := comma(n); got != want {
			t.Errorf("comma(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestGetRecursiveAllFailedUsesTheirCommonCode(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	l.upload("/all", "a.txt", []byte("one"), "fail")
	l.upload("/all", "b.txt", []byte("two"), "fail")
	top := l.nodeAt("/all")
	dest := t.TempDir()
	writeTreeFile(t, dest, "all/a.txt", "DIFFERENT")
	writeTreeFile(t, dest, "all/b.txt", "DIFFERENT")
	res := l.run(Get, "-r", "--verbose", "--quiet", top.ID, dest)
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "2 files: 0 got, 0 skipped, 2 failed") ||
		!strings.Contains(res.stderr, "failed: all/a.txt: ") ||
		!strings.Contains(res.stderr, "failed: all/b.txt: ") {
		t.Errorf("the summary and failure lines are not on stderr: %q", res.stderr)
	}
	for _, line := range strings.Split(strings.TrimSuffix(res.stdout, "\n"), "\n") {
		if !strings.HasPrefix(line, "failed\t") {
			t.Errorf("stdout line %q is not an item line", line)
		}
	}

	l.upload("/mix", "a.txt", []byte("one"), "fail")
	l.upload("/mix", "b.txt", []byte("two"), "fail")
	top = l.nodeAt("/mix")
	dest = t.TempDir()
	writeTreeFile(t, dest, "mix/a.txt", "DIFFERENT")
	res = l.run(Get, "-r", "--verbose", "--quiet", top.ID, dest)
	l.wantCode(res, 7)
	if !strings.Contains(res.stdout, "got\tmix/b.txt\t3\n") || !strings.Contains(res.stdout, "failed\tmix/a.txt\t") {
		t.Errorf("the mixed result is not in stdout:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 got, 0 skipped, 1 failed") {
		t.Errorf("the mixed summary is not on stderr: %q", res.stderr)
	}

	l.upload("/mixedfail", "a.txt", []byte("one"), "fail")
	l.upload("/mixedfail", "b.txt", []byte("two"), "fail")
	top = l.nodeAt("/mixedfail")
	dest = t.TempDir()
	writeTreeFile(t, dest, "mixedfail/a.txt", "DIFFERENT")
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content") {
			writeErr(w, http.StatusNotFound, "not_found", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	res = l.run(Get, "-r", "--verbose", "--quiet", top.ID, dest)
	l.wantCode(res, 1)
	if !strings.Contains(res.stderr, "2 files: 0 got, 0 skipped, 2 failed") {
		t.Errorf("the mixed-failure summary is not on stderr: %q", res.stderr)
	}
}

func TestPutRecursiveCtrlCPrintsSummaryAndStops(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	t.Setenv("TERM", "xterm")
	oldTerm := IsTerminal
	IsTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { IsTerminal = oldTerm })
	oldWidth, oldHeight := treeWidth, treeHeight
	treeWidth, treeHeight = func() int { return 80 }, func() int { return 24 }
	t.Cleanup(func() { treeWidth, treeHeight = oldWidth, oldHeight })
	noWait(t)
	oldNext := l.rec.getNext()
	var patches atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && patches.Add(1) == 2 {
			cancel()
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	if !strings.Contains(res.stdout, "sent\ttree/a.txt\t") {
		t.Errorf("a.txt was not sent before the stop:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 files: 1 sent, 0 skipped, 0 failed (3 B in 0:00)") ||
		!strings.Contains(res.stderr, "stopped; the upload is kept") {
		t.Errorf("the stopped run has no summary and stopped line: %q", res.stderr)
	}
	summaryAt := strings.Index(res.stderr, "1 files:")
	if summaryAt < 0 || !hasFinalPanelClear(res.stderr[:summaryAt]) {
		t.Errorf("the progress panel was not cleared: %q", res.stderr)
	}
}

func TestGetRecursiveCtrlCPrintsSummaryAndStops(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	t.Setenv("TERM", "xterm")
	oldTerm := IsTerminal
	IsTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { IsTerminal = oldTerm })
	oldWidth, oldHeight := treeWidth, treeHeight
	treeWidth, treeHeight = func() int { return 80 }, func() int { return 24 }
	t.Cleanup(func() { treeWidth, treeHeight = oldWidth, oldHeight })
	l.upload("/tree", "a.txt", []byte("one"), "fail")
	l.upload("/tree", "b.txt", []byte("two"), "fail")
	top := l.nodeAt("/tree")
	oldNext := l.rec.getNext()
	var contents atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content") && contents.Add(1) == 2 {
			cancel()
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	dest := t.TempDir()
	res := l.run(Get, "-r", "--verbose", "-j", "1", top.ID, dest)
	l.wantCode(res, 130)
	if !strings.Contains(res.stdout, "got\ttree/a.txt\t3\n") {
		t.Errorf("a.txt was not fetched before the stop:\n%s", res.stdout)
	}
	if !strings.Contains(res.stderr, "1 files: 1 got, 0 skipped, 0 failed (3 B in 0:00)") ||
		!strings.Contains(res.stderr, "stopped; the part file is kept") {
		t.Errorf("the stopped run has no summary and stopped line: %q", res.stderr)
	}
	summaryAt := strings.Index(res.stderr, "1 files:")
	if summaryAt < 0 || !hasFinalPanelClear(res.stderr[:summaryAt]) {
		t.Errorf("the progress panel was not cleared: %q", res.stderr)
	}
}

func hasFinalPanelClear(beforeSummary string) bool {
	return regexp.MustCompile(`\x1b\[[0-9]+A\x1b\[J$`).MatchString(beforeSummary)
}

func TestGetRecursiveRefusesTheShareLinkPasswordFlag(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	res := l.run(Get, "-r", "--verbose", "--password-stdin", "nod_aaaaaaaaaaaaaaaaaaaaaaaaaa", t.TempDir())
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "--password-stdin goes with a share link") {
		t.Errorf("stderr %q does not refuse the password flag", res.stderr)
	}
}

func TestPutRecursiveDropsInvisibleCharactersAndSaysSo(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "Radioactivity - s\u200bt/a\u200b.txt", "one")
	writeTreeFile(t, local, "c.txt", "two")
	top := filepath.Base(local)
	renamedDir := "Radioactivity - st"
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	for _, want := range []string{
		"renamed\t" + top + "/" + renamedDir + "/\tinvisible characters removed from the local name\n",
		"renamed\t" + top + "/" + renamedDir + "/a.txt\tinvisible characters removed from the local name\n",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if strings.Contains(res.stdout, "renamed\t"+top+"/c.txt") {
		t.Errorf("c.txt was reported renamed:\n%s", res.stdout)
	}
	if got := l.nodeAtEscaped("/" + top + "/" + renamedDir + "/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("the renamed file is %q", l.content(got.ID))
	}
	if got := l.nodeAt("/" + top + "/c.txt"); string(l.content(got.ID)) != "two" {
		t.Errorf("c.txt is %q", l.content(got.ID))
	}

	jsonRes := l.run(Put, "-r", "--verbose", "--json", "--folder", l.folder, local)
	l.wantCode(jsonRes, 0)
	var doc struct {
		Renamed []string `json:"renamed"`
	}
	if err := json.Unmarshal([]byte(jsonRes.stdout), &doc); err != nil {
		t.Fatalf("the JSON answer is not a report: %v\n%s", err, jsonRes.stdout)
	}
	for _, want := range []string{top + "/" + renamedDir + "/", top + "/" + renamedDir + "/a.txt"} {
		found := false
		for _, got := range doc.Renamed {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("the JSON renamed list does not hold %q: %v", want, doc.Renamed)
		}
	}
}

func TestPutRecursiveMapsControlCharactersAndSaysSo(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "Disc\u0092s/a\u0092.mp3", "one")
	top := filepath.Base(local)
	renamedDir := "Disc\u2019s"
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	for _, want := range []string{
		"renamed\t" + top + "/" + renamedDir + "/\tcontrol characters replaced or removed from the local name\n",
		"renamed\t" + top + "/" + renamedDir + "/a\u2019.mp3\tcontrol characters replaced or removed from the local name\n",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if got := l.nodeAtEscaped("/" + top + "/" + renamedDir + "/a\u2019.mp3"); string(l.content(got.ID)) != "one" {
		t.Errorf("the mapped file is %q", l.content(got.ID))
	}
}

func TestPutRecursiveRenamedTreeIsSkippedOnASecondRun(t *testing.T) {
	oldLimit := hashSkipLimit
	hashSkipLimit = 1
	t.Cleanup(func() { hashSkipLimit = oldLimit })
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "Radioactivity - s\u200bt/a\u200b.txt", "one")
	writeTreeFile(t, local, "c.txt", "two")
	top := filepath.Base(local)
	l.wantCode(l.run(Put, "-r", "--verbose", "--folder", l.folder, local), 0)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if strings.Contains(res.stdout, "sent\t") {
		t.Errorf("the second put sent again:\n%s", res.stdout)
	}
	if got := strings.Count(res.stdout, "skipped\t"); got != 2 {
		t.Errorf("%d files skipped, want 2:\n%s", got, res.stdout)
	}
	if got := l.nodeAtEscaped("/" + top + "/Radioactivity - st/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("the file changed on the second put: %q", l.content(got.ID))
	}
}

func TestPutRecursiveSiblingsThatBecomeTheSameName(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "st.txt", "one")
	writeTreeFile(t, local, "s\u200bt.txt", "two")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := strings.Count(res.stdout, "sent\t"); got != 1 {
		t.Errorf("%d files sent, want 1:\n%s", got, res.stdout)
	}
	want := "failed\t" + top + "/st.txt\tanother local item in this directory has the same name once invisible " +
		"characters are removed\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if got := l.nodeAt("/" + top + "/st.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("the sent file is %q, want one", l.content(got.ID))
	}
	if items := l.childrenOf("/" + top); len(items) != 1 || items[0].Name != "st.txt" {
		t.Errorf("the directory holds %v, want only st.txt", items)
	}
}

func TestPutRecursiveRenamesTheTopDirectory(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := filepath.Join(t.TempDir(), "x\u200by")
	if err := os.Mkdir(local, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	want := "renamed\txy/\tinvisible characters removed from the local name\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if got := l.nodeAt("/xy/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("xy/a.txt is %q", l.content(got.ID))
	}
}

func TestPutRecursiveRefusesADirectoryThatBecomesDotDot(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "..\u200b/inside.txt", "one")
	writeTreeFile(t, local, "ok.txt", "two")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 7)
	want := "failed\t" + top + "/..?\tcannot send: the name may not be . or ..\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if items := l.childrenOf("/"); len(items) != 1 || items[0].Name != top {
		t.Errorf("the folder's root holds %v, want only %s", items, top)
	}
	items := l.childrenOf("/" + top)
	if len(items) != 1 || items[0].Name != "ok.txt" {
		t.Errorf("the target holds %v, want only ok.txt", items)
	}
}

func TestPutRecursiveRefusesANameThatLeavesNothing(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "\u200b", "one")
	writeTreeFile(t, local, "ok.txt", "two")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 7)
	want := "failed\t" + top + "/?\tcannot send: the name has nothing left after removing invisible characters and spaces\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if !strings.Contains(res.stdout, "sent\t"+top+"/ok.txt\t") {
		t.Errorf("ok.txt was not sent:\n%s", res.stdout)
	}
	if items := l.childrenOf("/" + top); len(items) != 1 || items[0].Name != "ok.txt" {
		t.Errorf("the target holds %v, want only ok.txt", items)
	}
}

func TestPutRecursiveKeepsTheOrderOfABidiOverrideName(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "abc\u202Etxt.exe", "one")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	want := "renamed\t" + top + "/abctxt.exe\tinvisible characters removed from the local name\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if got := l.nodeAt("/" + top + "/abctxt.exe"); string(l.content(got.ID)) != "one" {
		t.Errorf("abctxt.exe is %q", l.content(got.ID))
	}
}

func TestPutRecursiveStripsTheSpacesAtTheEndsAndSaysSo(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "dir /a.txt", "one")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	want := "renamed\t" + top + "/dir/\tspaces removed from the ends of the local name\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
	if got := l.nodeAt("/" + top + "/dir/a.txt"); string(l.content(got.ID)) != "one" {
		t.Errorf("the file under dir is %q", l.content(got.ID))
	}
}

func TestPutRecursiveSaysBothChangesWhenThereAreBoth(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "abc\u200b ", "one")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 0)
	want := "renamed\t" + top + "/abc\tinvisible characters and the spaces at its ends removed from the local name\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
	}
}

func TestPutRecursiveRefusesNamesOfOnlySpaces(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "   /inside.txt", "one")
	writeTreeFile(t, local, " \u200b ", "two")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 7)
	const empty = "cannot send: the name has nothing left after removing invisible characters and spaces"
	if got := strings.Count(res.stdout, empty); got != 2 {
		t.Errorf("the empty-name refusal was reported %d time(s), want 2:\n%s", got, res.stdout)
	}
	if strings.Contains(res.stdout, "inside.txt") {
		t.Errorf("the refused directory was walked:\n%s", res.stdout)
	}
	if items := l.childrenOf("/" + top); len(items) != 0 {
		t.Errorf("the target holds %v, want nothing", items)
	}
}

func TestPutRecursiveRefusesDirectoriesThatStripToDotDot(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	oldNext := l.rec.getNext()
	var remotePaths []string
	var remotePathsMu sync.Mutex
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/directories"):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				l.t.Error(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var doc struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(body, &doc); err != nil {
				l.t.Error(err)
			}
			remotePathsMu.Lock()
			remotePaths = append(remotePaths, doc.Path)
			remotePathsMu.Unlock()
		case strings.HasSuffix(r.URL.Path, "/children"):
			remotePathsMu.Lock()
			remotePaths = append(remotePaths, r.URL.Query().Get("path"))
			remotePathsMu.Unlock()
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, ".. /inside.txt", "one")
	writeTreeFile(t, local, " ../also.txt", "two")
	writeTreeFile(t, local, "ok.txt", "three")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := strings.Count(res.stdout, "cannot send: the name may not be . or .."); got != 2 {
		t.Errorf("the dot-dot refusal was reported %d time(s), want 2:\n%s", got, res.stdout)
	}
	if !strings.Contains(res.stdout, "sent\ttree/ok.txt\t") {
		t.Errorf("ok.txt was not sent:\n%s", res.stdout)
	}
	remotePathsMu.Lock()
	paths := append([]string(nil), remotePaths...)
	remotePathsMu.Unlock()
	for _, p := range paths {
		if p != "/tree" && !strings.HasPrefix(p, "/tree/") {
			t.Errorf("a request went outside the target: %q", p)
		}
		if strings.Contains(p, "..") {
			t.Errorf("a request carried a dot-dot path: %q", p)
		}
	}
	items := l.childrenOf("/tree")
	if len(items) != 1 || items[0].Name != "ok.txt" {
		t.Errorf("the target holds %v, want only ok.txt", items)
	}
}

func TestPutRecursiveSiblingNamesThatStripToOneKeepTheFirst(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a/first.txt", "one")
	writeTreeFile(t, local, "a /second.txt", "two")
	writeTreeFile(t, local, "b", "three")
	writeTreeFile(t, local, "b ", "four")
	top := filepath.Base(local)
	res := l.run(Put, "-r", "--verbose", "--folder", l.folder, local)
	l.wantCode(res, 7)
	for _, want := range []string{
		"sent\t" + top + "/a/first.txt\t",
		"sent\t" + top + "/b\t",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if strings.Contains(res.stdout, "second.txt") {
		t.Errorf("the colliding directory was walked:\n%s", res.stdout)
	}
	if got := strings.Count(res.stdout, "another local item in this directory has the same name"); got != 2 {
		t.Errorf("the collision was reported %d time(s), want 2:\n%s", got, res.stdout)
	}
	if items := l.childrenOf("/" + top + "/a"); len(items) != 1 || items[0].Name != "first.txt" {
		t.Errorf("a holds %v, want only first.txt", items)
	}
	if got := l.nodeAt("/" + top + "/b"); string(l.content(got.ID)) != "three" {
		t.Errorf("b is %q, want the first file's contents", l.content(got.ID))
	}
}

func TestPutRecursiveStopDuringTheDirectoryPhaseFailsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	local := t.TempDir()
	writeTreeFile(t, local, "one/a.txt", "one")
	writeTreeFile(t, local, "two/b.txt", "two")
	reached := make(chan struct{})
	cancelled := make(chan struct{})
	go func() {
		<-reached
		cancel()
		close(cancelled)
	}()
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/directories") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				l.t.Error(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var doc struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(body, &doc); err == nil && doc.Path == "/tree/two" {
				close(reached)
				<-cancelled
				writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
				return
			}
		}
		oldNext.ServeHTTP(w, r)
	}))
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	for _, line := range strings.Split(res.stderr, "\n") {
		if strings.Contains(line, "cancelled") || strings.HasPrefix(line, "failed:") {
			t.Errorf("the stopped run reported a stopped item: %q", line)
		}
	}
	if got := strings.Count(res.stderr, "stopped; the upload is kept"); got != 1 {
		t.Errorf("the stopped line was printed %d time(s): %q", got, res.stderr)
	}
}

func TestPutRecursiveCtrlCListsNoStoppedFailureAndResumes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	var patches atomic.Int32
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && patches.Add(1) == 2 {
			cancel()
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	if !strings.Contains(res.stdout, "sent\ttree/a.txt\t") {
		t.Errorf("a.txt was not sent before the stop:\n%s", res.stdout)
	}
	for _, line := range strings.Split(res.stderr, "\n") {
		if strings.Contains(line, "cancelled") || strings.HasPrefix(line, "failed:") {
			t.Errorf("the stopped run reported a stopped item: %q", line)
		}
	}
	if got := strings.Count(res.stderr, "stopped; the upload is kept"); got != 1 {
		t.Errorf("the stopped line was printed %d time(s): %q", got, res.stderr)
	}
	ctx, cancel = context.WithCancel(context.Background())
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	res = l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if !strings.Contains(res.stdout, "skipped\ttree/a.txt\t") {
		t.Errorf("the second run did not skip a.txt:\n%s", res.stdout)
	}
	if !strings.Contains(res.stdout, "sent\ttree/b.txt\t") {
		t.Errorf("the second run did not send b.txt:\n%s", res.stdout)
	}
}

func TestGetRecursiveStopDuringTheScanPrintsNoCancelledFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	l.upload("/tree", "a.txt", []byte("one"), "fail")
	l.upload("/tree", "b.txt", []byte("two"), "fail")
	top := l.nodeAt("/tree")
	reached := make(chan struct{})
	cancelled := make(chan struct{})
	go func() {
		<-reached
		cancel()
		close(cancelled)
	}()
	oldNext := l.rec.getNext()
	var blocked sync.Once
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/children") {
			blocked.Do(func() {
				close(reached)
				<-cancelled
			})
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	res := l.run(Get, "-r", "--verbose", "--quiet", top.ID, t.TempDir())
	l.wantCode(res, 130)
	for _, line := range strings.Split(res.stderr, "\n") {
		if strings.Contains(line, "cancelled") || strings.HasPrefix(line, "failed:") {
			t.Errorf("the stopped run reported a stopped item: %q", line)
		}
	}
	if got := strings.Count(res.stderr, "stopped; the part file is kept"); got != 1 {
		t.Errorf("the stopped line was printed %d time(s): %q", got, res.stderr)
	}
}

// TestPutRecursiveWaitsOutRateLimitedCreates: the first three creations are refused with 429 rate_limited and a
// Retry-After, then the server starts uploads again, so every file is sent and none fails.
func TestPutRecursiveWaitsOutRateLimitedCreates(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noSleep(t)
	oldNext := l.rec.getNext()
	var creates atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" && creates.Add(1) <= 3 {
			w.Header().Set("Retry-After", "1")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 0)
	if strings.Contains(res.stdout, "failed\t") || strings.Contains(res.stderr, "failed:") {
		t.Errorf("a file failed though the server started uploads again:\n%s\n%s", res.stdout, res.stderr)
	}
	for _, want := range []string{"sent\ttree/a.txt\t", "sent\ttree/b.txt\t"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
	if got := creates.Load(); got != 5 {
		t.Errorf("%d creations, want 5: three refused and two started", got)
	}
}

// TestPutRecursiveStopsStartingFilesAtTheRateLimitCap: every creation is refused with rate_limited and a 30-second
// Retry-After, so the first file gives up at the ten-minute cap, the other four files are not started, and one stop
// line is printed.
func TestPutRecursiveStopsStartingFilesAtTheRateLimitCap(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	l := newLive(t, nil, nil)
	l.isolate()
	noSleep(t)
	oldNext := l.rec.getNext()
	var creates atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			creates.Add(1)
			w.Header().Set("Retry-After", "30")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		writeTreeFile(t, local, name, "x")
	}
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := creates.Load(); got != 21 {
		t.Errorf("%d creations, want 21: twenty waits of 30 s, then the cap", got)
	}
	wantSummary := "5 files: 0 sent, 0 skipped, 1 failed, 4 not started (0 B in 0:00)\n"
	if !strings.Contains(res.stderr, wantSummary) {
		t.Errorf("stderr %q does not hold the summary %q", res.stderr, wantSummary)
	}
	wantStop := "selfcloud: the server kept refusing new uploads for 10 minutes; stopped. Run the same command again " +
		"later to continue.\n"
	if !strings.Contains(res.stderr, wantStop) {
		t.Errorf("stderr %q does not hold the stop line %q", res.stderr, wantStop)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\tthe server says rate_limited (HTTP 429)\n") {
		t.Errorf("the tripping file is not failed with its 429 message:\n%s", res.stdout)
	}
	for _, name := range []string{"b.txt", "c.txt", "d.txt", "e.txt"} {
		if strings.Contains(res.stdout, "tree/"+name) {
			t.Errorf("the not-started file %s was printed:\n%s", name, res.stdout)
		}
	}
}

// TestPutRecursiveStopsStartingFilesAtTheTooManyUploadsCap: every creation is refused with too_many_uploads and no
// Retry-After, so transferWait's 20 seconds fill the 60-second cap at the fourth refusal.
func TestPutRecursiveStopsStartingFilesAtTheTooManyUploadsCap(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	oldWait := transferWait
	t.Cleanup(func() { transferWait = oldWait })
	transferWait = func(int) time.Duration { return 20 * time.Second }
	l := newLive(t, nil, nil)
	l.isolate()
	noSleep(t)
	oldNext := l.rec.getNext()
	var creates atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			creates.Add(1)
			writeErr(w, http.StatusTooManyRequests, "too_many_uploads", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		writeTreeFile(t, local, name, "x")
	}
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := creates.Load(); got != 4 {
		t.Errorf("%d creations, want 4: three waits of 20 s, then the 60-second cap", got)
	}
	wantSummary := "5 files: 0 sent, 0 skipped, 1 failed, 4 not started (0 B in 0:00)\n"
	if !strings.Contains(res.stderr, wantSummary) {
		t.Errorf("stderr %q does not hold the summary %q", res.stderr, wantSummary)
	}
	wantStop := "selfcloud: too many unfinished uploads on the server; list them with `selfcloud upload ls`, cancel " +
		"old ones with `selfcloud upload cancel ID`. The server ends unfinished uploads after a day without activity.\n"
	if !strings.Contains(res.stderr, wantStop) {
		t.Errorf("stderr %q does not hold the stop line %q", res.stderr, wantStop)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\tthe server says too_many_uploads (HTTP 429)\n") {
		t.Errorf("the tripping file is not failed with its 429 message:\n%s", res.stdout)
	}
}

// TestPutRecursiveCtrlCDuringACreateWaitPrintsSummaryAndStops: a Ctrl-C while the client waits after a refusal ends the
// run at once with 130, prints the summary so far and the interrupted line, and never a failed file.
func TestPutRecursiveCtrlCDuringACreateWaitPrintsSummaryAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	oldSleep := createSleep
	t.Cleanup(func() { createSleep = oldSleep })
	createSleep = func(c context.Context, d time.Duration) error {
		cancel()
		return c.Err()
	}
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			w.Header().Set("Retry-After", "1")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	if strings.Contains(res.stderr, "failed:") || strings.Contains(res.stdout, "failed\t") {
		t.Errorf("an interrupted wait reports a failed file:\n%s\n%s", res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "0 files: 0 sent, 0 skipped, 0 failed (0 B in") {
		t.Errorf("the stopped run has no summary so far: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "stopped; the upload is kept") {
		t.Errorf("the stopped run has no interrupted line: %q", res.stderr)
	}
}

// TestPutRecursiveCtrlCDuringACreateIsNotAnOutage: a Ctrl-C while the server holds a creation ends the run as interrupted,
// with neither the unanswering-server note nor the outage stop line, because a cancelled request is not an outage.
func TestPutRecursiveCtrlCDuringACreateIsNotAnOutage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			cancel()
			<-r.Context().Done()
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	if strings.Contains(res.stderr, "the server did not answer; trying again") {
		t.Errorf("an interrupted create printed the unanswering-server note: %q", res.stderr)
	}
	if strings.Contains(res.stderr, "the server did not answer for 2 minutes; stopped") {
		t.Errorf("an interrupted create printed the outage stop line: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "stopped; the upload is kept") {
		t.Errorf("the stopped run has no interrupted line: %q", res.stderr)
	}
	if strings.Contains(res.stdout, "failed\t") || strings.Contains(res.stderr, "failed:") {
		t.Errorf("an interrupted create reports a failed file:\n%s\n%s", res.stdout, res.stderr)
	}
}

// TestPutRecursiveCtrlCDuringACreateOutageWaitIsNotAnOutage: a Ctrl-C while a file waits out a server that does not
// answer ends the run as interrupted, with no outage stop line and no breaker, so the files left over are the
// interrupt's, not the breaker's not-started.
func TestPutRecursiveCtrlCDuringACreateOutageWaitIsNotAnOutage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	oldNotify := notifyContext
	notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	t.Cleanup(func() {
		notifyContext = oldNotify
		cancel()
	})
	l := newLive(t, nil, nil)
	l.isolate()
	oldSleep := createSleep
	t.Cleanup(func() { createSleep = oldSleep })
	createSleep = func(c context.Context, d time.Duration) error {
		cancel()
		return c.Err()
	}
	oldNext := l.rec.getNext()
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 130)
	if strings.Contains(res.stderr, "the server did not answer for 2 minutes") {
		t.Errorf("an interrupted outage wait printed the outage stop line: %q", res.stderr)
	}
	if strings.Contains(res.stderr, "not started") {
		t.Errorf("the breaker tripped on an interrupted outage wait: %q", res.stderr)
	}
	if !strings.Contains(res.stderr, "stopped; the upload is kept") {
		t.Errorf("the stopped run has no interrupted line: %q", res.stderr)
	}
	if strings.Contains(res.stdout, "failed\t") || strings.Contains(res.stderr, "failed:") {
		t.Errorf("an interrupted outage wait reports a failed file:\n%s\n%s", res.stdout, res.stderr)
	}
}

// TestPutRecursiveDoesNotRepeatA400AtCreate: a creation refused with 400 fails that file at once, with one request, and
// the other files go on.
func TestPutRecursiveDoesNotRepeatA400AtCreate(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	oldSleep := createSleep
	t.Cleanup(func() { createSleep = oldSleep })
	var slept atomic.Int32
	createSleep = func(ctx context.Context, d time.Duration) error {
		slept.Add(1)
		return ctx.Err()
	}
	oldNext := l.rec.getNext()
	var creates atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" && creates.Add(1) == 1 {
			writeErr(w, http.StatusBadRequest, "invalid", "")
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	writeTreeFile(t, local, "c.txt", "three")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := creates.Load(); got != 3 {
		t.Errorf("%d creations, want 3: one refused with 400 and two started", got)
	}
	if got := slept.Load(); got != 0 {
		t.Errorf("%d waits after a 400, want none", got)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\t") {
		t.Errorf("a.txt did not fail:\n%s", res.stdout)
	}
	for _, want := range []string{"sent\ttree/b.txt\t", "sent\ttree/c.txt\t"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout does not hold %q:\n%s", want, res.stdout)
		}
	}
}

// TestPutRecursiveResumeDoesNotPileUpOpenUploads: an interrupted tree leaves its two uploads recorded, so the next runs
// resume them instead of starting more, and the run that finishes makes no new creation.
func TestPutRecursiveResumeDoesNotPileUpOpenUploads(t *testing.T) {
	type patchAction int
	const (
		patchForward patchAction = iota
		patchStop
		patchHold
	)
	l := newLive(t, nil, nil)
	l.isolate()
	local := t.TempDir()
	writeTreeFile(t, local, "a.bin", string(randomBytes(t, 3*mib)))
	writeTreeFile(t, local, "b.bin", string(randomBytes(t, 3*mib)))
	openUploads := func() int {
		t.Helper()
		var n int
		err := l.st.Write(context.Background(), func(tx *store.Tx) error {
			var err error
			n, err = tx.CountOpenUploads(context.Background(), l.acc, l.kid, string(auth.KindAccountKey))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	interruptedRun := func(act func(r *http.Request, firstPieces *atomic.Int32) patchAction) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		oldNotify := notifyContext
		notifyContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }
		defer func() { notifyContext = oldNotify }()
		oldNext := l.rec.getNext()
		defer func() { l.rec.setNext(oldNext) }()
		var firstPieces atomic.Int32
		l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				switch act(r, &firstPieces) {
				case patchForward:
					oldNext.ServeHTTP(w, r)
					return
				case patchStop:
					cancel()
					writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
					return
				case patchHold:
					<-ctx.Done()
					writeErr(w, http.StatusServiceUnavailable, "unavailable", "")
					return
				}
			}
			oldNext.ServeHTTP(w, r)
		}))
		res := l.run(Put, "-r", "--verbose", "-j", "2", "--name", "tree", "--folder", l.folder, "--piece-size", "1MiB", local)
		l.wantCode(res, 130)
	}
	onServer := func(name string) bool {
		t.Helper()
		var tree bool
		for _, v := range l.childrenOf("/") {
			if v.Name == "tree" && v.Kind == "dir" {
				tree = true
			}
		}
		if !tree {
			return false
		}
		for _, v := range l.childrenOf("/tree") {
			if v.Name == name {
				return true
			}
		}
		return false
	}
	// Put's default piece and the server's cap are both 64 MiB, so each 3 MiB file would go up as one piece and its
	// only PATCH would complete it; an interrupted run would then leave a finished file on the server while the next
	// run keeps that upload record. With 1 MiB pieces each file needs three, and run 1 stops on a piece at an offset
	// other than zero or on the second file's first piece, so no file can complete in an interrupted run.
	interruptedRun(func(r *http.Request, firstPieces *atomic.Int32) patchAction {
		if r.Header.Get("Upload-Offset") != "0" || firstPieces.Add(1) == 2 {
			return patchStop
		}
		return patchForward
	})
	for _, name := range []string{"a.bin", "b.bin"} {
		if onServer(name) {
			t.Fatalf("%s is complete on the server after the first stop; no file may finish in an interrupted run", name)
		}
	}
	if n := openUploads(); n > 2 {
		t.Fatalf("%d open uploads after the first stop, want at most 2", n)
	}
	// The resume holds a file's last piece until the run ends, so it is never forwarded and no file can complete.
	// A piece from a second distinct upload path stops the run, so both records exist by then; any other piece is
	// forwarded.
	var resumeMu sync.Mutex
	resumeSeen := map[string]bool{}
	interruptedRun(func(r *http.Request, _ *atomic.Int32) patchAction {
		off, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
		if err == nil && off+r.ContentLength == 3*mib {
			return patchHold
		}
		resumeMu.Lock()
		defer resumeMu.Unlock()
		if resumeSeen[r.URL.Path] {
			return patchForward
		}
		resumeSeen[r.URL.Path] = true
		if len(resumeSeen) == 2 {
			return patchStop
		}
		return patchForward
	})
	for _, name := range []string{"a.bin", "b.bin"} {
		if onServer(name) {
			t.Fatalf("%s is complete on the server after the second stop; no file may finish in an interrupted run", name)
		}
	}
	if n := openUploads(); n != 2 {
		t.Fatalf("%d open uploads after the second stop, want 2", n)
	}
	before := countCalls(l.rec.all(), "POST /api/v1/uploads")
	res := l.run(Put, "-r", "--verbose", "-j", "2", "--name", "tree", "--folder", l.folder, "--piece-size", "1MiB", local)
	l.wantCode(res, 0)
	if got := countCalls(l.rec.all(), "POST /api/v1/uploads"); got != before {
		t.Errorf("the last run made %d new creations, want none", got-before)
	}
	if n := openUploads(); n > 2 {
		t.Errorf("%d open uploads after the last run, want at most 2", n)
	}
	for _, name := range []string{"a.bin", "b.bin"} {
		if v := l.nodeAt("/tree/" + name); v.Size != 3*mib {
			t.Errorf("%s on the server is %d bytes, want %d", name, v.Size, 3*mib)
		}
	}
}

// TestPutSummaryGroupsNotStartedThousands: the not-started count is grouped like the other counts.
func TestPutSummaryGroupsNotStartedThousands(t *testing.T) {
	oldNow := treeNow
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	treeNow = func() time.Time { return now }
	t.Cleanup(func() { treeNow = oldNow })
	var stderr strings.Builder
	out := &treeOutput{stderr: &stderr, start: now, put: &putTreeReport{NotStarted: make([]string, 1234)}}
	out.summaryLocked(true)
	want := "1,234 files: 0 sent, 0 skipped, 0 failed, 1,234 not started (0 B in 0:00)\n"
	if stderr.String() != want {
		t.Errorf("summary is %q, want %q", stderr.String(), want)
	}
}

// TestPutRecursiveStopsAtTheCreateOutageCap: every creation is answered 502 with no body, so the first file waits out
// the two-minute outage budget, the other four are not started, one stop line is printed, and --json lists them.
func TestPutRecursiveStopsAtTheCreateOutageCap(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	oldWait := transferWait
	t.Cleanup(func() { transferWait = oldWait })
	transferWait = func(int) time.Duration { return 30 * time.Second }
	l := newLive(t, nil, nil)
	l.isolate()
	noSleep(t)
	oldNext := l.rec.getNext()
	var creates atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads" {
			creates.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		writeTreeFile(t, local, name, "x")
	}
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := creates.Load(); got != 5 {
		t.Errorf("%d creations, want 5: four waits of 30 s, then the two-minute cap", got)
	}
	wantSummary := "5 files: 0 sent, 0 skipped, 1 failed, 4 not started (0 B in 0:00)\n"
	if !strings.Contains(res.stderr, wantSummary) {
		t.Errorf("stderr %q does not hold the summary %q", res.stderr, wantSummary)
	}
	wantStop := "selfcloud: the server did not answer for 2 minutes; stopped. Run the same command again to continue.\n"
	if got := strings.Count(res.stderr, wantStop); got != 1 {
		t.Errorf("the outage stop line was printed %d time(s): %q", got, res.stderr)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\t") {
		t.Errorf("the tripping file is not failed:\n%s", res.stdout)
	}
	for _, name := range []string{"b.txt", "c.txt", "d.txt", "e.txt"} {
		if strings.Contains(res.stdout, "tree/"+name) {
			t.Errorf("the not-started file %s was printed:\n%s", name, res.stdout)
		}
	}

	res = l.run(Put, "-r", "--verbose", "-j", "1", "--json", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if strings.Contains(res.stderr, "the server did not answer") {
		t.Errorf("--json printed the stop line: %q", res.stderr)
	}
	if !strings.Contains(res.stdout, `"not_started"`) {
		t.Errorf("the JSON report has no not_started array:\n%s", res.stdout)
	}
	for _, name := range []string{"b.txt", "c.txt", "d.txt", "e.txt"} {
		if !strings.Contains(res.stdout, `"tree/`+name+`"`) {
			t.Errorf("the JSON report does not list %s as not started:\n%s", name, res.stdout)
		}
	}
}

// TestPutRecursiveStopsAtAPieceOutage: a file whose piece keeps being answered 504 gives up after maxTries and trips
// the same breaker, so the other file is not started and the outage stop line is printed.
func TestPutRecursiveStopsAtAPieceOutage(t *testing.T) {
	oldNow := treeNow
	treeNow = func() time.Time { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { treeNow = oldNow })
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	oldNext := l.rec.getNext()
	var patches atomic.Int32
	l.rec.setNext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		oldNext.ServeHTTP(w, r)
	}))
	local := t.TempDir()
	writeTreeFile(t, local, "a.txt", "one")
	writeTreeFile(t, local, "b.txt", "two")
	res := l.run(Put, "-r", "--verbose", "-j", "1", "--name", "tree", "--folder", l.folder, local)
	l.wantCode(res, 7)
	if got := patches.Load(); got != maxTries {
		t.Errorf("%d PATCHes, want %d failures", got, maxTries)
	}
	wantSummary := "2 files: 0 sent, 0 skipped, 1 failed, 1 not started (0 B in 0:00)\n"
	if !strings.Contains(res.stderr, wantSummary) {
		t.Errorf("stderr %q does not hold the summary %q", res.stderr, wantSummary)
	}
	wantStop := "selfcloud: the server did not answer for 2 minutes; stopped. Run the same command again to continue.\n"
	if !strings.Contains(res.stderr, wantStop) {
		t.Errorf("stderr %q does not hold the stop line %q", res.stderr, wantStop)
	}
	if !strings.Contains(res.stdout, "failed\ttree/a.txt\t") {
		t.Errorf("a.txt did not fail:\n%s", res.stdout)
	}
	if strings.Contains(res.stdout, "tree/b.txt") {
		t.Errorf("the not-started file b.txt was printed:\n%s", res.stdout)
	}
}

func TestTreeOutputDefaultsToAttentionLinesAndVerboseKeepsAll(t *testing.T) {
	for _, tc := range []struct {
		verbose    bool
		want, omit string
	}{
		{false, "failed\ta\tproblem\nrenamed\tb\tinvisible characters removed from the local name\n", "made\tc\n"},
		{true, "made\tc/\nsent\td\tid\nskipped\te\tsame\nfailed\ta\tproblem\nrenamed\tb\tinvisible characters removed from the local name\n", ""},
	} {
		var stdout, stderr bytes.Buffer
		tf := transferFlags{verbose: tc.verbose}
		out := newTreeOutput(&stdout, &stderr, conn.Global{}, tf, 1, 0, true, "local -> remote")
		out.made("c")
		out.sent("d", "id", 0)
		out.skipped("e", "same")
		out.failed("a", errors.New("problem"))
		out.renamed("b", invisibleRemoved)
		out.finish(true)
		if !strings.Contains(stdout.String(), tc.want) || (tc.omit != "" && strings.Contains(stdout.String(), tc.omit)) {
			t.Errorf("verbose=%v stdout %q; want fragment %q, omit %q", tc.verbose, stdout.String(), tc.want, tc.omit)
		}
		if strings.ContainsAny(stderr.String(), "\x1b\r") {
			t.Errorf("non-terminal output contains ANSI: %q", stderr.String())
		}
	}
}

func TestTreeOutputSanitizesHostileNamesAndMessages(t *testing.T) {
	var stdout, stderr bytes.Buffer
	out := newTreeOutput(&stdout, &stderr, conn.Global{}, transferFlags{}, 1, 0, true, "local -> remote")
	out.failed("bad\tname", errors.New("oops\x1b[2J\u202e"))
	out.finish(true)
	if !strings.Contains(stdout.String(), "failed\tbad?name\toops?[2J?") {
		t.Fatalf("hostile item was not escaped: %q", stdout.String())
	}
	if strings.ContainsAny(stderr.String(), "\x1b\r") {
		t.Fatalf("summary contains terminal controls: %q", stderr.String())
	}
}
