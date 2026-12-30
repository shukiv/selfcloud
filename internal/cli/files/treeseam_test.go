// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

type recordingTreeEvents struct {
	mu     sync.Mutex
	events []string
	cancel context.CancelFunc
}

func (r *recordingTreeEvents) add(s string) {
	r.mu.Lock()
	r.events = append(r.events, s)
	r.mu.Unlock()
}
func (r *recordingTreeEvents) Planned(files int, bytes int64) { r.add("planned") }
func (r *recordingTreeEvents) DirMade(rel string)             { r.add("dir:" + rel) }
func (r *recordingTreeEvents) Skipped(rel, reason string)     { r.add("skipped:" + rel) }
func (r *recordingTreeEvents) Failed(rel string, err error)   { r.add("failed:" + rel) }
func (r *recordingTreeEvents) Renamed(rel, to string)         { r.add("renamed:" + rel) }
func (r *recordingTreeEvents) FileStarted(rel string, size int64) FileEvents {
	r.add("started:" + rel)
	if r.cancel != nil {
		r.cancel()
	}
	return recordingFileEvents{record: r, rel: rel}
}

type recordingFileEvents struct {
	record *recordingTreeEvents
	rel    string
}

func (f recordingFileEvents) Progress(done int64) { f.record.add("progress:" + f.rel) }
func (f recordingFileEvents) Finished()           { f.record.add("finished:" + f.rel) }
func (f recordingFileEvents) Stopped()            { f.record.add("stopped:" + f.rel) }

