// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/api"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// liveServer is a real server on loopback, with an account, its key and two folders.
type liveServer struct {
	d                 drive
	folder, other     string
	calls             *tuiCalls
	url, key, account string
}

// liveDrive is the TUI's drive on a real server on loopback, with an account, its key and two folders. Pieces are
// 1 MiB, so an upload can stop part way. calls records every call with its arrival order and answers.
func liveDrive(t *testing.T) (drive, string, string, *tuiCalls) {
	t.Helper()
	s := newLiveServer(t)
	return s.d, s.folder, s.other, s.calls
}

func newLiveServer(t *testing.T) liveServer {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.DataDir = dir
	cfg.Storage.MinFree = 0
	cfg.Store.Path = filepath.Join(dir, "selfcloud.db")
	cfg.Upload.MaxChunkSize = 1 << 20
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{Path: cfg.Store.Path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := api.New(api.Options{Config: cfg, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	acc := &store.Account{ID: id.New("acc"), Name: "tui", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now}
	secret, prefix, hash := auth.NewKey(auth.AccountKeyPrefix)
	key := &store.APIKey{ID: id.New("key"), AccountID: acc.ID, Name: "test", Prefix: prefix, Hash: hash, CreatedAt: now}
	f := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "tui", NameKey: "tui"}
	other := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "other", NameKey: "other"}
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		if err := tx.InsertAPIKey(ctx, key); err != nil {
			return err
		}
		if err := tx.InsertFolder(ctx, f, ""); err != nil {
			return err
		}
		return tx.InsertFolder(ctx, other, "")
	}); err != nil {
		t.Fatal(err)
	}
	var calls tuiCalls
	handler := s.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		held := calls.hold(r)
		c := calls.start(r)
		c.held = held
		cw := &statusWriter{ResponseWriter: w, afterWrite: calls.bodyHold(c, r)}
		handler.ServeHTTP(cw, r)
		calls.finish(c, cw, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", secret)
	// A loaded machine can take over a second to complete an upload, and this test is not about the header limit.
	c, err := files.Dial(conn.Global{URL: srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: 30 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return liveServer{d: drive{conn: c}, folder: f.ID, other: other.ID, calls: &calls, url: srv.URL, key: secret,
		account: acc.ID}
}

// tuiCall is one call the server saw: its arrival order, what a piece went at, and the answer.
type tuiCall struct {
	seq          int64
	method       string
	offset       string // the Upload-Offset a piece was sent at
	answerOffset string // the Upload-Offset of the answer
	length       int64
	status       int
	remote       string        // the client's address, for reporting a call that breaks a rule
	held         bool          // this is the piece held by holdFirstCopyPiece
	bodyHeld     bool          // this is the download held by holdDownloadBody, and its hold was reached
	bodyArmed    bool          // this is the download held by holdDownloadBody, whether or not its hold was reached
	path         string        // the request path
	began        time.Time     // when the handler started
	took         time.Duration // how long the handler ran, set in finish
	ctxErr       error         // the request context's error when the handler returned: set means the client hung up
}

// tuiCalls records every call in the order it arrives, not the order its answer is finished.
type tuiCalls struct {
	mu    sync.Mutex
	seq   atomic.Int64
	calls []*tuiCall
	// holdOffset, with holdGate, forces the order the CI hit: the cancelled first copy's last piece
	// waits before it is recorded until the resume is done, so it reaches its handler after the
	// resume's HEAD and after the resumed copy has completed the upload. holdRemote is the
	// connection that sent the upload's first piece.
	holdOffset string
	holdRemote string
	holdGate   chan struct{}
	holdDone   chan struct{}
	holdOnce   sync.Once
	doneOnce   sync.Once
	held       bool
	// bodyHoldAfter, when above 0, is the hold holdDownloadBody set for the next download.
	bodyHoldAfter int64
	bodyDone      chan struct{} // closed once that download is recorded by finish
}

// holdFirstCopyPiece makes the first PATCH at offset from the connection that sent the upload's
// first piece wait until releaseHold. It is called before the request is recorded, so the held
// piece arrives in the record after the calls that overtook it.
func (l *tuiCalls) holdFirstCopyPiece(offset string) {
	l.mu.Lock()
	l.holdOffset, l.holdGate, l.holdDone = offset, make(chan struct{}), make(chan struct{})
	l.mu.Unlock()
}

// releaseHold lets the held piece into its handler.
func (l *tuiCalls) releaseHold() {
	l.holdOnce.Do(func() {
		l.mu.Lock()
		gate := l.holdGate
		l.mu.Unlock()
		if gate != nil {
			close(gate)
		}
	})
}

// waitHeld waits until the held piece, if it ever arrived, has been answered.
func (l *tuiCalls) waitHeld() {
	l.mu.Lock()
	done, held := l.holdDone, l.held
	l.mu.Unlock()
	if held {
		<-done
	}
}

func (l *tuiCalls) hold(r *http.Request) bool {
	l.mu.Lock()
	gate := l.holdGate
	hold := gate != nil && !l.held && r.Method == http.MethodPatch &&
		r.Header.Get("Upload-Offset") == l.holdOffset && l.holdRemote != "" && r.RemoteAddr == l.holdRemote
	if hold {
		l.held = true
	}
	l.mu.Unlock()
	if hold {
		<-gate
	}
	return hold
}

// holdDownloadBody makes the next GET of a file's content stop once more than n bytes of its body are sent, until the
// client hangs up. The client then cannot have the whole file before its cancel takes effect.
func (l *tuiCalls) holdDownloadBody(n int64) {
	l.mu.Lock()
	l.bodyHoldAfter, l.bodyDone = n, make(chan struct{})
	l.mu.Unlock()
}

// bodyHold is what c's answer runs after each write of its body, or nil when c is not the download to hold.
func (l *tuiCalls) bodyHold(c *tuiCall, r *http.Request) func(w *statusWriter) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	after := l.bodyHoldAfter
	if after == 0 || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/content") {
		return nil
	}
	l.bodyHoldAfter = 0
	c.bodyArmed = true
	return func(w *statusWriter) error {
		if w.written <= after {
			return nil
		}
		l.mu.Lock()
		c.bodyHeld = true
		l.mu.Unlock()
		// The client must get every byte written so far: its report of them is what cancels.
		if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
			return err
		}
		<-r.Context().Done()
		return r.Context().Err()
	}
}

