// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/names"
	"golang.org/x/time/rate"
)

// hashSkipLimit is the size above which files of the same size are skipped without being hashed, unless --checksum is
// given. It is a variable so a test can make a small file take the same path.
var hashSkipLimit int64 = 256 << 20

// hashLocal reads a local file and returns its SHA-256 in hex. Tests replace it.
var hashLocal = func(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return hashReader(f)
}

// hashReader returns the SHA-256 of r in hex.
func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// treeNow is the clock the whole-directory summary reads. Tests replace it.
var treeNow = time.Now
var treeTerm = func() string { return os.Getenv("TERM") }
var treeWidth = progress.TerminalWidth
var treeHeight = progress.TerminalHeight

// treeFile is one file of a local or distant tree.
type treeFile struct {
	rel     string
	local   string
	size    int64
	mod     time.Time
	sha     string
	kind    string     // file, dir, link or other
	nameErr error      // the server name cannot be represented on this machine
	folder  bool       // the refused name belongs to a folder and its subtree
	change  nameChange // what the remote name dropped from the local name
	err     error      // the item cannot be sent; it is reported failed and not uploaded
}

// treeItem is one file's JSON entry.
type treeItem struct {
	Rel     string `json:"rel"`
	ID      string `json:"id,omitempty"`
	Size    int64  `json:"size,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Checked string `json:"checked,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
	code    int

	verifiedEqual bool
}

// putTreeReport is put -r's JSON answer.
type putTreeReport struct {
	Sent         []treeItem    `json:"sent"`
	Made         []string      `json:"made"`
	Renamed      []string      `json:"renamed,omitempty"`
	Skipped      []treeItem    `json:"skipped"`
	Failed       []treeItem    `json:"failed"`
	NotStarted   []string      `json:"not_started,omitempty"`
	ExpiredParts []expiredPart `json:"expired_parts,omitempty"`
	BWLimit      int64         `json:"bwlimit,omitempty"`
}

// getTreeReport is get -r's JSON answer.
type getTreeReport struct {
	Got          []treeItem    `json:"got"`
	Made         []string      `json:"made"`
	Skipped      []treeItem    `json:"skipped"`
	Failed       []treeItem    `json:"failed"`
	ExpiredParts []expiredPart `json:"expired_parts,omitempty"`
}

// treeOutput prints the lines as they happen, above the group's line, and keeps the JSON answer.
type treeOutput struct {
	mu           sync.Mutex
	stdout       io.Writer
	stderr       io.Writer
	g            conn.Global
	group        *progress.Group
	panel        *progress.Panel
	verbose      bool
	quiet        bool
	bwlimit      int64
	refusedNames int
	put          *putTreeReport
	get          *getTreeReport
	dirs         int
	moved        int64
	sizes        map[string]int64
	start        time.Time
	events       TreeEvents
}

func (t *treeOutput) result(code int) TreeResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := TreeResult{ExitCode: code, RefusedNames: t.refusedNames, BytesMoved: t.moved}
	if t.put != nil {
		r.Made = append(r.Made, t.put.Made...)
		r.Renamed = append(r.Renamed, t.put.Renamed...)
		r.NotStarted = append(r.NotStarted, t.put.NotStarted...)
		for _, i := range t.put.Sent {
			r.Sent = append(r.Sent, TreeItemResult{Rel: i.Rel, ID: i.ID, Size: t.sizes[i.Rel]})
		}
		for _, i := range t.put.Skipped {
			r.Skipped = append(r.Skipped, TreeItemResult{Rel: i.Rel, Reason: i.Reason})
		}
		for _, i := range t.put.Failed {
			r.Failed = append(r.Failed, TreeItemResult{Rel: i.Rel, Message: i.Message, Code: i.code})
		}
	} else {
		r.Made = append(r.Made, t.get.Made...)
		for _, i := range t.get.Got {
			r.Got = append(r.Got, TreeItemResult{Rel: i.Rel, Size: i.Size, SHA256: i.SHA256, Checked: i.Checked})
		}
		for _, i := range t.get.Skipped {
			item := TreeItemResult{Rel: i.Rel, Reason: i.Reason, VerifiedEqual: i.verifiedEqual}
			if i.verifiedEqual {
				item.Size = t.sizes[i.Rel]
			}
			r.Skipped = append(r.Skipped, item)
		}
		for _, i := range t.get.Failed {
			r.Failed = append(r.Failed, TreeItemResult{Rel: i.Rel, Message: i.Message, Code: i.code})
		}
	}
	for _, p := range expiredParts {
		r.ExpiredParts = append(r.ExpiredParts, ExpiredPart{Path: p.Path, Size: p.Size, IdleSeconds: p.IdleSeconds})
	}
	return r
}

type treeEventSink struct {
	progress.Sink
	events FileEvents
	done   int64
}