func TestUploadSeamReportsEventsAndResult(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	local := filepath.Join(t.TempDir(), "tree")
	if err := os.Mkdir(local, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTreeFile(t, local, "sub/a.txt", "payload")
	writeTreeFile(t, local, "sub/b.txt", "second")
	t.Setenv("SELFCLOUD_TOKEN", l.key)
	c, err := Dial(conn.Global{URL: l.url, Timeout: time.Minute,
		ConnectTimeout: time.Second, HeaderTimeout: time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	record := &recordingTreeEvents{}
	var result TreeResult
	stdout, stderr := captureTreeStreams(func() {
		result, err = Upload(context.Background(), c, UploadJob{Local: local, Folder: l.folder, TopName: "tree", Dest: "/",
			Jobs: 2, Explicit: true, Transfer: TransferOptions{Piece: 1 << 20, Stall: time.Minute}}, record)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("Upload wrote to process streams: stdout %q stderr %q", stdout, stderr)
	}
	if result.ExitCode != 0 || len(result.Sent) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if len(record.events) < 5 || record.events[0] != "planned" {
		t.Fatalf("events = %v", record.events)
	}
	if record.events[1] != "dir:tree" {
		t.Fatalf("events = %v", record.events)
	}
	if !containsEvent(record.events, "started:tree/sub/a.txt") || !containsEvent(record.events, "started:tree/sub/b.txt") || !containsEvent(record.events, "finished:tree/sub/a.txt") {
		t.Fatalf("events = %v", record.events)
	}
	if !(eventIndex(record.events, "planned") < eventIndex(record.events, "dir:tree") &&
		eventIndex(record.events, "dir:tree") < eventIndex(record.events, "started:tree/sub/a.txt") &&
		eventIndex(record.events, "started:tree/sub/a.txt") < eventIndex(record.events, "progress:tree/sub/a.txt") &&
		eventIndex(record.events, "progress:tree/sub/a.txt") < eventIndex(record.events, "finished:tree/sub/a.txt")) {
		t.Fatalf("event order = %v", record.events)
	}
	dest := filepath.Join(t.TempDir(), "download")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	downloadEvents := &recordingTreeEvents{}
	var downloaded TreeResult
	stdout, stderr = captureTreeStreams(func() {
		downloaded, err = Download(context.Background(), c, DownloadJob{Folder: l.folder, Source: "/tree", Dest: dest,
			Jobs: 2, Transfer: TransferOptions{Piece: 1 << 20, Stall: time.Minute}}, downloadEvents)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("Download wrote to process streams: stdout %q stderr %q", stdout, stderr)
	}
	if downloaded.ExitCode != 0 || len(downloaded.Got) != 2 || downloaded.Got[0].SHA256 == "" {
		t.Fatalf("download result = %+v", downloaded)
	}
	if downloadEvents.events[0] != "planned" || !containsEvent(downloadEvents.events, "finished:tree/sub/a.txt") {
		t.Fatalf("download events = %v", downloadEvents.events)
	}

	writeTreeFile(t, local, "sub/c.txt", "new file")
	l.upload("/tree/sub", "a.txt", []byte("different remote contents"), "replace")
	partialEvents := &recordingTreeEvents{}
	partial, err := Upload(context.Background(), c, UploadJob{Local: local, Folder: l.folder, TopName: "tree", Dest: "/",
		Jobs: 2, Explicit: true, Transfer: TransferOptions{Piece: 1 << 20, Stall: time.Minute}}, partialEvents)
	if err != nil {
		t.Fatal(err)
	}
	if partial.ExitCode == 0 || len(partial.Failed) != 1 || len(partial.Sent) != 1 || len(partial.Skipped) != 1 {
		t.Fatalf("partial result = %+v", partial)
	}
	if !containsEvent(partialEvents.events, "failed:tree/sub/a.txt") || !containsEvent(partialEvents.events, "skipped:tree/sub/b.txt") || !containsEvent(partialEvents.events, "finished:tree/sub/c.txt") {
		t.Fatalf("partial events = %v", partialEvents.events)
	}

	cancelLocal := filepath.Join(t.TempDir(), "cancel-tree")
	if err := os.Mkdir(cancelLocal, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTreeFile(t, cancelLocal, "file.txt", "payload")
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelEvents := &recordingTreeEvents{cancel: cancel}
	_, err = Upload(cancelCtx, c, UploadJob{Local: cancelLocal, Folder: l.folder, TopName: "cancel-tree", Dest: "/",
		Jobs: 1, Explicit: true, Transfer: TransferOptions{Piece: 1 << 20, Stall: time.Minute}}, cancelEvents)
	if err != nil {
		t.Fatal(err)
	}
	if !containsEvent(cancelEvents.events, "stopped:cancel-tree/file.txt") || containsEventPrefix(cancelEvents.events, "finished:") {
		t.Fatalf("cancel events = %v", cancelEvents.events)
	}
}

func TestDownloadVerifiesSkippedFiles(t *testing.T) {
	oldLimit := hashSkipLimit
	hashSkipLimit = 1
	t.Cleanup(func() { hashSkipLimit = oldLimit })
	isolate(t, testAccountKey)
	f := newFake(t)
	root := "/api/v1/nodes/" + testDest
	f.on(http.MethodGet, root, ok(node(testDest, "tree", "dir")))
	equal := node(testNode, "a.txt", "file")
	equal["size"], equal["sha256"] = 3, sha([]byte("one"))
	noHash := node(testOther, "b.txt", "file")
	noHash["size"] = 3
	f.on(http.MethodGet, root+"/children", page("", equal, noHash))
	dest := t.TempDir()
	writeTreeFile(t, dest, "tree/a.txt", "one")
	writeTreeFile(t, dest, "tree/b.txt", "two")
	job := DownloadJob{Source: testDest, Dest: dest, Checksum: true, Jobs: 1, Transfer: TransferOptions{Stall: time.Minute}}
	res, err := Download(context.Background(), dialFake(t, f), job, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || len(res.Got) != 0 || len(res.Skipped) != 2 {
		t.Fatalf("download: %+v", res)
	}
	a, b := res.Skipped[0], res.Skipped[1]
	if a.Rel != "tree/a.txt" || !a.VerifiedEqual || a.Size != 3 || a.Reason != "same content" {
		t.Errorf("equal hash skip: %+v", a)
	}
	if b.Rel != "tree/b.txt" || b.VerifiedEqual || b.Reason != "same size" {
		t.Errorf("missing hash skip: %+v", b)
	}
}

func captureTreeStreams(fn func()) (string, string) {
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, errW
	outCh := make(chan []byte, 1)
	errCh := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(outR); outCh <- b }()
	go func() { b, _ := io.ReadAll(errR); errCh <- b }()
	fn()
	os.Stdout, os.Stderr = origOut, origErr
	_ = outW.Close()
	_ = errW.Close()
	out, errOut := <-outCh, <-errCh
	_ = outR.Close()
	_ = errR.Close()
	return string(out), string(errOut)
}

func containsEvent(events []string, want string) bool {
	for _, e := range events {
		if e == want {
			return true
		}
	}
	return false
}

func eventIndex(events []string, want string) int {
	for i, e := range events {
		if e == want {
			return i
		}
	}
	return len(events)
}

func containsEventPrefix(events []string, prefix string) bool {
	for _, e := range events {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

func TestPutTreeChecksLocalDirectoryBeforeDial(t *testing.T) {
	oldDial := treeConnect
	t.Cleanup(func() { treeConnect = oldDial })
	dialCalled := false
	treeConnect = func(conn.Global, io.Writer) (*conn.Conn, error) {
		dialCalled = true
		return nil, errors.New("dial failed")
	}
	local := filepath.Join(t.TempDir(), "missing")
	var stdout, stderr bytes.Buffer
	code := PutTree(context.Background(), conn.Global{}, transferFlags{stall: time.Minute}, "", "", "/", false,
		false, false, false, 3, defaultPieceSize, false, local, &stdout, &stderr)
	if code != exitcode.Usage || !strings.Contains(stderr.String(), "cannot read the local directory "+local) {
		t.Fatalf("PutTree result = %d, stderr %q", code, stderr.String())
	}
	if dialCalled {
		t.Fatal("PutTree dialed before validating its local directory")
	}
}

func TestGetTreeOpensLocalDirectoryBeforeDial(t *testing.T) {
	oldDial := treeConnect
	t.Cleanup(func() { treeConnect = oldDial })
	dialCalled := false
	treeConnect = func(conn.Global, io.Writer) (*conn.Conn, error) {
		dialCalled = true
		return nil, errors.New("dial failed")
	}
	dest := filepath.Join(t.TempDir(), "missing")
	var stdout, stderr bytes.Buffer
	code := GetTree(context.Background(), conn.Global{}, transferFlags{stall: time.Minute}, "", false, false, 3,
		defaultPieceSize, "source", dest, &stdout, &stderr)
	if code != exitcode.Usage || !strings.Contains(stderr.String(), "the destination directory "+dest+" cannot be opened") {
		t.Fatalf("GetTree result = %d, stderr %q", code, stderr.String())
	}
	if dialCalled {
		t.Fatal("GetTree dialed before opening its local directory")
	}
}