func (l *tuiCalls) start(r *http.Request) *tuiCall {
	c := &tuiCall{seq: l.seq.Add(1) - 1, method: r.Method, offset: r.Header.Get("Upload-Offset"),
		length: r.ContentLength, remote: r.RemoteAddr, path: r.URL.Path, began: time.Now()}
	l.mu.Lock()
	l.calls = append(l.calls, c)
	if l.holdGate != nil && r.Method == http.MethodPatch && r.Header.Get("Upload-Offset") == "0" {
		l.holdRemote = r.RemoteAddr
	}
	l.mu.Unlock()
	return c
}

func (l *tuiCalls) finish(c *tuiCall, w *statusWriter, r *http.Request) {
	l.mu.Lock()
	c.status, c.answerOffset = w.status, w.Header().Get("Upload-Offset")
	c.took, c.ctxErr = time.Since(c.began), r.Context().Err()
	if c.bodyArmed {
		close(l.bodyDone)
	}
	l.mu.Unlock()
	if c.held {
		l.doneOnce.Do(func() { close(l.holdDone) })
	}
}

// next is the seq the next call will get.
func (l *tuiCalls) next() int64 { return l.seq.Load() }

func (l *tuiCalls) all() []tuiCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]tuiCall, len(l.calls))
	for i, c := range l.calls {
		out[i] = *c
	}
	return out
}

// tuiResumePieces is the files tests' checkResume for this wrapper: only a PATCH that started
// before the resume's HEAD is ignored; every later PATCH must be 2xx and go on from the HEAD's
// answer with no gap and no step back. The one exception is the piece the test itself held: a
// non-2xx answer to that held piece is not counted. It can reach the handler after the HEAD, by
// which time the resumed copy has completed the upload and deleted its row, so the server rightly
// answers the stale piece not_found (the upload it names is gone); it is not part of the resumed
// upload.
func tuiResumePieces(calls []tuiCall, before int64) ([]tuiCall, error) {
	head := -1
	for i, c := range calls {
		if c.seq >= before && c.method == http.MethodHead {
			head = i
			break
		}
	}
	if head < 0 {
		return nil, fmt.Errorf("no HEAD after seq %d:\n%s", before, tuiCallLines(calls))
	}
	want, err := strconv.ParseInt(calls[head].answerOffset, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("the HEAD answered Upload-Offset %q, not a number: %v\n%s",
			calls[head].answerOffset, err, tuiCallLines(calls))
	}
	var pieces []tuiCall
	for _, c := range calls {
		if c.seq <= calls[head].seq || c.method != http.MethodPatch {
			continue
		}
		if c.held && (c.status < 200 || c.status >= 300) {
			continue
		}
		if c.status < 200 || c.status >= 300 {
			return nil, fmt.Errorf("the piece at offset %q (seq %d) was answered %d, want 2xx:\n%s",
				c.offset, c.seq, c.status, tuiCallLines(calls))
		}
		got, err := strconv.ParseInt(c.offset, 10, 64)
		if err != nil || got != want {
			return nil, fmt.Errorf("the piece (seq %d) went at offset %q, want %d: a resume takes no gap "+
				"and no step back:\n%s", c.seq, c.offset, want, tuiCallLines(calls))
		}
		pieces = append(pieces, c)
		want += c.length
	}
	return pieces, nil
}

func tuiCallLines(calls []tuiCall) string {
	var b strings.Builder
	for _, c := range calls {
		ctxErr := "-"
		if c.ctxErr != nil {
			ctxErr = c.ctxErr.Error()
		}
		fmt.Fprintf(&b, "  seq=%d %s %s offset=%q answered=%q status=%d took=%dms ctx=%s bodyHeld=%t remote=%s\n",
			c.seq, c.method, c.path, c.offset, c.answerOffset, c.status, c.took.Milliseconds(), ctxErr, c.bodyHeld, c.remote)
	}
	return b.String()
}