func (s *treeEventSink) Set(done int64) { s.done = done; s.Sink.Set(done); s.events.Progress(done) }
func (s *treeEventSink) Add(n int64)    { s.done += n; s.Sink.Add(n); s.events.Progress(s.done) }
func (s *treeEventSink) Finish()        { s.Sink.Finish(); s.events.Finished() }
func (s *treeEventSink) Stop()          { s.Sink.Stop(); s.events.Stopped() }

func newTreeOutput(stdout, stderr io.Writer, g conn.Global, tf transferFlags, files int, bytes int64,
	send bool, header string) *treeOutput {
	t := &treeOutput{stdout: stdout, stderr: stderr, g: g, start: treeNow(), verbose: tf.verbose || tf.quiet,
		quiet: tf.quiet, bwlimit: tf.limit}
	if send {
		t.put = &putTreeReport{Sent: []treeItem{}, Made: []string{}, Skipped: []treeItem{}, Failed: []treeItem{}}
		if tf.limit > 0 {
			t.put.BWLimit = tf.limit
		}
	} else {
		t.get = &getTreeReport{Got: []treeItem{}, Made: []string{}, Skipped: []treeItem{}, Failed: []treeItem{}}
	}
	if treePanelEnabled(stderr, g, tf) {
		t.panel = progress.NewPanel(stderr, stdout, header, files, bytes, progress.Options{Limit: tf.limit})
		if !send {
			t.panel.Verb("got")
		}
		t.panel.Show()
	} else if !g.JSON && !tf.quiet && isTerminalOutput(stderr) {
		t.group = progress.NewGroup(stderr, stdout, files, bytes, progress.Options{Limit: tf.limit})
	}
	return t
}

func treePanelEnabled(stderr io.Writer, g conn.Global, tf transferFlags) bool {
	return !g.JSON && !tf.quiet && isTerminalOutput(stderr) && treeTerm() != "dumb" && treeWidth() >= 60 && treeHeight() >= 12
}

func (t *treeOutput) item(parts ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.g.JSON {
		return
	}
	for i := range parts {
		parts[i] = progress.Sanitize(parts[i])
	}
	line := strings.Join(parts, "\t")
	if t.panel != nil {
		sent, got, skipped, failed := t.countsLocked()
		t.panel.Counts(sent+got+skipped+failed, skipped, failed, t.dirs)
	}
	if !t.verbose && parts[0] != "failed" && parts[0] != "renamed" {
		return
	}
	if t.panel != nil {
		t.panel.Item(line)
		return
	}
	if t.group != nil {
		t.group.Item(line)
		return
	}
	fmt.Fprintln(t.stdout, line)
}

func (t *treeOutput) made(rel string) {
	t.mu.Lock()
	if t.put != nil {
		t.put.Made = append(t.put.Made, rel)
	} else {
		t.get.Made = append(t.get.Made, rel)
	}
	t.dirs++
	t.mu.Unlock()
	if t.events != nil {
		t.events.DirMade(rel)
	}
	t.item("made", rel+"/")
}

// renamed says what the local name dropped. rel is the remote relative path, with a slash for a directory.
func (t *treeOutput) renamed(rel string, change nameChange, localPath ...string) {
	t.mu.Lock()
	if t.put != nil {
		t.put.Renamed = append(t.put.Renamed, rel)
	}
	t.mu.Unlock()
	if t.events != nil {
		final := strings.TrimSuffix(rel, "/")
		local := final
		if len(localPath) > 0 {
			local = filepath.Base(localPath[0])
		}
		original := local
		parent := path.Dir(final)
		if parent != "." {
			original = path.Join(parent, original)
		}
		t.events.Renamed(original, final)
	}
	t.item("renamed", rel, change.reason())
}

func (t *treeOutput) sent(rel, id string, size int64) {
	t.mu.Lock()
	t.put.Sent = append(t.put.Sent, treeItem{Rel: rel, ID: id})
	t.moved += size
	t.mu.Unlock()
	t.item("sent", rel, id)
}

func (t *treeOutput) got(rel string, item treeItem) {
	t.mu.Lock()
	item.Rel = rel
	t.get.Got = append(t.get.Got, item)
	t.moved += item.Size
	t.mu.Unlock()
	t.item("got", rel, strconv.FormatInt(item.Size, 10))
}

// notStarted records a file the run left unsent after the server kept refusing to start uploads. It prints nothing: the
// summary says how many there were.
func (t *treeOutput) notStarted(rel string) {
	t.mu.Lock()
	if t.put != nil {
		t.put.NotStarted = append(t.put.NotStarted, rel)
	}
	t.mu.Unlock()
}

func (t *treeOutput) skipped(rel, reason string) {
	t.recordSkip(treeItem{Rel: rel, Reason: reason})
}

