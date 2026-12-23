// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
)

// dialLiveConn is a connection to the live server's address under test, as the account key. The header limit is 30 s:
// under -race load a create or the last piece of a big upload can be answered after a second, and every test that uses
// this server answers, so none needs a fast give-up.
func dialLiveConn(t *testing.T, l *live) *conn.Conn {
	t.Helper()
	c, err := Dial(conn.Global{URL: l.url, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: 30 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// sentBytes is the number of piece bytes in calls.
func sentBytes(calls []seen) int64 {
	var n int64
	for _, p := range patches(calls) {
		n += p.length
	}
	return n
}

// checkResume checks the pieces a resumed upload sent. before is the seq of the second run's first
// call. The resume's first HEAD is the first HEAD at or after it; only a PATCH that started before
// that HEAD is ignored, a stale piece the stopped run left in flight. Every PATCH that started after
// it must be 2xx, and the pieces must go on from the HEAD's answered offset with no gap, no repeat
// and no step back. A call about a name can be sent at once; a piece cannot be skipped: a piece sent
// from 0 that is refused, and the good piece after it, would otherwise look like a fine resume.
func checkResume(calls []seen, before int) (pieces []seen, err error) {
	head := -1
	for i, c := range calls {
		if c.seq >= before && c.method == http.MethodHead {
			head = i
			break
		}
	}
	if head < 0 {
		return nil, fmt.Errorf("no HEAD after the second run began (seq %d):\n%s", before, callLines(calls))
	}
	want, perr := strconv.ParseInt(calls[head].answerOffset, 10, 64)
	if perr != nil {
		return nil, fmt.Errorf("the HEAD answered Upload-Offset %q, not a number: %v\n%s",
			calls[head].answerOffset, perr, callLines(calls))
	}
	for _, c := range calls {
		if c.seq <= calls[head].seq || c.method != http.MethodPatch {
			continue
		}
		if c.status < 200 || c.status >= 300 {
			return nil, fmt.Errorf("the piece at offset %q (seq %d) was answered %d, want 2xx:\n%s",
				c.offset, c.seq, c.status, callLines(calls))
		}
		got, perr := strconv.ParseInt(c.offset, 10, 64)
		if perr != nil || got != want {
			return nil, fmt.Errorf("the piece (seq %d) went at offset %q, want %d: a resume takes no gap "+
				"and no step back:\n%s", c.seq, c.offset, want, callLines(calls))
		}
		pieces = append(pieces, c)
		want += c.length
	}
	return pieces, nil
}

// callLines lists the calls for a failed rule, with the client's address.
func callLines(calls []seen) string {
	var b strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&b, "  seq=%d %s %s offset=%q status=%d remote=%s\n",
			c.seq, c.method, c.path, c.offset, c.status, c.remote)
	}
	return b.String()
}

// TestCheckResume pins the resume rule on synthetic calls.
func TestCheckResume(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls []seen
		ok    bool
	}{
		{"(a) pieces chain from the HEAD's answer", []seen{
			resumeCall(http.MethodHead, 0, "", "100", 0, 200),
			resumeCall(http.MethodPatch, 1, "100", "200", 100, 204),
			resumeCall(http.MethodPatch, 2, "200", "250", 50, 204),
		}, true},
		{"(b) a piece from 0 is refused before the resync", []seen{
			resumeCall(http.MethodHead, 0, "", "100", 0, 200),
			resumeCall(http.MethodPatch, 1, "0", "", 100, 409),
			resumeCall(http.MethodHead, 2, "", "100", 0, 200),
			resumeCall(http.MethodPatch, 3, "100", "200", 100, 204),
		}, false},
		{"(c) a stale piece before the HEAD is ignored", []seen{
			resumeCall(http.MethodPatch, 5, "0", "", 100, 499),
			resumeCall(http.MethodHead, 6, "", "100", 0, 200),
			resumeCall(http.MethodPatch, 7, "100", "200", 100, 204),
		}, true},
		{"(d) a resumed piece is cut by the server", []seen{
			resumeCall(http.MethodHead, 0, "", "100", 0, 200),
			resumeCall(http.MethodPatch, 1, "100", "", 100, 499),
			resumeCall(http.MethodPatch, 2, "100", "200", 100, 204),
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := 0
			if tc.name == "(c) a stale piece before the HEAD is ignored" {
				before = 5
			}
			pieces, err := checkResume(tc.calls, before)
			if tc.ok {
				if err != nil {
					t.Fatalf("checkResume: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkResume took the pieces %v; the rule must reject them", pieces)
			}
		})
	}
}

// resumeCall is one synthetic call for TestCheckResume.
func resumeCall(method string, seq int, offset, answer string, length int64, status int) seen {
	return seen{seq: seq, method: method, offset: offset, answerOffset: answer, length: length, status: status}
}

// stoppedTree makes a local directory holding one 3 MiB file, and runs put -r with args through a connection that is
// cut after a piece and a half, so the file is left part sent with its upload record. It returns the directory and the
// file's bytes; the connection is whole again afterwards.
func stoppedTree(t *testing.T, l *live, cut *cutter, args ...string) (string, []byte) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := randomBytes(t, 3*mib)
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	first := l.run(Put, append([]string{"-r", dir, "--folder", l.folder, "--piece-size", "1MiB"}, args...)...)
	if first.code == 0 {
		t.Fatalf("the cut run succeeded: %q", first.stderr)
	}
	if r := records(t); len(r) != 1 {
		t.Fatalf("records after the cut run: %v (stderr %q)", r, first.stderr)
	}
	cut.setAfter(-1)
	return dir, data
}