// statusWriter keeps the status a handler wrote, so only a piece the server took is counted. Unwrap
// lets the response controller reach the connection.
type statusWriter struct {
	http.ResponseWriter
	status     int
	written    int64
	afterWrite func(*statusWriter) error // runs after each write of the body, failed ones too; nil for none
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.written += int64(n)
	// Hooks also see writes the hang-up broke: the client can cancel from the bytes that left before the error.
	if w.afterWrite != nil {
		if hookErr := w.afterWrite(w); err == nil {
			err = hookErr
		}
	}
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func randomData(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// stopAt returns a report that cancels once more than n bytes are done.
func stopAt(n int64, cancel context.CancelFunc) func(Progress) {
	return func(p Progress) {
		if p.Done > n {
			cancel()
		}
	}
}

// failCopy fails the copy test and prints the server's call log, so a failure can be named from its output. When the
// error carries a Cause (a reason the CLI keeps for logs and tests only), it is printed on its own line.
func failCopy(t *testing.T, calls *tuiCalls, format string, args ...any) {
	t.Helper()
	var cause string
	for _, a := range args {
		var ee *exitcode.Error
		if err, ok := a.(error); ok && errors.As(err, &ee) && ee.Cause != nil {
			cause = "\ncause: " + ee.Cause.Error()
			break
		}
	}
	t.Fatalf("%s%s\nserver calls:\n%s", fmt.Sprintf(format, args...), cause, tuiCallLines(calls.all()))
}

// TestDriveCopyAgainstTheServer runs the TUI's real transfers: a file and a folder each way, an upload and a download
// stopped part way and copied again, which go on from where they stopped, and nothing written to the process's
// streams.
func TestDriveCopyAgainstTheServer(t *testing.T) {
	d, folder, _, calls := liveDrive(t)
	calls.holdFirstCopyPiece(strconv.FormatInt(1<<20, 10))
	t.Cleanup(calls.releaseHold)
	local := t.TempDir()
	big := randomData(t, 3<<20)
	writeFile(t, filepath.Join(local, "big.bin"), big)
	writeFile(t, filepath.Join(local, "photos", "a.txt"), []byte("a"))
	writeFile(t, filepath.Join(local, "photos", "sub", "b.txt"), []byte("bb"))
	up := Transfer{Upload: true, Local: filepath.Join(local, "big.bin"), SpaceID: folder, Remote: "/", Size: int64(len(big))}

	run := func(ctx context.Context, t Transfer, report func(Progress)) (Progress, error) {
		return d.Copy(ctx, t, report)
	}
	stdout, stderr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, outW
	streams := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(outR); streams <- b }()
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, os.Stderr = stdout, stderr
			_ = outW.Close()
			restored = true
		}
	}
	defer restore()

	ctx, cancel := context.WithCancel(context.Background())
	if _, err := run(ctx, up, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		failCopy(t, calls, "stopped upload: %v", err)
	}
	before := calls.next()
	p, err := run(context.Background(), up, nil)
	calls.releaseHold()
	calls.waitHeld()
	if err != nil || p.Files != 1 || p.Done != int64(len(big)) || p.Moved >= int64(len(big)) {
		failCopy(t, calls, "resumed upload: %+v %v", p, err)
	}
	pieces, err := tuiResumePieces(calls.all(), before)
	if err != nil {
		failCopy(t, calls, "%v", err)
	}
	var sent int64
	for _, piece := range pieces {
		sent += piece.length
	}
	if sent == 0 || sent >= int64(len(big)) {
		failCopy(t, calls, "the resumed upload sent %d of %d bytes", sent, len(big))
	}
	p, err = run(context.Background(), Transfer{Upload: true, Dir: true, Local: filepath.Join(local, "photos"),
		SpaceID: folder, Remote: "/"}, nil)
	if err != nil || p.Files != 2 || p.Failed != 0 {
		failCopy(t, calls, "folder upload: %+v %v", p, err)
	}
	items, err := d.List(context.Background(), folder, "/")
	if err != nil || len(items) != 2 {
		failCopy(t, calls, "drive listing %+v %v", items, err)
	}

	dest := t.TempDir()
	down := Transfer{SpaceID: folder, Remote: "/big.bin", Local: dest, Size: int64(len(big))}
	calls.holdDownloadBody(1 << 20)
	beforeStop := calls.next()
	ctx, cancel = context.WithCancel(context.Background())
	if _, err := run(ctx, down, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		failCopy(t, calls, "stopped download: %v", err)
	}
	// The client returns as soon as it cancels, which can be before the server has finished with the held call.
	select {
	case <-calls.bodyDone:
	case <-time.After(10 * time.Second):
		failCopy(t, calls, "the held download was not finished")
	}
	if !slices.ContainsFunc(calls.all(), func(c tuiCall) bool { return c.bodyHeld }) {
		failCopy(t, calls, "the stopped download was never held")
	}
	// A second GET means the client gave up on the held one and stopped a retry, which the hold did not cover.
	gets := 0
	for _, c := range calls.all() {
		if c.seq >= beforeStop && c.method == http.MethodGet && strings.HasSuffix(c.path, "/content") {
			gets++
		}
	}
	if gets != 1 {
		failCopy(t, calls, "the stopped download made %d content requests, want 1", gets)
	}
	if fi, err := os.Stat(filepath.Join(dest, "big.bin.part")); err != nil || fi.Size() == 0 {
		failCopy(t, calls, "no part file kept: %v", err)
	}
	p, err = run(context.Background(), down, nil)
	if err != nil || p.Files != 1 || p.Moved >= int64(len(big)) {
		failCopy(t, calls, "resumed download: %+v %v", p, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "big.bin")); err != nil || !bytes.Equal(got, big) {
		failCopy(t, calls, "the downloaded file differs: %v", err)
	}
	p, err = run(context.Background(), Transfer{Dir: true, SpaceID: folder, Remote: "/photos", Local: dest}, nil)
	if err != nil || p.Files != 2 {
		failCopy(t, calls, "folder download: %+v %v", p, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "photos", "sub", "b.txt")); err != nil || string(got) != "bb" {
		failCopy(t, calls, "the downloaded folder differs: %q %v", got, err)
	}
	if _, err := run(context.Background(), down, nil); err == nil {
		failCopy(t, calls, "a download over a local file was taken without Replace")
	}
	down.Replace = true
	if _, err := run(context.Background(), down, nil); err != nil {
		failCopy(t, calls, "download with Replace: %v", err)
	}

	// Keep both: the outcome carries the name the server gave the copy.
	p, err = run(context.Background(), Transfer{Upload: true, Local: filepath.Join(local, "big.bin"), SpaceID: folder,
		Remote: "/", Size: int64(len(big)), Rename: true}, nil)
	if err != nil || p.Name != "big (1).bin" || p.Renamed != 1 {
		failCopy(t, calls, "keep both: %+v %v", p, err)
	}
	// A folder copy stopped part way ends as stopped, as a file's does.
	writeFile(t, filepath.Join(local, "album", "track.bin"), big)
	ctx, cancel = context.WithCancel(context.Background())
	if _, err := run(ctx, Transfer{Upload: true, Dir: true, Local: filepath.Join(local, "album"), SpaceID: folder,
		Remote: "/"}, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		failCopy(t, calls, "stopped folder upload: %v", err)
	}
	// A name get will not write under is refused in plain words, with no command to run.
	writeFile(t, filepath.Join(local, ".hidden"), []byte("h"))
	if _, err := run(context.Background(), Transfer{Upload: true, Local: filepath.Join(local, ".hidden"),
		SpaceID: folder, Remote: "/", Size: 1}, nil); err != nil {
		failCopy(t, calls, "%v", err)
	}
	_, err = run(context.Background(), Transfer{SpaceID: folder, Remote: "/.hidden", Local: t.TempDir(), Size: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "starts with a dot") || strings.Contains(err.Error(), "selfcloud") {
		failCopy(t, calls, "hidden name: %v", err)
	}
	restore()
	if out := <-streams; len(out) != 0 {
		failCopy(t, calls, "the transfers wrote to the process's streams: %q", out)
	}
}