func (t *treeOutput) recordSkip(item treeItem) {
	t.mu.Lock()
	if t.put != nil {
		t.put.Skipped = append(t.put.Skipped, item)
	} else {
		t.get.Skipped = append(t.get.Skipped, item)
	}
	t.mu.Unlock()
	if t.events != nil {
		t.events.Skipped(item.Rel, item.Reason)
	}
	t.exclude(item.Rel)
	t.item("skipped", item.Rel, item.Reason)
}

func (t *treeOutput) failed(rel string, err error) {
	code, _, msg := exitcode.Of(err)
	item := treeItem{Rel: rel, Message: msg, code: code}
	t.mu.Lock()
	if t.put != nil {
		t.put.Failed = append(t.put.Failed, item)
	} else {
		t.get.Failed = append(t.get.Failed, item)
	}
	t.mu.Unlock()
	if t.events != nil {
		t.events.Failed(rel, err)
	}
	t.exclude(rel)
	t.item("failed", rel, msg)
}

func (t *treeOutput) failedName(rel string, err error) {
	t.mu.Lock()
	t.refusedNames++
	t.mu.Unlock()
	t.failed(rel, err)
}

func (t *treeOutput) setFileSizes(files []treeFile) {
	t.sizes = make(map[string]int64, len(files))
	for _, f := range files {
		t.sizes[f.rel] = f.size
	}
}

func (t *treeOutput) exclude(rel string) {
	n := t.sizes[rel]
	if t.panel != nil {
		t.panel.Exclude(rel, n)
	}
	if t.group != nil {
		t.group.Exclude(rel, n)
	}
}

func (t *treeOutput) finish(send bool) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.panel != nil {
		t.panel.Finish()
		t.panel = nil
	}
	if t.group != nil {
		t.group.Finish()
		t.group = nil
	}
	sent, got, skipped, failed := t.countsLocked()
	if !t.g.JSON {
		t.summaryLocked(send)
	}
	if t.g.JSON {
		var doc any
		if send {
			t.put.ExpiredParts = expiredParts
			doc = t.put
		} else {
			t.get.ExpiredParts = expiredParts
			doc = t.get
		}
		if err := output.JSON(t.stdout, doc); err != nil {
			return output.Fail(t.stderr, t.g.JSON, err)
		}
	}
	switch {
	case failed == 0:
		return exitcode.OK
	case !send && got == 0 && t.refusedNames == failed:
		return commonCodeLocked(t.failedLocked())
	case sent+got+skipped+t.dirs == 0:
		return commonCodeLocked(t.failedLocked())
	default:
		return exitcode.Partial
	}
}

// interrupt clears the progress line, prints the summary so far, and is followed by the command's stopped line.
func (t *treeOutput) interrupt(send bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.panel != nil {
		t.panel.Stop()
		t.panel = nil
	}
	if t.group != nil {
		t.group.Stop()
		t.group = nil
	}
	if !t.g.JSON {
		t.summaryLocked(send)
	}
}

func (t *treeOutput) countsLocked() (sent, got, skipped, failed int) {
	if t.put != nil {
		return len(t.put.Sent), 0, len(t.put.Skipped), len(t.put.Failed)
	}
	return 0, len(t.get.Got), len(t.get.Skipped), len(t.get.Failed)
}

func (t *treeOutput) notStartedLocked() int {
	if t.put != nil {
		return len(t.put.NotStarted)
	}
	return 0
}

func (t *treeOutput) failedLocked() []treeItem {
	if t.put != nil {
		return t.put.Failed
	}
	return t.get.Failed
}

func (t *treeOutput) summaryLocked(send bool) {
	sent, got, skipped, failed := t.countsLocked()
	done := sent + got
	action := "sent"
	if !send {
		action = "got"
	}
	seconds := int64(treeNow().Sub(t.start) / time.Second)
	total := done + skipped + failed
	extra := ""
	if n := t.notStartedLocked(); n > 0 {
		total += n
		extra = fmt.Sprintf(", %s not started", comma(n))
	}
	limitText := ""
	if send && t.bwlimit > 0 && !t.quiet {
		limitText = ", limit " + progress.FormatRate(float64(t.bwlimit))
	}
	fmt.Fprintf(t.stderr, "%s files: %s %s, %s skipped, %s failed%s (%s in %s%s)\n", comma(total),
		comma(done), action, comma(skipped), comma(failed), extra, progress.FormatBytes(t.moved),
		progress.FormatClock(seconds), limitText)
	for _, item := range t.failedLocked() {
		fmt.Fprintf(t.stderr, "failed: %s: %s\n", progress.Sanitize(item.Rel), progress.Sanitize(item.Message))
	}
}

// commonCodeLocked returns the exit code every failed item shares, or Failed when they differ.
func commonCodeLocked(items []treeItem) int {
	if len(items) == 0 || items[0].code == 0 {
		return exitcode.Failed
	}
	code := items[0].code
	for _, item := range items[1:] {
		if item.code != code {
			return exitcode.Failed
		}
	}
	return code
}

