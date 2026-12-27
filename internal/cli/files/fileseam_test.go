// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// fileProbe records one file's events, and cancels the transfer once at bytes have moved.
type fileProbe struct {
	mu                sync.Mutex
	at                int64
	cancel            context.CancelFunc
	done              int64
	finished, stopped bool
}

func (p *fileProbe) Progress(done int64) {
	p.mu.Lock()
	p.done = done
	stop := p.at > 0 && done >= p.at && p.cancel != nil
	p.mu.Unlock()
	if stop {
		p.cancel()
	}
}
func (p *fileProbe) Finished() { p.mu.Lock(); p.finished = true; p.mu.Unlock() }
func (p *fileProbe) Stopped()  { p.mu.Lock(); p.stopped = true; p.mu.Unlock() }

var seamTransfer = TransferOptions{Piece: mib, Stall: time.Minute}

// TestUploadFileSendsAndResumesWithoutOutput: a file stopped part way goes on from the server's offset when it is sent
// again to the same place, in the same upload, and neither call writes to the process's streams.
func TestUploadFileSendsAndResumesWithoutOutput(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	c := dialLiveConn(t, l)
	data := randomBytes(t, 3*mib+mib/2)
	local := writeLocal(t, "seam.bin", data)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := &fileProbe{at: mib + 1, cancel: cancel}
	var err error
	stdout, stderr := captureTreeStreams(func() {
		_, err = UploadFile(ctx, c, UploadFileJob{Local: local, Folder: l.folder, Dest: "/", Explicit: true,
			Transfer: seamTransfer}, first)
	})
	if !errors.Is(err, context.Canceled) || !first.stopped || first.finished {
		t.Fatalf("first upload: err %v, events %+v", err, first)
	}
	if r := records(t); len(r) != 1 {
		t.Fatalf("records after the stop: %v", r)
	}
	firstSent := sentBytes(l.rec.all())
	before := len(l.rec.all())
	second := &fileProbe{}
	var res TreeItemResult
	out2, err2 := captureTreeStreams(func() {
		res, err = UploadFile(context.Background(), c, UploadFileJob{Local: local, Folder: l.folder, Explicit: true,
			Transfer: seamTransfer}, second)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stdout+stderr+out2+err2 != "" {
		t.Fatalf("UploadFile wrote to the process streams: %q %q %q %q", stdout, stderr, out2, err2)
	}
	if res.Rel != "seam.bin" || res.Size != int64(len(data)) || res.ID == "" || !second.finished {
		t.Fatalf("result %+v, events %+v", res, second)
	}
	if got := l.content(res.ID); sha(got) != sha(data) {
		t.Fatal("the file on the server differs from the local one")
	}
	calls := l.rec.all()
	// At least one, not exactly one: a slow create under -race load can still outlast the header limit of dialLiveConn, and
	// createWait then retries (documented), which may leave one unused upload. Do not tighten this back to == 1.
	if n := countCalls(calls[:before], "POST /api/v1/uploads"); n < 1 {
		t.Errorf("the first call made %d creations, want at least 1", n)
	}
	if n := countCalls(calls[before:], "POST /api/v1/uploads"); n != 0 {
		t.Errorf("the second call made %d creations, want 0: it must go on with the first upload", n)
	}
	firstPatches := patches(calls[:before])
	if len(firstPatches) == 0 {
		t.Fatal("the first call sent no piece")
	}
	uploadPath := firstPatches[0].path
	for _, c := range firstPatches {
		if c.path != uploadPath {
			t.Errorf("the first call's pieces went to two uploads: %s and %s", uploadPath, c.path)
		}
	}
	for _, c := range calls[before:] {
		if (c.method == http.MethodHead || c.method == http.MethodPatch) && c.path != uploadPath {
			t.Errorf("the second call sent %s %s, want it on the first call's upload %s", c.method, c.path, uploadPath)
		}
	}
	secondPieces, cerr := checkResume(calls, before)
	if cerr != nil {
		t.Fatal(cerr)
	}
	secondSent := sentBytes(secondPieces)
	if firstSent == 0 || secondSent >= int64(len(data)) || secondSent+firstSent < int64(len(data)) {
		t.Errorf("first call sent %d bytes and the second %d of %d; the second must send fewer than the whole file",
			firstSent, secondSent, len(data))
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left after the upload finished: %v", r)
	}
}

// TestUploadFileConflictsNamesAndLinks: a taken name fails unless Replace or Rename is chosen; the name is mapped as put
// maps it; a symbolic link is not followed.
func TestUploadFileConflictsNamesAndLinks(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	c := dialLiveConn(t, l)
	oldID := l.upload("/", "same.txt", []byte("old"), "fail")
	local := writeLocal(t, "same.txt", []byte("new contents"))
	job := UploadFileJob{Local: local, Folder: l.folder, Transfer: seamTransfer}
	_, err := UploadFile(context.Background(), c, job, nil)
	if code, name, _ := exitcode.Of(err); code != exitcode.Refused || name != "conflict" {
		t.Fatalf("a taken name: %v (exit %d %s)", err, code, name)
	}
	if got := string(l.content(oldID)); got != "old" {
		t.Fatalf("the refused upload changed the file: %q", got)
	}
	job.Replace = true
	res, err := UploadFile(context.Background(), c, job, nil)
	if err != nil || res.ID != oldID || string(l.content(oldID)) != "new contents" {
		t.Fatalf("replace: %+v %v", res, err)
	}
	job.Replace, job.Rename = false, true
	res, err = UploadFile(context.Background(), c, job, nil)
	if err != nil || res.Rel != "same (1).txt" || l.stat(res.ID).Name != "same (1).txt" {
		t.Fatalf("rename: %+v %v", res, err)
	}
	job.Replace = true
	if _, err := UploadFile(context.Background(), c, job, nil); err == nil {
		t.Fatal("Replace and Rename together were taken")
	}

	control := writeLocal(t, "con\x01trol.txt", []byte("x"))
	l.upload("/sub", "keep.txt", []byte("k"), "fail")
	res, err = UploadFile(context.Background(), c, UploadFileJob{Local: control, Folder: l.folder, Dest: "/sub",
		Transfer: seamTransfer}, nil)
	if err != nil || res.Rel != "control.txt" || l.stat(res.ID).Name != "control.txt" {
		t.Fatalf("mapped name: %+v %v", res, err)
	}

	link := filepath.Join(t.TempDir(), "link.txt")
	if err := os.Symlink(local, link); err != nil {
		t.Fatal(err)
	}
	if _, err := UploadFile(context.Background(), c, UploadFileJob{Local: link, Folder: l.folder,
		Transfer: seamTransfer}, nil); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a symbolic link: %v", err)
	}
}

// TestUploadFileResumesOnlyWithTheSameChoice: Replace stopped part way goes on when Replace is chosen again; a file
// stopped with no choice and then sent with Replace starts a new upload rather than failing.
func TestUploadFileResumesOnlyWithTheSameChoice(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	c := dialLiveConn(t, l)
	data := randomBytes(t, 3*mib)
	oldID := l.upload("/", "choice.bin", []byte("old"), "fail")
	local := writeLocal(t, "choice.bin", data)
	job := UploadFileJob{Local: local, Folder: l.folder, Replace: true, Explicit: true, Transfer: seamTransfer}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := UploadFile(ctx, c, job, &fileProbe{at: mib + 1, cancel: cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("first replace: %v", err)
	}
	before := len(l.rec.all())
	res, err := UploadFile(context.Background(), c, job, nil)
	if err != nil || res.ID != oldID || sha(l.content(oldID)) != sha(data) {
		t.Fatalf("second replace: %+v %v", res, err)
	}
	calls := l.rec.all()[before:]
	pieces, cerr := checkResume(l.rec.all(), before)
	if cerr != nil {
		t.Fatal(cerr)
	}
	if sent := sentBytes(pieces); countCalls(calls, "POST /api/v1/uploads") != 0 || sent >= int64(len(data)) {
		t.Errorf("the second replace made %d uploads and sent %d bytes; it must go on with the first",
			countCalls(calls, "POST /api/v1/uploads"), sent)
	}

	other := writeLocal(t, "fresh.bin", data)
	l.upload("/", "fresh.bin", []byte("old"), "fail")
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	_, err = UploadFile(ctx2, c, UploadFileJob{Local: other, Folder: l.folder, Rename: true, Explicit: true,
		Transfer: seamTransfer}, &fileProbe{at: mib + 1, cancel: cancel2})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped rename: %v", err)
	}
	res, err = UploadFile(context.Background(), c, UploadFileJob{Local: other, Folder: l.folder, Replace: true,
		Explicit: true, Transfer: seamTransfer}, nil)
	if err != nil || l.stat(res.ID).Name != "fresh.bin" || sha(l.content(res.ID)) != sha(data) {
		t.Fatalf("replace after a stopped rename: %+v %v", res, err)
	}
}

// TestDownloadFileGivesGetsRefusalWithoutACommand: a server name get will not write under is refused in plain words,
// without get's advice to name the destination on the command line, which a caller of the seam does not have.
func TestDownloadFileGivesGetsRefusalWithoutACommand(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	c := dialLiveConn(t, l)
	nodeID := l.upload("/", ".hidden", []byte("x"), "fail")
	res := l.run(Get, nodeID, t.TempDir())
	if !strings.Contains(res.stderr, nameHint) {
		t.Fatalf("get's own refusal changed: %q", res.stderr)
	}
	_, err := DownloadFile(context.Background(), c, DownloadFileJob{Source: nodeID, Dest: t.TempDir(),
		Transfer: seamTransfer}, nil)
	if err == nil || !strings.Contains(err.Error(), "starts with a dot") || strings.Contains(err.Error(), "selfcloud") {
		t.Fatalf("DownloadFile's refusal: %v", err)
	}
	if code, _, _ := exitcode.Of(err); code != exitcode.Usage {
		t.Fatalf("exit code %d", code)
	}
	if _, err := LocalName(".hidden"); err == nil || strings.Contains(err.Error(), "selfcloud") {
		t.Fatalf("LocalName's refusal: %v", err)
	}
	if name, err := LocalName("cafe\u0301.txt"); err != nil || name != "caf\u00e9.txt" {
		t.Fatalf("LocalName = %q, %v", name, err)
	}
	dir := filepath.Join(t.TempDir(), "tree")
	l.upload("/.dotdir", "a.txt", []byte("a"), "fail")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = Download(context.Background(), c, DownloadJob{Folder: l.folder, Source: "/.dotdir", Dest: dir, Jobs: 1,
		Transfer: seamTransfer}, nil)
	if err == nil || strings.Contains(err.Error(), "selfcloud") {
		t.Fatalf("Download's refusal: %v", err)
	}
}

// rangeBytes is the number of bytes the content requests in calls asked for.
func rangeBytes(t *testing.T, calls []seen) int64 {
	t.Helper()
	var n int64
	for _, g := range contentGets(calls) {
		v, _ := strings.CutPrefix(g.rng, "bytes=")
		_, b, _ := strings.Cut(v, "-")
		end, err := strconv.ParseInt(b, 10, 64)
		if err != nil {
			t.Fatalf("range %q", g.rng)
		}
		n += end - rangeStart(g.rng) + 1
	}
	return n
}

// TestDownloadFileGetsResumesAndOverwrites: a download stopped part way goes on from its part file; a taken name is
// refused unless Overwrite is set; neither call writes to the process's streams.
func TestDownloadFileGetsResumesAndOverwrites(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	noWait(t)
	c := dialLiveConn(t, l)
	data := randomBytes(t, 4*mib)
	nodeID := l.upload("/", "down.bin", data, "fail")
	dest := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := &fileProbe{at: mib + 1, cancel: cancel}
	var err error
	stdout, stderr := captureTreeStreams(func() {
		_, err = DownloadFile(ctx, c, DownloadFileJob{Source: nodeID, Dest: dest, Transfer: seamTransfer}, first)
	})
	if !errors.Is(err, context.Canceled) || !first.stopped || first.finished {
		t.Fatalf("first download: %v %+v", err, first)
	}
	fi, err := os.Stat(filepath.Join(dest, "down.bin.part"))
	if err != nil || fi.Size() == 0 {
		t.Fatalf("no part file kept: %v", err)
	}
	before := len(l.rec.all())
	second := &fileProbe{}
	var res TreeItemResult
	out2, err2 := captureTreeStreams(func() {
		res, err = DownloadFile(context.Background(), c, DownloadFileJob{Folder: l.folder, Source: "/down.bin",
			Dest: dest, Transfer: seamTransfer}, second)
	})
	if err != nil {
		t.Fatal(err)
	}
	if stdout+stderr+out2+err2 != "" {
		t.Fatalf("DownloadFile wrote to the process streams: %q %q %q %q", stdout, stderr, out2, err2)
	}
	if res.Rel != "down.bin" || res.Size != int64(len(data)) || res.Checked != "sha256" || !second.finished {
		t.Fatalf("result %+v, events %+v", res, second)
	}
	gets := contentGets(l.rec.all()[before:])
	if len(gets) == 0 || rangeStart(gets[0].rng) != fi.Size() || rangeBytes(t, l.rec.all()[before:]) >= int64(len(data)) {
		t.Errorf("the second call's ranges %+v; want them to start at %d and fetch less than the file", gets, fi.Size())
	}
	got, err := os.ReadFile(filepath.Join(dest, "down.bin"))
	if err != nil || sha(got) != sha(data) {
		t.Fatalf("the downloaded file differs: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dest, "down.bin"), []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := DownloadFileJob{Source: nodeID, Dest: dest, Transfer: seamTransfer}
	if _, err := DownloadFile(context.Background(), c, job, nil); err == nil ||
		!strings.Contains(err.Error(), "exists at the destination") {
		t.Fatalf("a taken name: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "down.bin")); string(b) != "local" {
		t.Fatalf("the refused download changed the local file: %q", b)
	}
	job.Overwrite = true
	if _, err := DownloadFile(context.Background(), c, job, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "down.bin")); sha(b) != sha(data) {
		t.Fatal("Overwrite did not replace the local file")
	}
	if n := len(contentGets(l.rec.all())); n == 0 {
		t.Fatal("no content requests seen")
	}
	if _, err := DownloadFile(context.Background(), c, DownloadFileJob{Folder: l.folder, Source: nodeID, Dest: dest,
		Transfer: seamTransfer}, nil); err == nil {
		t.Fatal("a node id with a folder was taken")
	}
}

// TestDownloadRefusesARenamedNodeBeforeAnyWrite: ExpectName is the name the caller listed; another server name fails
// with a RenamedError and writes nothing, a file or a folder. An empty or matching ExpectName downloads as before.
func TestDownloadRefusesARenamedNodeBeforeAnyWrite(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	c := dialLiveConn(t, l)
	nodeID := l.upload("/", "b.txt", []byte("new"), "fail")
	dest := t.TempDir()
	_, err := DownloadFile(context.Background(), c, DownloadFileJob{Source: nodeID, Dest: dest, ExpectName: "a.txt",
		Overwrite: true, Transfer: seamTransfer}, nil)
	var re *RenamedError
	if !errors.Is(err, ErrRenamed) || !errors.As(err, &re) || err.Error() != "a.txt was renamed on the drive to b.txt; list again" {
		t.Fatalf("renamed file: %v", err)
	}
	if ents, _ := os.ReadDir(dest); len(ents) != 0 {
		t.Fatalf("a refused download wrote %d entries", len(ents))
	}
	for _, expect := range []string{"", "b.txt"} {
		d := t.TempDir()
		if _, err := DownloadFile(context.Background(), c, DownloadFileJob{Source: nodeID, Dest: d, ExpectName: expect,
			Transfer: seamTransfer}, nil); err != nil {
			t.Fatalf("ExpectName %q: %v", expect, err)
		}
		if got, err := os.ReadFile(filepath.Join(d, "b.txt")); err != nil || string(got) != "new" {
			t.Fatalf("ExpectName %q wrote %q %v", expect, got, err)
		}
	}

	l.upload("/dir", "x.txt", []byte("x"), "fail")
	tree := t.TempDir()
	_, err = Download(context.Background(), c, DownloadJob{Folder: l.folder, Source: "/dir", Dest: tree, Jobs: 1,
		ExpectName: "old", Transfer: seamTransfer}, nil)
	if !errors.Is(err, ErrRenamed) || err.Error() != "old was renamed on the drive to dir; list again" {
		t.Fatalf("renamed folder: %v", err)
	}
	if ents, _ := os.ReadDir(tree); len(ents) != 0 {
		t.Fatalf("a refused folder download wrote %d entries", len(ents))
	}
	if _, err := Download(context.Background(), c, DownloadJob{Folder: l.folder, Source: "/dir", Dest: tree, Jobs: 1,
		ExpectName: "dir", Transfer: seamTransfer}, nil); err != nil {
		t.Fatalf("matching folder name: %v", err)
	}
}