// TestDriveOrganiseAgainstTheServer makes a folder, renames it and moves it to the Trash with the TUI's real drive, and
// lists the folder after each step.
func TestDriveOrganiseAgainstTheServer(t *testing.T) {
	d, folder, _, _ := liveDrive(t)
	ctx := context.Background()
	list := func(want string) Item {
		t.Helper()
		items, err := d.List(ctx, folder, "/")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, item := range items {
			names = append(names, item.Name)
		}
		if got := strings.Join(names, ","); got != want {
			t.Fatalf("listing %q, want %q", got, want)
		}
		if len(items) == 0 {
			return Item{}
		}
		if items[0].ID == "" {
			t.Fatalf("no node id in %+v", items[0])
		}
		return items[0]
	}
	if err := d.Mkdir(ctx, folder, "/", "made"); err != nil {
		t.Fatal(err)
	}
	made := list("made")
	if !made.Dir {
		t.Fatalf("made is not a folder: %+v", made)
	}
	if err := d.Mkdir(ctx, folder, "/", "made"); err == nil {
		t.Fatal("a second folder of the same name was made")
	}
	if err := d.Mkdir(ctx, folder, "/made", ".."); err == nil {
		t.Fatal(`the name ".." was taken`)
	}
	if err := d.Rename(ctx, made.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if renamed := list("renamed"); renamed.ID != made.ID {
		t.Fatalf("the rename made a new node: %+v", renamed)
	}
	if err := d.Trash(ctx, made.ID, ""); err != nil {
		t.Fatal(err)
	}
	list("")
}

// liveItems lists a drive folder's items.
func liveItems(t *testing.T, d drive, folder, dir string) []Item {
	t.Helper()
	items, err := d.List(context.Background(), folder, dir)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

// liveItem finds one item by name.
func liveItem(t *testing.T, items []Item, name string) Item {
	t.Helper()
	for _, item := range items {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("no item %q in %+v", name, items)
	return Item{}
}

// liveUpload copies a local file or folder to the drive.
func liveUpload(t *testing.T, d drive, folder, remote, local string, dir bool) {
	t.Helper()
	tr := Transfer{Upload: true, Dir: dir, Local: local, SpaceID: folder, Remote: remote}
	if !dir {
		fi, err := os.Stat(local)
		if err != nil {
			t.Fatal(err)
		}
		tr.Size = fi.Size()
	}
	if _, err := d.Copy(context.Background(), tr, nil); err != nil {
		t.Fatal(err)
	}
}

// TestDriveFetchAgainstTheServer downloads a file and a folder with the TUI's real Fetch: the files are verified and
// what Trash does after Fetch is the move.
func TestDriveFetchAgainstTheServer(t *testing.T) {
	d, folder, _, _ := liveDrive(t)
	ctx := context.Background()
	local := t.TempDir()
	big := randomData(t, 2<<20)
	writeFile(t, filepath.Join(local, "big.bin"), big)
	liveUpload(t, d, folder, "/", filepath.Join(local, "big.bin"), false)
	item := liveItem(t, liveItems(t, d, folder, "/"), "big.bin")

	dest := t.TempDir()
	tr := Transfer{SpaceID: folder, Remote: "/big.bin", Local: dest, Size: int64(len(big)), Move: true, ID: item.ID}
	p, err := d.Fetch(ctx, tr, nil)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "big.bin")); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("the fetched file differs: %v", err)
	}
	if len(liveItems(t, d, folder, "/")) != 1 {
		t.Fatal("Fetch trashed the drive item")
	}
	if err := d.Trash(ctx, item.ID, p.VerifiedETag); err != nil {
		t.Fatal(err)
	}
	if items := liveItems(t, d, folder, "/"); len(items) != 0 {
		t.Fatalf("after Trash: %+v", items)
	}

	writeFile(t, filepath.Join(local, "photos", "a.txt"), []byte("a"))
	writeFile(t, filepath.Join(local, "photos", "sub", "b.txt"), []byte("bb"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "photos"), true)
	photos := liveItem(t, liveItems(t, d, folder, "/"), "photos")
	folderDest := t.TempDir()
	tr = Transfer{Dir: true, SpaceID: folder, Remote: "/photos", Local: folderDest, Move: true, ID: photos.ID}
	p, err = d.Fetch(ctx, tr, nil)
	if err != nil {
		t.Fatalf("folder fetch: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(folderDest, "photos", "sub", "b.txt")); err != nil || string(got) != "bb" {
		t.Fatalf("the fetched folder differs: %q %v", got, err)
	}
	if err := d.Trash(ctx, photos.ID, p.VerifiedETag); err != nil {
		t.Fatal(err)
	}
	if items := liveItems(t, d, folder, "/"); len(items) != 0 {
		t.Fatalf("after the folder Trash: %+v", items)
	}
}

func TestRetryFolderMoveAgainstTheServer(t *testing.T) {
	for _, tc := range []struct {
		name, existing string
		wantMove       bool
	}{
		{"same content", "one", true},
		{"different content of the same size", "old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, folder, _, _ := liveDrive(t)
			src := filepath.Join(t.TempDir(), "photos")
			contents := map[string]string{"a.txt": "one", "b.txt": "two", "sub/c.txt": "three"}
			for rel, data := range contents {
				writeFile(t, filepath.Join(src, rel), []byte(data))
			}
			liveUpload(t, d, folder, "/", src, true)
			photos := liveItem(t, liveItems(t, d, folder, "/"), "photos")
			dest := t.TempDir()
			existing := filepath.Join(dest, "photos", "a.txt")
			writeFile(t, existing, []byte(tc.existing))

			// Run the move job without permission to overwrite a different file.
			m := moveDownloadModel()
			m.drive, m.listening = d, true
			m.panes[0].path, m.panes[1].spaceID = dest, folder
			cmd := m.queueCopy([]Item{photos}, 1, nil, false, false, true, copyGuard{})
			done := cmd().(jobDoneMsg)
			items := liveItems(t, d, folder, "/")
			if !tc.wantMove {
				if done.err == nil || done.progress.Failed != 1 || len(items) != 1 || items[0].ID != photos.ID {
					t.Fatalf("conflicting move: %+v, drive items %+v", done, items)
				}
				if got, err := os.ReadFile(existing); err != nil || string(got) != tc.existing {
					t.Fatalf("existing file: %q, %v", got, err)
				}
				return
			}
			if done.err != nil || done.trashErr != nil || done.changed || len(items) != 0 {
				t.Fatalf("retry: %v, Trash: %v, changed: %v, drive items %+v", done.err, done.trashErr, done.changed, items)
			}
			if done.progress.Files != 2 || done.progress.Skipped != 1 {
				t.Fatalf("retry progress: %+v", done.progress)
			}
			for rel, want := range contents {
				if got, err := os.ReadFile(filepath.Join(dest, "photos", rel)); err != nil || string(got) != want {
					t.Errorf("%s: %q, %v, want %q", rel, got, err, want)
				}
			}
		})
	}
}