func comma(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	b.WriteString(s[:first])
	for i := first; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// treeFlags are put -r and get -r's own choices.
type treeFlags struct {
	recursive bool
	jobs      int
	checksum  bool
	verbose   bool
}

func (f *treeFlags) register(set flagSet) {
	set.BoolVar(&f.recursive, "r", false, "send or fetch a whole directory, with every file under it")
	set.IntVar(&f.jobs, "j", 3, "the number of files to send or fetch at once, from 1 to 8")
	set.BoolVar(&f.checksum, "checksum", false, "hash files of the same size to tell the same content from another")
	set.BoolVar(&f.verbose, "verbose", false, "show every file in a directory transfer")
	set.BoolVar(&f.verbose, "v", false, "show every file in a directory transfer")
}

func (f *treeFlags) validate() error {
	if f.jobs < 1 || f.jobs > 8 {
		return exitcode.Usagef("--jobs takes a number from 1 to 8")
	}
	return nil
}

type flagSet interface {
	BoolVar(p *bool, name string, value bool, usage string)
	IntVar(p *int, name string, value int, usage string)
}

// PutTree sends every file under a local directory, making its directories on the server first, and skips files whose
// destination is already the same. It is called by Put after its flags are read.
var treeConnect = connect

func PutTree(ctx context.Context, g conn.Global, tf transferFlags, folder, topName, dest string, parents, replace, rename,
	checksum bool, jobs int, piece int64, explicit bool, localArg string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return fail(stderr, g, stoppedUpload(""))
	}
	job := UploadJob{Local: localArg, Folder: folder, TopName: topName, Dest: dest, Parents: parents,
		Replace: replace, Rename: rename, Checksum: checksum, Jobs: jobs, Explicit: explicit,
		Transfer: TransferOptions{Piece: piece, Stall: tf.stall, Limiter: tf.limiter, Limit: tf.limit}}
	var out *treeOutput
	defer func() {
		if v := recover(); v != nil {
			if out != nil {
				out.interrupt(true)
			}
			panic(v)
		}
	}()
	var c *conn.Conn
	dial := func() (*conn.Conn, error) {
		var err error
		c, err = treeConnect(g, stderr)
		return c, err
	}
	_, code, err := runUpload(ctx, dial, job, func(files int, bytes int64, plan treeOutputPlan) *treeOutput {
		remote := plan.Remote
		if treePanelEnabled(stderr, g, tf) {
			if name := folderDisplayName(ctx, c, plan.FolderID); name != "" {
				remote = path.Join(name, dest, path.Base(plan.Remote))
			}
		}
		out = newTreeOutput(stdout, stderr, g, tf, files, bytes, true, plan.Local+"/ -> "+remote)
		return out
	})
	if err != nil {
		return fail(stderr, g, err)
	}
	return code
}

func folderDisplayName(ctx context.Context, c *conn.Conn, fid string) string {
	items, _, err := listPages(c, request{method: http.MethodGet, path: "/api/v1/folders"}, true)
	if err != nil {
		return ""
	}
	for _, raw := range items {
		var f folderView
		if json.Unmarshal(raw, &f) == nil && f.ID == fid {
			return progress.Sanitize(f.Name)
		}
	}
	return ""
}

type localTree struct {
	top   string
	name  string
	dirs  []treeFile
	files []treeFile
	bytes int64
}

func scanLocal(top, name string, change nameChange) (localTree, error) {
	t := localTree{top: top, name: name}
	if err := walkLocal(&t, name, top, change); err != nil {
		return t, err
	}
	return t, nil
}

