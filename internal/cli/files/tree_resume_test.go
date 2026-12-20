// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
)

// dialLiveConn is a connection to the live server's address under test, as the account key.
func dialLiveConn(t *testing.T, l *live) *conn.Conn {
	t.Helper()
	c, err := Dial(conn.Global{URL: l.url, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: time.Second}, io.Discard)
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
			if n := sentBytes(calls); n == 0 || n >= int64(len(data)) {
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