// TestDriveFetchRefusesAnItemChangedOnTheDrive: the item is downloaded, then changes on the drive before Fetch's second
// listing, so Fetch reports it and the TUI never trashes it.
func TestDriveFetchRefusesAnItemChangedOnTheDrive(t *testing.T) {
	d, folder, _, _ := liveDrive(t)
	ctx := context.Background()
	local := t.TempDir()
	writeFile(t, filepath.Join(local, "changing.bin"), []byte("data"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "changing.bin"), false)
	item := liveItem(t, liveItems(t, d, folder, "/"), "changing.bin")
	var hookErr error
	afterVerify = func() { hookErr = d.Rename(ctx, item.ID, "renamed.bin") }
	t.Cleanup(func() { afterVerify = nil })

	dest := t.TempDir()
	tr := Transfer{SpaceID: folder, Remote: "/changing.bin", Local: dest, Size: 4, Move: true, ID: item.ID}
	_, err := d.Fetch(ctx, tr, nil)
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if err == nil || !strings.Contains(err.Error(), "changed on the drive during the move, so it stays on the drive") {
		t.Fatalf("changed item: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "changing.bin")); err != nil {
		t.Fatalf("the downloaded file is gone: %v", err)
	}
	if got := liveItem(t, liveItems(t, d, folder, "/"), "renamed.bin"); got.ID != item.ID {
		t.Fatalf("the drive item is not the renamed one: %+v", got)
	}
}

// TestDriveMoveAgainstTheServer moves a file with the server's own move, into a subfolder and across folders.
func TestDriveMoveAgainstTheServer(t *testing.T) {
	d, folder, other, _ := liveDrive(t)
	ctx := context.Background()
	local := t.TempDir()
	writeFile(t, filepath.Join(local, "a.txt"), []byte("a"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "a.txt"), false)
	if err := d.Mkdir(ctx, folder, "/", "dest"); err != nil {
		t.Fatal(err)
	}
	item := liveItem(t, liveItems(t, d, folder, "/"), "a.txt")
	if err := d.Move(ctx, item.ID, folder, "/dest", files.ConflictFail); err != nil {
		t.Fatal(err)
	}
	liveItem(t, liveItems(t, d, folder, "/dest"), "a.txt")
	if got := liveItems(t, d, folder, "/"); len(got) != 1 || got[0].Name != "dest" {
		t.Fatalf("after the move: %+v", got)
	}
	if err := d.Move(ctx, item.ID, other, "/", files.ConflictFail); err != nil {
		t.Fatalf("across folders: %v", err)
	}
	liveItem(t, liveItems(t, d, other, "/"), "a.txt")
	if got := liveItems(t, d, folder, "/dest"); len(got) != 0 {
		t.Fatalf("the item is still in the first folder: %+v", got)
	}
	if got := liveItems(t, d, folder, "/"); len(got) != 1 || got[0].Name != "dest" {
		t.Fatalf("the moved item left a copy: %+v", got)
	}
}

// TestDriveMoveConflictsAgainstTheServer: the server refuses a taken name, renames for Keep both, and replaces a file
// with Replace.
func TestDriveMoveConflictsAgainstTheServer(t *testing.T) {
	d, folder, _, _ := liveDrive(t)
	ctx := context.Background()
	local := t.TempDir()
	if err := d.Mkdir(ctx, folder, "/", "dest"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(local, "same.txt"), []byte("root"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "same.txt"), false)
	writeFile(t, filepath.Join(local, "dest", "same.txt"), []byte("dest"))
	liveUpload(t, d, folder, "/dest", filepath.Join(local, "dest", "same.txt"), false)
	item := liveItem(t, liveItems(t, d, folder, "/"), "same.txt")
	if err := d.Move(ctx, item.ID, folder, "/dest", files.ConflictFail); err == nil {
		t.Fatal("a taken name was moved over")
	}
	if err := d.Move(ctx, item.ID, folder, "/dest", files.ConflictRename); err != nil {
		t.Fatal(err)
	}
	liveItem(t, liveItems(t, d, folder, "/dest"), "same (1).txt")

	writeFile(t, filepath.Join(local, "r.txt"), []byte("new"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "r.txt"), false)
	writeFile(t, filepath.Join(local, "dest", "r.txt"), []byte("old"))
	liveUpload(t, d, folder, "/dest", filepath.Join(local, "dest", "r.txt"), false)
	r := liveItem(t, liveItems(t, d, folder, "/"), "r.txt")
	if err := d.Move(ctx, r.ID, folder, "/dest", files.ConflictReplace); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got := t.TempDir()
	if _, err := d.Copy(ctx, Transfer{SpaceID: folder, Remote: "/dest/r.txt", Local: got, Size: 3}, nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(got, "r.txt")); err != nil || string(b) != "new" {
		t.Fatalf("Replace kept the old file: %q %v", b, err)
	}
}

// TestDriveFetchNeverDownloadsOrTrashesAnotherNode: a move's transfer names a node id and a path, and Fetch must use the
// node only while the id is still in that parent under that name. Otherwise it downloads and the runner would trash a
// node the path did not name.
func TestDriveFetchNeverDownloadsOrTrashesAnotherNode(t *testing.T) {
	local := t.TempDir()
	writeFile(t, filepath.Join(local, "a.txt"), []byte("a"))
	writeFile(t, filepath.Join(local, "b.txt"), []byte("b"))
	for _, tc := range []struct {
		name string
		// setup uploads the two files and returns the mismatched transfer.
		setup func(t *testing.T, d drive, folder, other string) Transfer
		// aAt and bAt are the pane and folder each file stays in; bAt is "" when there is no B.
		aAt, bAt          string
		aDir, bDir, bName string
	}{
		{"id in another folder", func(t *testing.T, d drive, folder, other string) Transfer {
			liveUpload(t, d, other, "/", filepath.Join(local, "a.txt"), false)
			liveUpload(t, d, folder, "/", filepath.Join(local, "b.txt"), false)
			a := liveItem(t, liveItems(t, d, other, "/"), "a.txt")
			return Transfer{SpaceID: folder, Remote: "/b.txt", Local: t.TempDir(), Size: 1, Move: true, ID: a.ID}
		}, "other", "folder", "/", "/", "b.txt"},
		{"id in a subfolder", func(t *testing.T, d drive, folder, other string) Transfer {
			if err := d.Mkdir(context.Background(), folder, "/", "sub"); err != nil {
				t.Fatal(err)
			}
			liveUpload(t, d, folder, "/sub", filepath.Join(local, "a.txt"), false)
			a := liveItem(t, liveItems(t, d, folder, "/sub"), "a.txt")
			return Transfer{SpaceID: folder, Remote: "/a.txt", Local: t.TempDir(), Size: 1, Move: true, ID: a.ID}
		}, "folder", "", "/sub", "", ""},
		{"same parent, another name", func(t *testing.T, d drive, folder, other string) Transfer {
			liveUpload(t, d, folder, "/", filepath.Join(local, "a.txt"), false)
			liveUpload(t, d, folder, "/", filepath.Join(local, "b.txt"), false)
			a := liveItem(t, liveItems(t, d, folder, "/"), "a.txt")
			return Transfer{SpaceID: folder, Remote: "/b.txt", Local: t.TempDir(), Size: 1, Move: true, ID: a.ID}
		}, "folder", "folder", "/", "/", "b.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, folder, other, _ := liveDrive(t)
			ctx := context.Background()
			tr := tc.setup(t, d, folder, other)
			if _, err := d.Fetch(ctx, tr, nil); err == nil ||
				!strings.Contains(err.Error(), "changed on the drive during the move, so it stays on the drive") {
				t.Fatalf("mismatched transfer: %v", err)
			}
			if _, err := os.Stat(filepath.Join(tr.Local, "b.txt")); err == nil {
				t.Fatal("the path's bytes were downloaded")
			}
			if _, err := os.Stat(filepath.Join(tr.Local, "a.txt")); err == nil {
				t.Fatal("the id's bytes were downloaded")
			}
			// The id stays where it was, and B stays where it was: Fetch never trashes and the runner sees an error.
			pane := map[string]string{"folder": folder, "other": other}
			liveItem(t, liveItems(t, d, pane[tc.aAt], tc.aDir), "a.txt")
			if tc.bAt != "" {
				liveItem(t, liveItems(t, d, pane[tc.bAt], tc.bDir), tc.bName)
			}
		})
	}
}