// joinRel joins a remote relative path and a name. Unlike path.Join it never cleans the name, so a name that is
// refused keeps its own text in the report.
func joinRel(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

func walkLocal(t *localTree, rel, dir string, change nameChange) error {
	t.dirs = append(t.dirs, treeFile{rel: rel, local: dir, kind: "dir", change: change})
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("cannot read the local directory %s: %w", dir, err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		original := e.Name()
		name := original
		key := ""
		var itemChange nameChange
		var invalid error
		if next, ch := uploadName(original); ch != 0 {
			clean, cleanKey, err := uploadTargetName(next)
			if err != nil {
				invalid = exitcode.Usagef("cannot send: %s", err)
			} else {
				name, key, itemChange = clean, cleanKey, ch
			}
		} else {
			key = remoteNameKey(original)
		}
		r := joinRel(rel, name)
		var itemErr = invalid
		if invalid == nil {
			if seen[key] {
				itemErr = exitcode.Conflictf("another local item in this directory has the same name once invisible " +
					"characters are removed")
			} else {
				seen[key] = true
			}
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", p, err)
		}
		switch {
		case itemErr != nil:
			kind := "other"
			switch {
			case fi.IsDir():
				kind = "dir"
			case fi.Mode()&os.ModeSymlink != 0:
				kind = "link"
			case fi.Mode().IsRegular():
				kind = "file"
			}
			t.files = append(t.files, treeFile{rel: r, local: p, size: fi.Size(), kind: kind, change: itemChange,
				err: itemErr})
		case fi.IsDir():
			if err := walkLocal(t, r, p, itemChange); err != nil {
				return err
			}
		case fi.Mode()&os.ModeSymlink != 0:
			t.files = append(t.files, treeFile{rel: r, local: p, size: fi.Size(), kind: "link", change: itemChange})
		case fi.Mode().IsRegular():
			t.files = append(t.files, treeFile{rel: r, local: p, size: fi.Size(), mod: fi.ModTime(), kind: "file",
				change: itemChange})
			t.bytes += fi.Size()
		default:
			t.files = append(t.files, treeFile{rel: r, local: p, size: fi.Size(), kind: "other", change: itemChange})
		}
	}
	return nil
}

func putTree(ctx context.Context, c *conn.Conn, fid, dest string, tree localTree, parents, replace, rename,
	checksum bool, jobs int, piece int64, explicit bool, stall time.Duration, limiter *rate.Limiter, bwlimit int64,
	out *treeOutput, stderr io.Writer) int {
	existing := map[string]map[string]nodeView{}
	for _, d := range tree.dirs {
		if ctx.Err() != nil {
			break
		}
		if d.change != 0 {
			out.renamed(d.rel+"/", d.change, d.local)
		}
		if d.err != nil {
			out.failed(d.rel, d.err)
			continue
		}
		target := remoteJoin(dest, d.rel)
		made, err := mkdirRemote(ctx, c, fid, target, true)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			out.failed(d.rel, err)
			continue
		}
		if made {
			out.made(d.rel)
		}
		items, err := childrenAt(ctx, c, fid, target)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			out.failed(d.rel, err)
			continue
		}
		m := map[string]nodeView{}
		for _, v := range items {
			if _, key, err := names.Clean(v.Name); err == nil {
				m[key] = v
			}
		}
		existing[target] = m
	}
	known := knownUploads()
	onConflict := "fail"
	switch {
	case replace:
		onConflict = "replace"
	case rename:
		onConflict = "rename"
	}
	var interrupted atomic.Bool
	var limitTripped atomic.Bool
	var limitReason atomic.Int32
	jobCh := make(chan treeFile)
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobCh {
				if ctx.Err() != nil {
					interrupted.Store(true)
					continue
				}
				rel := f.rel
				if limitTripped.Load() {
					out.notStarted(rel)
					continue
				}
				if f.change != 0 {
					out.renamed(rel, f.change, f.local)
				}
				if f.err != nil {
					out.failed(rel, f.err)
					continue
				}
				if f.kind == "link" {
					out.skipped(rel, "symbolic link, not followed")
					continue
				}
				if f.kind != "file" {
					out.skipped(rel, "not a regular file")
					continue
				}
				dir := dest
				if parent := path.Dir(rel); parent != "." {
					dir = remoteJoin(dest, parent)
				}
				m := existing[dir]
				_, key, _ := names.Clean(path.Base(rel))
				if v, found := m[key]; found {
					if v.Kind == "dir" {
						out.failed(rel, exitcode.Conflictf("%s is a directory on the server; a directory is there", rel))
						continue
					}
					reason, skip, err := comparePut(f, v, checksum)
					if err != nil {
						out.failed(rel, err)
						continue
					}
					if skip {
						out.skipped(rel, reason)
						continue
					}
					if !replace && !rename {
						out.failed(rel, exitcode.Conflictf("%s exists with other contents; use --replace or --rename",
							rel))
						continue
					}
				}
				rec := uploadRecord{Local: f.local, Size: f.size, LocalModified: f.mod, Name: path.Base(rel),
					OnConflict: onConflict, Folder: fid, Server: c.Client.BaseURL(), Profile: c.Profile}
				if dir != "/" {
					rec.Path = dir
				}
				req := sendRequest{rec: rec, piece: piece, explicit: explicit, parents: true, stall: stall,
					stderr: stderr, tree: true, limiter: limiter, bwlimit: bwlimit, jobs: jobs}
				if old, commit, ok := resumable(known, rec); ok {
					req.rec, req.resume, req.onConflict = old, true, commit
				}
				var sink progress.Sink = progress.Off
				if out.panel != nil {
					sink = out.panel.Start(rel, f.size)
				} else if out.group != nil {
					sink = out.group.Start(rel, f.size)
				} else {
					sink = treeNoteSink{Sink: progress.Off, note: func(text string) {
						if !out.g.JSON {
							fmt.Fprintf(out.stderr, "selfcloud: %s\n", progress.Sanitize(text))
						}
					}}
				}
				if out.events != nil {
					ev := out.events.FileStarted(rel, f.size)
					if ev == nil {
						ev = nullFileEvents{}
					}
					sink = &treeEventSink{Sink: sink, events: ev}
				}
				req.stderr = progressNoticeWriter{sink: sink, fallback: out.stderr}
				res, err := sendFile(ctx, c, req, sink)
				if err != nil {
					if ctx.Err() != nil {
						interrupted.Store(true)
						continue
					}
					var ule *uploadLimitError
					if errors.As(err, &ule) {
						if limitTripped.CompareAndSwap(false, true) {
							limitReason.Store(int32(ule.reason))
						}
						out.failed(rel, ule.err)
						continue
					}
					out.failed(rel, err)
					continue
				}
				id := res.nodeID
				if id == "" && res.doc != nil {
					if v, err := decodeNode(res.doc); err == nil {
						id = v.ID
					}
				}
				out.sent(rel, id, f.size)
			}
		}()
	}
	for _, f := range tree.files {
		jobCh <- f
	}
	close(jobCh)
	wg.Wait()
	if interrupted.Load() || ctx.Err() != nil {
		out.interrupt(true)
		return fail(stderr, out.g, stoppedUpload(""))
	}
	code := out.finish(true)
	if limitTripped.Load() {
		code = exitcode.Partial
		if !out.g.JSON {
			fmt.Fprintf(stderr, "selfcloud: %s\n", uploadLimitText(uploadLimitReason(limitReason.Load())))
		}
	}
	return code
}