// TestPutTreeResumesAStoppedFileWithReplaceOrRename: put -r --replace or --rename, stopped part way through a file,
// goes on with the same upload when it is run again with the same choice, sends less than the whole file, and the
// result is the choice's: a new version of the file, or the file kept beside the copy.
func TestPutTreeResumesAStoppedFileWithReplaceOrRename(t *testing.T) {
	for _, flag := range []string{"--replace", "--rename"} {
		t.Run(flag, func(t *testing.T) {
			cut := newCutter(false, 0, 3*mib/2)
			l := newLive(t, nil, cut)
			l.isolate()
			noWait(t)
			oldID := l.upload("/tree", "big.bin", []byte("old"), "fail")
			dir, data := stoppedTree(t, l, cut, flag)
			before := len(l.rec.all())
			second := l.run(Put, "-r", dir, "--folder", l.folder, "--piece-size", "1MiB", flag)
			l.wantCode(second, 0)
			calls := l.rec.all()[before:]
			if n := countCalls(calls, "POST /api/v1/uploads"); n != 0 {
				t.Errorf("the second run made %d uploads; it must go on with the first", n)
			}
			pieces, cerr := checkResume(l.rec.all(), before)
			if cerr != nil {
				t.Fatal(cerr)
			}
			if n := sentBytes(pieces); n == 0 || n >= int64(len(data)) {
				t.Errorf("the second run sent %d of %d bytes; it must send less than the whole file", n, len(data))
			}
			switch flag {
			case "--replace":
				if sha(l.content(oldID)) != sha(data) {
					t.Error("the file was not replaced")
				}
			case "--rename":
				if string(l.content(oldID)) != "old" {
					t.Error("the file the copy was kept beside changed")
				}
				items := childNames(t, l, "/tree")
				if len(items) != 2 || items["big (1).bin"] == "" || sha(l.content(items["big (1).bin"])) != sha(data) {
					t.Errorf("the directory holds %v; want big.bin and big (1).bin", items)
				}
			}
			if r := records(t); len(r) != 0 {
				t.Errorf("records left: %v", r)
			}
		})
	}
}

// TestPutTreeStartsAgainWithAnotherChoice: a file stopped part way with no conflict choice is sent in a new upload when
// put -r runs again with --replace, rather than going on under the old choice or failing.
func TestPutTreeStartsAgainWithAnotherChoice(t *testing.T) {
	cut := newCutter(false, 0, 3*mib/2)
	l := newLive(t, nil, cut)
	l.isolate()
	noWait(t)
	dir, data := stoppedTree(t, l, cut)
	before := len(l.rec.all())
	second := l.run(Put, "-r", dir, "--folder", l.folder, "--piece-size", "1MiB", "--replace")
	l.wantCode(second, 0)
	if n := countCalls(l.rec.all()[before:], "POST /api/v1/uploads"); n != 1 {
		t.Errorf("the second run made %d uploads, want a new one", n)
	}
	items := childNames(t, l, "/tree")
	if len(items) != 1 || items["big.bin"] == "" || sha(l.content(items["big.bin"])) != sha(data) {
		t.Errorf("the directory holds %v", items)
	}
}

// childNames maps the names in a directory of the live folder to their node ids.
func childNames(t *testing.T, l *live, dir string) map[string]string {
	t.Helper()
	c := dialLiveConn(t, l)
	items, err := childrenAt(t.Context(), c, l.folder, dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range items {
		out[v.Name] = v.ID
	}
	return out
}

var pinClock = regexp.MustCompile(`in \d+:\d\d(:\d\d)?\)`)

// TestPinPlainTreeResume pins what put -r prints when it goes on with a file stopped part way, with no conflict choice.
func TestPinPlainTreeResume(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "exit 0\n--- stdout\n--- stderr\nselfcloud: going on from 1.0 MiB\n1 files: 1 sent, 0 skipped, 0 failed (3.0 MiB in CLOCK)\n"},
		{[]string{"--json"}, "exit 0\n--- stdout\n{\n  \"sent\": [\n    {\n      \"rel\": \"tree/big.bin\",\n      \"id\": \"nod_ID\"\n    }\n  ],\n  \"made\": [],\n  \"skipped\": [],\n  \"failed\": []\n}\n--- stderr\n"},
		{[]string{"-v"}, "exit 0\n--- stdout\nsent\ttree/big.bin\tnod_ID\n--- stderr\nselfcloud: going on from 1.0 MiB\n1 files: 1 sent, 0 skipped, 0 failed (3.0 MiB in CLOCK)\n"},
	} {
		t.Run(fmtArgs(tc.args), func(t *testing.T) {
			cut := newCutter(false, 0, 3*mib/2)
			l := newLive(t, nil, cut)
			l.isolate()
			noWait(t)
			dir, _ := stoppedTree(t, l, cut)
			before := len(l.rec.all())
			res := l.run(Put, append([]string{"-r", dir, "--folder", l.folder, "--piece-size", "1MiB"}, tc.args...)...)
			res.stderr = pinClock.ReplaceAllString(res.stderr, "in CLOCK)")
			l.pin("resumed put -r", res, tc.want, dir, "DIR")
			if n := countCalls(l.rec.all()[before:], "POST /api/v1/uploads"); n != 0 {
				t.Errorf("the second run made %d uploads; it must go on with the first", n)
			}
		})
	}
}

func fmtArgs(args []string) string {
	if len(args) == 0 {
		return "plain"
	}
	return args[0]
}