// TestDriveFetchRefusesAFolderNoLongerAtItsPath: the transfer's id and path no longer name the same folder, so Fetch
// must not download the new folder and the runner must not trash the old one.
func TestDriveFetchRefusesAFolderNoLongerAtItsPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		// away moves the old folder between the listing the transfer was made from and the Fetch.
		away func(ctx context.Context, d drive, folder, other, id string) error
		// oldPane, oldDir and oldName are where the old folder stays.
		oldPane, oldDir, oldName string
	}{
		{"renamed in place", func(ctx context.Context, d drive, folder, other, id string) error {
			return d.Rename(ctx, id, "moved")
		}, "folder", "/", "moved"},
		{"moved to another folder", func(ctx context.Context, d drive, folder, other, id string) error {
			return d.Move(ctx, id, other, "/", files.ConflictFail)
		}, "other", "/", "photos"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, folder, other, _ := liveDrive(t)
			ctx := context.Background()
			local := t.TempDir()
			writeFile(t, filepath.Join(local, "photos", "a.txt"), []byte("a"))
			liveUpload(t, d, folder, "/", filepath.Join(local, "photos"), true)
			old := liveItem(t, liveItems(t, d, folder, "/"), "photos")
			// A new folder takes the old path's name before the Fetch.
			if err := tc.away(ctx, d, folder, other, old.ID); err != nil {
				t.Fatal(err)
			}
			if err := d.Mkdir(ctx, folder, "/", "photos"); err != nil {
				t.Fatal(err)
			}
			dest := t.TempDir()
			tr := Transfer{Dir: true, SpaceID: folder, Remote: "/photos", Local: dest, Move: true, ID: old.ID}
			if _, err := d.Fetch(ctx, tr, nil); err == nil ||
				!strings.Contains(err.Error(), "changed on the drive during the move, so it stays on the drive") {
				t.Fatalf("folder no longer at its path: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dest, "photos")); err == nil {
				t.Fatal("the new folder's bytes were downloaded")
			}
			// Both folders are still there: Fetch never trashes, and the runner never sees a nil error here.
			pane := map[string]string{"folder": folder, "other": other}
			liveItem(t, liveItems(t, d, pane[tc.oldPane], tc.oldDir), tc.oldName)
			liveItem(t, liveItems(t, d, folder, "/"), "photos")
		})
	}
}