type treeNoteSink struct {
	progress.Sink
	note func(string)
}

func (s treeNoteSink) Note(text string) { s.note(text) }

type progressNoticeWriter struct {
	sink     progress.Sink
	fallback io.Writer
}

func (w progressNoticeWriter) Write(b []byte) (int, error) {
	if n, ok := w.sink.(progress.Noter); ok {
		n.Note(strings.TrimSpace(string(b)))
		return len(b), nil
	}
	return w.fallback.Write(b)
}

func mkdirRemote(ctx context.Context, c *conn.Conn, fid, p string, parents bool) (bool, error) {
	req, err := jsonRequest("POST", folderRoute(fid, "/directories"), map[string]any{"path": p, "parents": parents})
	if err != nil {
		return false, err
	}
	resp, err := c.Client.Do(ctx, clientRequest(req))
	if err != nil {
		return false, err
	}
	return resp.Status == http.StatusCreated, nil
}

func ensureRemoteDir(ctx context.Context, c *conn.Conn, fid, p string, parents bool) error {
	if p == "/" {
		return nil
	}
	id, err := findByPath(c, fid, p)
	if err != nil {
		_, name, _ := exitcode.Of(err)
		if name == "not_found" {
			if parents {
				_, err := mkdirRemote(ctx, c, fid, p, true)
				return err
			}
			return exitcode.Usagef("the destination %s does not exist; pass --parents to make it", p)
		}
		return err
	}
	v, err := statOf(ctx, c.Client, id)
	if err != nil {
		return err
	}
	if v.Kind != "dir" {
		return exitcode.Usagef("the destination %s is not a directory", p)
	}
	return nil
}

func childrenAt(ctx context.Context, c *conn.Conn, fid, p string) ([]nodeView, error) {
	items, _, err := listPages(c, request{method: http.MethodGet, path: folderRoute(fid, "/children"),
		query: url.Values{"path": {p}}}, true)
	if err != nil {
		return nil, err
	}
	out := make([]nodeView, 0, len(items))
	for _, raw := range items {
		v, err := decodeNode(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func comparePut(f treeFile, v nodeView, checksum bool) (string, bool, error) {
	if v.Kind == "dir" || v.Kind != "file" || v.Size != f.size {
		return "", false, nil
	}
	if f.size > hashSkipLimit && !checksum {
		return "same size", true, nil
	}
	sum, err := hashLocal(f.local)
	if err != nil {
		return "", false, fmt.Errorf("cannot hash %s: %w", f.local, err)
	}
	if v.SHA256 != "" && strings.EqualFold(sum, v.SHA256) {
		return "same content", true, nil
	}
	if v.SHA256 == "" {
		return "same size", true, nil
	}
	return "", false, nil
}

func remoteJoin(dir, rel string) string {
	if rel == "" || rel == "." {
		return dir
	}
	if dir == "/" {
		return "/" + strings.TrimPrefix(rel, "/")
	}
	return dir + "/" + strings.TrimPrefix(rel, "/")
}

// knownUploads maps the uploads this client began by uploadKey, so a file sent again to the same place goes on.
func knownUploads() map[string]uploadRecord {
	recs, _, _ := listUploadRecords()
	known := map[string]uploadRecord{}
	for _, rec := range recs {
		known[uploadKey(rec)] = rec
	}
	return known
}

// resumable returns the upload this client began for rec's file and place, when a run with rec's conflict choice goes
// on with it, and the choice to commit it with. One whose bytes are all on the server waits for a name, and is
// committed with this run's choice. One part sent goes on only when it began with the same choice, which the server
// holds from its start and which is not given again; one begun with another choice is left, and a new upload begins.
func resumable(known map[string]uploadRecord, rec uploadRecord) (old uploadRecord, commit string, ok bool) {
	old, ok = known[uploadKey(rec)]
	switch {
	case !ok:
		return uploadRecord{}, "", false
	case old.Sent >= old.Size:
		if rec.OnConflict != "fail" {
			commit = rec.OnConflict
		}
		old.OnConflict = rec.OnConflict
		return old, commit, true
	case old.OnConflict == rec.OnConflict:
		return old, "", true
	}
	return uploadRecord{}, "", false
}

func uploadKey(r uploadRecord) string {
	return strings.Join([]string{r.Server, r.Profile, r.Folder, r.Path, r.Parent, r.Name, r.Local,
		strconv.FormatInt(r.Size, 10), r.LocalModified.UTC().Format(time.RFC3339Nano)}, "\x00")
}

// GetTree fetches a whole directory from the server into a local directory.
func GetTree(ctx context.Context, g conn.Global, tf transferFlags, folder string, overwrite, checksum bool, jobs int,
	piece int64, source, dest string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return fail(stderr, g, stoppedDownload())
	}
	job := DownloadJob{Folder: folder, Source: source, Dest: dest, Overwrite: overwrite, Checksum: checksum, Jobs: jobs,
		Transfer: TransferOptions{Piece: piece, Stall: tf.stall}}
	var out *treeOutput
	defer func() {
		if v := recover(); v != nil {
			if out != nil {
				out.interrupt(false)
			}
			panic(v)
		}
	}()
	_, code, err := runDownload(ctx, func() (*conn.Conn, error) { return treeConnect(g, stderr) }, job, func(files int, bytes int64, plan treeOutputPlan) *treeOutput {
		out = newTreeOutput(stdout, stderr, g, tf, files, bytes, false, plan.Header)
		return out
	})
	if err != nil {
		return fail(stderr, g, err)
	}
	return code
}

func downloadTree(ctx context.Context, c *conn.Conn, root *os.Root, local string, tr remoteTree, overwrite, checksum bool, jobs int, transfer TransferOptions, out *treeOutput, stderr io.Writer) int {
	top := tr.top
	topMade := false
	for _, d := range tr.dirs {
		if ctx.Err() != nil {
			break
		}
		made, err := makeLocalDir(root, d.rel)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			out.failed(d.rel, err)
			continue
		}
		if d.rel == top {
			topMade = made
			continue
		}
		if made {
			out.made(d.rel)
		}
	}
	if topMade {
		out.made(top)
	}
	var interrupted atomic.Bool
	jobCh := make(chan treeFile)
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobCh {
				if ctx.Err() != nil {
					interrupted.Store(true)
					continue
				}
				if f.kind == "link" {
					out.skipped(f.rel, "shortcut, not followed")
					continue
				}
				if f.nameErr != nil {
					err := f.nameErr
					if f.folder {
						err = fmt.Errorf("a folder, not fetched with what it holds: %w", err)
					}
					out.failedName(f.rel, err)
					continue
				}
				if f.kind != "file" {
					out.skipped(f.rel, "not a regular file")
					continue
				}
				rel := f.rel
				dir := path.Dir(rel)
				name := path.Base(rel)
				if dir == "." {
					dir = ""
				}
				sub, err := openBelow(root, dir)
				if err != nil {
					out.failed(rel, err)
					continue
				}
				lname, err := localName(name)
				if err != nil {
					sub.Close()
					out.failed(rel, err)
					continue
				}
				fi, lerr := sub.Lstat(lname)
				exists := lerr == nil
				if exists && !fi.Mode().IsRegular() {
					sub.Close()
					if fi.Mode()&os.ModeSymlink != 0 {
						out.failed(rel, exitcode.Usagef("%s is a symbolic link at the destination, so it is not followed; "+
							"move it away", rel))
					} else {
						out.failed(rel, exitcode.Usagef("%s is at the destination and is not a regular file", rel))
					}
					continue
				}
				if exists {
					skip, err := compareGet(f, lname, sub, checksum)
					if err != nil {
						sub.Close()
						out.failed(rel, err)
						continue
					}
					if skip != nil {
						sub.Close()
						out.recordSkip(*skip)
						continue
					}
					if !overwrite {
						sub.Close()
						out.failed(rel, exitcode.Usagef("%s exists with other contents; use --overwrite", rel))
						continue
					}
				}
				nv, ver, err := fileVersion(ctx, signedIn{c.Client}, f.local)
				if err != nil {
					sub.Close()
					out.failed(rel, err)
					continue
				}
				dst := localDest{root: sub, dir: filepath.Join(local, filepath.FromSlash(dir)), name: lname}
				var sink progress.Sink = progress.Off
				if out.panel != nil {
					sink = out.panel.Start(rel, ver.size)
				} else if out.group != nil {
					sink = out.group.Start(rel, ver.size)
				}
				if out.events != nil {
					ev := out.events.FileStarted(rel, ver.size)
					if ev == nil {
						ev = nullFileEvents{}
					}
					sink = &treeEventSink{Sink: sink, events: ev}
				}
				notices := progressNoticeWriter{sink: sink, fallback: stderr}
				got, err := fetchFile(ctx, c, fetchRequest{nodeID: f.local, v: nv, ver: ver, dst: dst,
					opts: dlOptions{piece: transfer.Piece, stall: transfer.Stall, overwrite: overwrite}, verb: "get", stderr: notices}, sink)
				sub.Close()
				if err != nil {
					if ctx.Err() != nil {
						interrupted.Store(true)
						continue
					}
					out.failed(rel, err)
					continue
				}
				out.got(rel, treeItem{Size: got.Size, SHA256: got.SHA256, Checked: got.Checked})
			}
		}()
	}
	for _, f := range tr.files {
		jobCh <- f
	}
	close(jobCh)
	wg.Wait()
	if interrupted.Load() || ctx.Err() != nil {
		out.interrupt(false)
		return fail(stderr, out.g, stoppedDownload())
	}
	return out.finish(false)
}