// call makes one fixture request with token and returns the answer with its body read.
func (s liveServer) call(t *testing.T, token, method, path string, header http.Header, body []byte) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, s.url+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, values := range header {
		req.Header[k] = values
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func jsonHeader() http.Header { return http.Header{"Content-Type": {"application/json"}} }

func jsonDoc(t *testing.T, doc any) []byte {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// deviceToken signs a new person in with a device token, through the public routes, and returns the token. The account
// key stays the fixture's own credential.
func (s liveServer) deviceToken(t *testing.T) string {
	t.Helper()
	token, _ := s.userToken(t, s.account, s.key, "owner@example.test")
	return token
}

// userToken makes a user in an account and signs it in with a device token, returning the token and the user's id.
func (s liveServer) userToken(t *testing.T, accountID, accountKey, email string) (token, userID string) {
	t.Helper()
	resp, body := s.call(t, accountKey, http.MethodPost, "/api/v1/accounts/"+accountID+"/users", jsonHeader(),
		jsonDoc(t, map[string]any{"email": email, "verification": "link"}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d %s", resp.StatusCode, body)
	}
	var user struct {
		ID           string `json:"id"`
		Verification struct {
			Token string `json:"token"`
		} `json:"verification"`
	}
	if err := json.Unmarshal(body, &user); err != nil || user.Verification.Token == "" {
		t.Fatalf("create user answer %q: %v", body, err)
	}

	verify, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/auth/verify",
		strings.NewReader(`{"token":"`+user.Verification.Token+`","password":"correct horse battery staple"}`))
	if err != nil {
		t.Fatal(err)
	}
	verify.Header.Set("Content-Type", "application/json")
	verified, err := http.DefaultClient.Do(verify)
	if err != nil {
		t.Fatal(err)
	}
	verifiedBody, _ := io.ReadAll(verified.Body)
	verified.Body.Close()
	if verified.StatusCode != http.StatusOK {
		t.Fatalf("verify: %d %s", verified.StatusCode, verifiedBody)
	}
	var session struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(verifiedBody, &session); err != nil || session.CSRFToken == "" {
		t.Fatalf("verify answer %q: %v", verifiedBody, err)
	}
	var cookie *http.Cookie
	for _, c := range verified.Cookies() {
		if strings.Contains(c.Name, "session") {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("verify answer has no session cookie")
	}

	var started struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	resp, body = s.call(t, accountKey, http.MethodPost, "/api/v1/auth/cli/start", jsonHeader(),
		jsonDoc(t, map[string]any{"client_name": "tui test"}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("cli start: %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &started); err != nil || started.DeviceCode == "" || started.UserCode == "" {
		t.Fatalf("cli start answer %q: %v", body, err)
	}

	approve, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/auth/cli/approve",
		bytes.NewReader(jsonDoc(t, map[string]any{"user_code": started.UserCode})))
	if err != nil {
		t.Fatal(err)
	}
	approve.Header.Set("Content-Type", "application/json")
	approve.Header.Set("Origin", "http://localhost:8080")
	approve.Header.Set("X-CSRF-Token", session.CSRFToken)
	approve.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	approved, err := http.DefaultClient.Do(approve)
	if err != nil {
		t.Fatal(err)
	}
	approvedBody, _ := io.ReadAll(approved.Body)
	approved.Body.Close()
	if approved.StatusCode != http.StatusOK {
		t.Fatalf("cli approve: %d %s", approved.StatusCode, approvedBody)
	}

	resp, body = s.call(t, accountKey, http.MethodPost, "/api/v1/auth/cli/poll", jsonHeader(),
		jsonDoc(t, map[string]any{"device_code": started.DeviceCode}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cli poll: %d %s", resp.StatusCode, body)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &issued); err != nil || issued.Token == "" {
		t.Fatalf("cli poll answer %q: %v", body, err)
	}
	return issued.Token, user.ID
}

// TestDriveListsLocateAndCopyByIDAgainstTheServer: the drive lists read the server's pages, Locate names the folder and
// the path, and a copy by node id downloads a list row's file or folder.
func TestDriveListsLocateAndCopyByIDAgainstTheServer(t *testing.T) {
	s := newLiveServer(t)
	token := s.deviceToken(t)
	t.Setenv("SELFCLOUD_TOKEN", token)
	// A loaded machine can take over a second to complete an upload, and this test is not about the header limit.
	c2, err := files.Dial(conn.Global{URL: s.url, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: 30 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d := drive{conn: c2}
	ctx := context.Background()
	home, err := d.Home(ctx)
	if err != nil || home == "" {
		t.Fatalf("home = %q, %v", home, err)
	}
	local := t.TempDir()
	data := []byte("list row bytes")
	writeFile(t, filepath.Join(local, "a.txt"), data)
	liveUpload(t, d, home, "/", filepath.Join(local, "a.txt"), false)
	a := liveItem(t, liveItems(t, d, home, "/"), "a.txt")

	resp, body := s.call(t, token, http.MethodPut, "/api/v1/nodes/"+a.ID+"/star", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("star: %d %s", resp.StatusCode, body)
	}

	starred, more, err := d.ListItems(ctx, "starred", "", maxListItems)
	if err != nil {
		t.Fatalf("starred: %v", err)
	}
	if more || len(starred) != 1 || starred[0].ID != a.ID || starred[0].SpaceID != home {
		t.Fatalf("starred = %+v, more %v", starred, more)
	}
	if _, _, err := d.ListItems(ctx, "recent", "", maxListItems); err != nil {
		t.Fatalf("recent: %v", err)
	}
	if _, _, err := d.ListItems(ctx, "shared", "", maxListItems); err != nil {
		t.Fatalf("shared: %v", err)
	}
	found, more, err := d.ListItems(ctx, "search", "a.txt", maxListItems)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if more {
		t.Fatal("a one-file search had more")
	}
	if got := liveItem(t, found, "a.txt"); got.ID != a.ID {
		t.Fatalf("search found %+v", got)
	}

	spaceID, parentPath, reachable, err := d.Locate(ctx, a.ID)
	if err != nil || !reachable || spaceID != home || parentPath != "/" {
		t.Fatalf("locate = %q %q %v %v", spaceID, parentPath, reachable, err)
	}

	dest := t.TempDir()
	if _, err := d.Copy(ctx, Transfer{ID: a.ID, Local: dest, Size: int64(len(data))}, nil); err != nil {
		t.Fatalf("copy by id: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "a.txt")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the file copied by id differs: %q %v", got, err)
	}

	if err := d.Mkdir(ctx, home, "/", "sub"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(local, "b.txt"), []byte("bb"))
	liveUpload(t, d, home, "/sub", filepath.Join(local, "b.txt"), false)
	sub := liveItem(t, liveItems(t, d, home, "/"), "sub")
	if spaceID, parentPath, reachable, err := d.Locate(ctx, sub.ID); err != nil || !reachable ||
		spaceID != home || parentPath != "/" {
		t.Fatalf("locate folder = %q %q %v %v", spaceID, parentPath, reachable, err)
	}
	b := liveItem(t, liveItems(t, d, home, "/sub"), "b.txt")
	if _, parentPath, _, err := d.Locate(ctx, b.ID); err != nil || parentPath != "/sub" {
		t.Fatalf("locate nested = %q %v", parentPath, err)
	}
	folderDest := t.TempDir()
	if _, err := d.Copy(ctx, Transfer{ID: sub.ID, Dir: true, Local: folderDest}, nil); err != nil {
		t.Fatalf("folder copy by id: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(folderDest, "sub", "b.txt")); err != nil || string(got) != "bb" {
		t.Fatalf("the folder copied by id differs: %q %v", got, err)
	}
}

// TestDriveNodePlaceAgainstTheServer: a second account that cannot reach a shared folder's parent opens the folder by
// its node id, lists it, makes a folder in it, and downloads a file from it by id.
func TestDriveNodePlaceAgainstTheServer(t *testing.T) {
	s := newLiveServer(t)
	ctx := context.Background()
	if err := s.d.Mkdir(ctx, s.folder, "/", "shared"); err != nil {
		t.Fatal(err)
	}
	shared := liveItem(t, liveItems(t, s.d, s.folder, "/"), "shared")
	local := t.TempDir()
	data := []byte("node place bytes")
	writeFile(t, filepath.Join(local, "n.txt"), data)
	liveUpload(t, s.d, s.folder, "/shared", filepath.Join(local, "n.txt"), false)
	file := liveItem(t, liveItems(t, s.d, s.folder, "/shared"), "n.txt")

	token2, user2 := s.userToken(t, s.account, s.key, "second@example.test")
	resp, body := s.call(t, s.key, http.MethodPut, "/api/v1/nodes/"+shared.ID+"/permissions/"+user2, jsonHeader(),
		jsonDoc(t, map[string]any{"role": "editor"}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("share: %d %s", resp.StatusCode, body)
	}

	t.Setenv("SELFCLOUD_TOKEN", token2)
	// A loaded machine can take over a second to complete an upload, and this test is not about the header limit.
	c2, err := files.Dial(conn.Global{URL: s.url, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: 30 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d := drive{conn: c2}
	rows, _, err := d.ListItems(ctx, "shared", "", 500)
	if err != nil {
		t.Fatalf("list shared with me: %v", err)
	}
	var row Item
	for _, it := range rows {
		if it.ID == shared.ID {
			row = it
			break
		}
	}
	if row.ID == "" {
		t.Fatalf("shared with me does not hold %s: %+v", shared.ID, rows)
	}
	if row.SpaceID == "" {
		t.Fatalf("shared row names no folder: %+v", row)
	}
	spaceID, _, reachable, err := d.Locate(ctx, shared.ID)
	if err != nil || reachable {
		t.Fatalf("locate = space %q, reachable %v, %v", spaceID, reachable, err)
	}
	if spaceID == "" {
		spaceID = row.SpaceID
	}

	items, err := d.ListNode(ctx, shared.ID)
	if err != nil {
		t.Fatalf("list node: %v", err)
	}
	if got := liveItem(t, items, "n.txt"); got.ID != file.ID {
		t.Fatalf("listed %+v, want n.txt %s", got, file.ID)
	}

	if err := d.MkdirIn(ctx, spaceID, shared.ID, "made"); err != nil {
		t.Fatalf("mkdir in: %v", err)
	}
	items, err = d.ListNode(ctx, shared.ID)
	if err != nil {
		t.Fatalf("list node after mkdir: %v", err)
	}
	liveItem(t, items, "made")

	dest := t.TempDir()
	if _, err := d.Copy(ctx, Transfer{ID: file.ID, Local: dest, Size: int64(len(data))}, nil); err != nil {
		t.Fatalf("copy by id: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "n.txt")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the file copied by id differs: %q %v", got, err)
	}
}