func makeLocalDir(root *os.Root, rel string) (bool, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := root.Lstat(p)
		switch {
		case err == nil && fi.IsDir():
			continue
		case err == nil:
			return false, exitcode.Usagef("%s is at the destination and is not a directory", p)
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		}
		if err := root.Mkdir(p, 0o755); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func openBelow(root *os.Root, rel string) (*os.Root, error) {
	if rel == "" || rel == "." {
		return root.OpenRoot(".")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := root.Lstat(p)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, exitcode.Usagef("%s is a symbolic link at the destination, so it is not followed", p)
		}
		if !fi.IsDir() {
			return nil, exitcode.Usagef("%s is at the destination and is not a directory", p)
		}
	}
	return root.OpenRoot(filepath.FromSlash(rel))
}

type remoteTree struct {
	top   string
	dirs  []treeFile
	files []treeFile
	bytes int64
}

func scanRemote(ctx context.Context, c *conn.Conn, nodeID, top string) (remoteTree, error) {
	t := remoteTree{top: top}
	if err := walkRemote(ctx, c, &t, top, nodeID); err != nil {
		return t, err
	}
	return t, nil
}

func walkRemote(ctx context.Context, c *conn.Conn, t *remoteTree, rel, nodeID string) error {
	t.dirs = append(t.dirs, treeFile{rel: rel, local: nodeID, kind: "dir"})
	items, _, err := listPages(c, request{method: http.MethodGet, path: nodeRoute(nodeID, "/children")}, true)
	if err != nil {
		return err
	}
	nodes := make([]nodeView, 0, len(items))
	for _, raw := range items {
		v, err := decodeNode(raw)
		if err != nil {
			return err
		}
		nodes = append(nodes, v)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	for _, v := range nodes {
		name, err := serverName(v.Name)
		if err != nil {
			t.files = append(t.files, treeFile{rel: path.Join(rel, v.Name), local: v.ID, kind: "other",
				size: v.Size, nameErr: err, folder: v.Kind == "dir"})
			continue
		}
		r := path.Join(rel, name)
		switch v.Kind {
		case "dir":
			if err := walkRemote(ctx, c, t, r, v.ID); err != nil {
				return err
			}
		case "file":
			t.files = append(t.files, treeFile{rel: r, local: v.ID, size: v.Size, sha: v.SHA256, kind: "file"})
			t.bytes += v.Size
		case "shortcut":
			t.files = append(t.files, treeFile{rel: r, local: v.ID, kind: "link"})
		default:
			t.files = append(t.files, treeFile{rel: r, local: v.ID, kind: "other"})
		}
	}
	return nil
}

// compareGet returns a skip record when the existing file can be left in place.
func compareGet(f treeFile, name string, root *os.Root, checksum bool) (*treeItem, error) {
	fi, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if fi.Size() != f.size {
		return nil, nil
	}
	if f.size > hashSkipLimit && !checksum {
		return &treeItem{Rel: f.rel, Reason: "same size"}, nil
	}
	lf, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	sum, err := hashReader(lf)
	lf.Close()
	if err != nil {
		return nil, err
	}
	if f.sha != "" && strings.EqualFold(sum, f.sha) {
		return &treeItem{Rel: f.rel, Reason: "same content", verifiedEqual: true}, nil
	}
	if f.sha == "" {
		return &treeItem{Rel: f.rel, Reason: "same size"}, nil
	}
	return nil, nil
}

func clientRequest(r request) client.Request {
	return client.Request{Method: r.method, Path: r.path, EscapedPath: r.escapedPath, Query: r.query,
		Accept: "application/json", ContentType: r.contentType, Body: r.body}
}
