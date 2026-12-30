// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/id"
	"golang.org/x/time/rate"
)

const (
	tusVersion        = "1.0.0"
	uploadsRoute      = "/api/v1/uploads"
	pieceType         = "application/offset+octet-stream"
	nodeIDHeader      = "Selfcloud-Node-ID"
	uploadStateHeader = "Selfcloud-Upload-State"
	awaitingCommit    = "awaiting_commit"
	completedState    = "completed"
	// completedHeader opts a HEAD into the completed answer: a finished upload's row is gone, and without the header
	// the server answers 404 as it always did (decision 288).
	completedHeader = "Selfcloud-Upload-Completed"
	infoRoute       = "/api/v1/info"
)

// uploadRoute is the route of one upload, with a suffix such as "/commit".
func uploadRoute(uplID, suffix string) string { return uploadsRoute + "/" + uplID + suffix }

// tusHeader is the header every tus request carries.
func tusHeader() http.Header { return http.Header{"Tus-Resumable": {tusVersion}} }

// errAwaiting is an upload whose bytes are all on the server and that waits for a name.
var errAwaiting = errors.New("the upload waits for a name")

// errGoneAfterLastPiece is a resync that finds no upload after the last piece may have completed it:
// the server answered that piece, but its answer did not reach the client, and the server dropped the
// upload's row as the file was made. The file itself is looked for before the upload is called lost.
var errGoneAfterLastPiece = errors.New("the upload is gone after its last piece")

// madeUnaskedError is a lookup of the file an upload may have made that failed on an error that may pass, after all
// its tries: the server could not be asked, so the file may well be there.
type madeUnaskedError struct{ cause error }

func (e *madeUnaskedError) Error() string {
	return "the server could not be asked whether the last piece made the file: " + e.cause.Error()
}
func (e *madeUnaskedError) Unwrap() error { return e.cause }

// Put is `selfcloud put LOCAL [DIR]` and `selfcloud put --resume ID`: a resumable upload by tus (decision 142).
func Put(args []string, stdout, stderr io.Writer) int {
	set := conn.NewFlagSet("put")
	var g conn.Global
	g.Register(set)
	var tf transferFlags
	tf.register(set)
	tf.registerUpload(set)
	var tflags treeFlags
	tflags.register(set)
	var folder, name, resume string
	var parents, replace, rename bool
	set.StringVar(&folder, "folder", "", "the `id` (fld_...) of the folder a path is walked from")
	set.StringVar(&name, "name", "", "the file's name on the server (default: the local file's name)")
	set.BoolVar(&parents, "parents", false, "make the missing directories on the path")
	set.BoolVar(&replace, "replace", false, "replace a file of the same name; its old contents are kept as a version")
	set.BoolVar(&rename, "rename", false, "take a free name when the name is in use")
	set.StringVar(&resume, "resume", "", "go on with the upload `id` (upl_...) that this client began")
	pos, code, ok := parse(set, &g, args, stdout, stderr)
	if !ok {
		return code
	}
	if err := tf.uploadLimit(set); err != nil {
		return fail(stderr, g, err)
	}
	pruneTransferState(stderr)
	tf.verbose = tflags.verbose
	if replace && rename {
		return fail(stderr, g, exitcode.Usagef("--replace and --rename cannot be used together"))
	}
	if err := tflags.validate(); err != nil {
		return fail(stderr, g, err)
	}
	if tflags.recursive && resume != "" {
		return fail(stderr, g, exitcode.Usagef("-r sends a whole directory; --resume goes on with one file"))
	}
	if tflags.checksum && !tflags.recursive {
		return fail(stderr, g, exitcode.Usagef("--checksum goes with -r"))
	}
	onConflict := ""
	switch {
	case replace:
		onConflict = "replace"
	case rename:
		onConflict = "rename"
	}
	piece, explicit, err := tf.pieceSize()
	if err != nil {
		return fail(stderr, g, err)
	}
	if name != "" {
		if err := checkName(name); err != nil {
			return fail(stderr, g, err)
		}
	}
	ctx, cancel := transferContext()
	defer cancel()
	if ctx.Err() != nil {
		return fail(stderr, g, stoppedUpload(""))
	}
	if tflags.recursive {
		if len(pos) < 1 || len(pos) > 2 {
			return fail(stderr, g, exitcode.Usagef("put -r takes a local directory, and a directory to put it in"))
		}
		dest := ""
		if len(pos) == 2 {
			if !strings.HasPrefix(pos[1], "/") {
				return fail(stderr, g, exitcode.Usagef("put -r's destination is a path in --folder"))
			}
			p, err := remotePath(pos[1])
			if err != nil {
				return fail(stderr, g, err)
			}
			if p != "/" {
				dest = p
			}
		}
		return PutTree(ctx, g, tf, folder, name, dest, parents, replace, rename, tflags.checksum, tflags.jobs,
			piece, explicit, pos[0], stdout, stderr)
	}
	if resume != "" {
		if len(pos) != 0 || folder != "" || parents {
			return fail(stderr, g, exitcode.Usagef("--resume goes on with the upload as it was begun: it takes no file, "+
				"--folder or --parents"))
		}
		if !id.Valid("upl", resume) {
			return fail(stderr, g, exitcode.Usagef("an upload is named by its upl_ id; selfcloud upload ls lists them"))
		}
		return putResume(ctx, g, tf, resume, name, onConflict, piece, explicit, stdout, stderr)
	}

	if len(pos) < 1 || len(pos) > 2 {
		return fail(stderr, g, exitcode.Usagef("put takes a local file, and a directory: a path in --folder, or a "+
			"directory's node id"))
	}
	local, err := filepath.Abs(pos[0])
	if err != nil {
		return fail(stderr, g, exitcode.Usagef("the local file's path cannot be made absolute"))
	}
	fi, err := os.Stat(local) // Like cp, follow a named link. mput and put -r skip links they find.
	switch {
	case err != nil:
		return fail(stderr, g, exitcode.Usagef("cannot read the local file %s", local))
	case fi.IsDir():
		return fail(stderr, g, exitcode.Usagef("put sends one file, and %s is a directory", local))
	case !fi.Mode().IsRegular():
		return fail(stderr, g, exitcode.Usagef("put sends a regular file, and %s is not one", local))
	}
	if name == "" {
		var change nameChange
		if name, change, err = sendName(local); err != nil {
			return fail(stderr, g, err)
		}
		if change != 0 {
			fmt.Fprintf(stderr, "selfcloud: %s; sending it as %s\n", change.reason(), progress.Sanitize(name))
		}
	}
	if onConflict == "" {
		onConflict = "fail"
	}
	rec := uploadRecord{Local: local, Size: fi.Size(), LocalModified: fi.ModTime(), Name: name, OnConflict: onConflict}
	parentID := ""
	remote := ""
	if len(pos) == 2 && !strings.HasPrefix(pos[1], "/") {
		if parentID, err = nodeArg(pos[1]); err != nil {
			return fail(stderr, g, err)
		}
		if parents {
			return fail(stderr, g, exitcode.Usagef("--parents goes with a path; a node id names a directory that exists"))
		}
		if folder != "" {
			if _, err := folderArg(folder); err != nil {
				return fail(stderr, g, err)
			}
		}
	} else {
		if len(pos) == 2 {
			p, err := remotePath(pos[1])
			if err != nil {
				return fail(stderr, g, err)
			}
			if p != "/" {
				remote = p
			}
		}
	}

	c, err := connect(g, stderr)
	if err != nil {
		return fail(stderr, g, err)
	}
	if parentID == "" {
		fid, err := resolveFolder(ctx, c, folder)
		if err != nil {
			return fail(stderr, g, err)
		}
		rec.Folder, rec.Path = fid, remote
	}
	if parentID != "" {
		v, err := statOf(ctx, c.Client, parentID)
		if err != nil {
			return fail(stderr, g, err)
		}
		if v.Kind != "dir" {
			return fail(stderr, g, exitcode.Usagef("the destination is not a directory"))
		}
		if folder != "" && v.FolderID != folder {
			return fail(stderr, g, exitcode.Usagef("the directory is not in the folder --folder names"))
		}
		rec.Folder, rec.Parent = v.FolderID, parentID
	}
	sink := newProgress(stderr, g, tf, rec.Name, rec.Size)
	res, err := sendFile(ctx, c, sendRequest{rec: rec, piece: piece, explicit: explicit, parents: parents,
		stall: tf.stall, stderr: stderr, limiter: tf.limiter, bwlimit: tf.limit, jobs: 1}, sink)
	if err != nil {
		if ctx.Err() != nil {
			err = stoppedUpload(res.uplID)
		}
		return fail(stderr, g, err)
	}
	return printSend(stdout, stderr, g, res)
}

// sendName is the name a local file is sent under when the person gives none: its own name, less what the server would
// refuse (uploadName). change says what was taken from it.
func sendName(local string) (name string, change nameChange, err error) {
	name, change = uploadName(filepath.Base(local))
	if change != 0 {
		if name, _, err = uploadTargetName(name); err != nil {
			return "", change, exitcode.Usagef("cannot send: %s", err)
		}
	}
	if checkName(name) != nil {
		return "", change, exitcode.Usagef("the local file's name is not one the server takes; give one with --name")
	}
	return name, change, nil
}

// putResume goes on with an upload this client began: its record names the file, the server and the target. An upload
// whose bytes are all on the server and that waits for a name is committed, under --name, --rename or --replace when
// given.
func putResume(ctx context.Context, g conn.Global, tf transferFlags, uplID, name, onConflict string, piece int64,
	explicit bool, stdout, stderr io.Writer) int {
	rec, err := loadUploadRecord(uplID)
	if errors.Is(err, errNoRecord) {
		return fail(stderr, g, exitcode.NotFoundf("no upload %s is recorded here; selfcloud upload ls lists the ones "+
			"this client began", uplID))
	}
	if err != nil {
		return fail(stderr, g, err)
	}
	c, err := connect(g, stderr)
	if err != nil {
		return fail(stderr, g, err)
	}
	if c.Client.BaseURL() != rec.Server {
		return fail(stderr, g, exitcode.Usagef("the upload %s was begun on another server; resume it with that "+
			"server's address or profile", uplID))
	}
	fi, err := os.Stat(rec.Local)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != rec.Size || !fi.ModTime().Equal(rec.LocalModified) {
		return fail(stderr, g, exitcode.Usagef("the local file %s is not the one the upload began with (it is missing, "+
			"or its size or time changed); cancel the upload with selfcloud upload cancel %s and start again",
			rec.Local, uplID))
	}
	sink := newProgress(stderr, g, tf, rec.Name, rec.Size)
	res, err := sendFile(ctx, c, sendRequest{rec: rec, piece: piece, explicit: explicit, resume: true, name: name,
		onConflict: onConflict, stall: tf.stall, stderr: stderr, limiter: tf.limiter, bwlimit: tf.limit, jobs: 1}, sink)
	if err != nil {
		if ctx.Err() != nil {
			err = stoppedUpload(res.uplID)
		}
		return fail(stderr, g, err)
	}
	return printSend(stdout, stderr, g, res)
}

// limits are the server's upload limits, from its info document.
type limits struct {
	MaxFileSize  int64 `json:"max_file_size"`
	MaxChunkSize int64 `json:"max_chunk_size"`
}

// serverLimits reads the largest file and the largest piece the server takes (upload.max_file_size and
// upload.max_chunk_size), from GET /api/v1/info, the document info prints.
func serverLimits(ctx context.Context, cl *client.Client) (limits, error) {
	resp, err := cl.Do(ctx, client.Request{Method: http.MethodGet, Path: infoRoute, Accept: "application/json"})
	if err != nil {
		return limits{}, err
	}
	var doc struct {
		Limits limits `json:"limits"`
	}
	if json.Unmarshal(resp.Body, &doc) != nil || doc.Limits.MaxChunkSize <= 0 {
		return limits{}, errors.New("the server's info gives no piece limit (max_chunk_size)")
	}
	return doc.Limits, nil
}

// fitPiece keeps a piece within the server's limit. A size the person chose that is above it is refused; the default
// takes the limit.
func fitPiece(piece int64, explicit bool, limit int64) (int64, error) {
	if piece <= limit {
		return piece, nil
	}
	if explicit {
		return 0, exitcode.Usagef("the piece size is above this server's limit of %d bytes (upload.max_chunk_size); give "+
			"a smaller --piece-size", limit)
	}
	return limit, nil
}

// statOf reads one node.
func statOf(ctx context.Context, cl *client.Client, nodeID string) (nodeView, error) {
	resp, err := cl.Do(ctx, client.Request{Method: http.MethodGet, Path: nodeRoute(nodeID, ""), Accept: "application/json"})
	if err != nil {
		return nodeView{}, err
	}
	return decodeNode(resp.Body)
}

// uploader is one upload in progress.
type uploader struct {
	cl      *client.Client
	rec     uploadRecord
	file    *os.File
	piece   int64
	stall   time.Duration
	stderr  io.Writer
	sink    progress.Sink
	limiter *rate.Limiter
	// noted is set once a failed write of the record has been reported, so it is reported once.
	noted      bool
	resumeNote bool
	// madeErr is why the lookup after a lost last answer failed, when it did not fail on a repeatable error; explain
	// keeps it as the not_found error's Cause.
	madeErr error
}

// create starts the upload (tus creation, with no body). It returns the new node's id when the file is complete at once,
// as an empty file is; otherwise the upload is recorded, so it can be resumed by its id.
func (u *uploader) create(ctx context.Context, parents bool) (string, error) {
	h := tusHeader()
	h.Set("Upload-Length", strconv.FormatInt(u.rec.Size, 10))
	h.Set("Upload-Metadata", u.metadata(parents))
	resp, err := u.cl.Do(ctx, client.Request{Method: http.MethodPost, Path: uploadsRoute, Accept: "application/json",
		Header: h})
	if err != nil {
		return "", err
	}
	uplID, ok := uploadIDOf(resp.Header.Get("Location"))
	if !ok {
		return "", errors.New("the server's answer names no upload")
	}
	u.rec.ID, u.rec.StartedAt = uplID, time.Now()
	u.noteExpiry(resp.Header)
	if nodeID := resp.Header.Get(nodeIDHeader); nodeID != "" {
		if !id.Valid("nod", nodeID) {
			return "", errors.New("the server's answer names a file that is not a node id")
		}
		return nodeID, nil
	}
	if err := saveUploadRecord(u.rec); err != nil {
		// Without its record the upload could not be resumed by its id, so it is ended rather than left on the server.
		_, _ = u.cl.Do(ctx, client.Request{Method: http.MethodDelete, Path: uploadRoute(uplID, ""), Header: tusHeader()})
		u.rec.ID = ""
		return "", fmt.Errorf("the upload's record could not be written, so the upload was ended: %w", err)
	}
	return "", nil
}

// createWait starts the upload, and when the server refuses to start it for now (429 rate_limited or
// too_many_uploads) or does not answer (502, 503, 504 or a lost connection) waits and tries again. Nothing is written
// before a refusal, so repeating is safe; a retry after a lost answer may leave one unused open upload on the server,
// which expires after a day. Each file keeps the total it has waited for each reason; past that reason's cap it gives up
// with uploadLimitError. Any other create error, a 500 or a 4xx other than the two 429 codes included, fails at once.
func (u *uploader) createWait(ctx context.Context, parents bool) (string, error) {
	var rateTotal, tooManyTotal, outageTotal time.Duration
	for try := 1; ; try++ {
		nodeID, err := u.create(ctx, parents)
		if err == nil {
			return nodeID, nil
		}
		if ctx.Err() != nil {
			// An interrupted request is not an outage: the create failed because the run was stopped, so it is
			// reported as interrupted rather than waited on and noted as an unanswering server.
			return "", ctx.Err()
		}
		reason := uploadLimitRate
		var ae *client.APIError
		switch {
		case isOutage(err):
			reason = uploadLimitOutage
		case errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests &&
			(ae.Code == "rate_limited" || ae.Code == "too_many_uploads"):
			if ae.Code == "too_many_uploads" {
				reason = uploadLimitTooMany
			}
		default:
			return "", err
		}
		var retryAfter time.Duration
		if errors.As(err, &ae) {
			retryAfter = ae.RetryAfter
		}
		d := transferWait(try)
		if retryAfter > 0 {
			d = min(retryAfter, createWaitMax)
		}
		total, limit := &rateTotal, createRateTotal
		switch reason {
		case uploadLimitTooMany:
			total, limit = &tooManyTotal, createTooManyTotal
		case uploadLimitOutage:
			total, limit = &outageTotal, createOutageTotal
		}
		if *total+d > limit {
			return "", &uploadLimitError{reason: reason, err: err}
		}
		*total += d
		if n, ok := u.sink.(progress.Noter); ok {
			if reason == uploadLimitOutage {
				n.Note(fmt.Sprintf("the server did not answer; trying again in %d s", int64(d/time.Second)))
			} else {
				n.Note(fmt.Sprintf("the server is busy; waiting %d s", int64(d/time.Second)))
			}
		}
		if serr := createSleep(ctx, d); serr != nil {
			return "", serr
		}
	}
}

// metadata is the Upload-Metadata of the creation: the target the server checks with the API's rules.
func (u *uploader) metadata(parents bool) string {
	pairs := []string{"folder " + b64std(u.rec.Folder), "name " + b64std(u.rec.Name),
		"on_conflict " + b64std(u.rec.OnConflict)}
	if u.rec.Parent != "" {
		pairs = append(pairs, "parent "+b64std(u.rec.Parent))
	}
	if u.rec.Path != "" {
		pairs = append(pairs, "path "+b64std(u.rec.Path))
	}
	if parents {
		pairs = append(pairs, "parents "+b64std("true"))
	}
	return strings.Join(pairs, ",")
}

func b64std(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// uploadIDOf takes the upload's id from a Location header. Only the id is used: every request goes to the client's own
// server, whatever host the header names, so the credential never goes to another one.
func uploadIDOf(loc string) (string, bool) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	dir, last := path.Split(u.Path)
	if !strings.HasSuffix(dir, uploadsRoute+"/") || !id.Valid("upl", last) {
		return "", false
	}
	return last, true
}

// headAnswer is what HEAD says of an upload.
type headAnswer struct {
	offset, length int64
	awaiting       bool
	completed      bool   // the upload finished and made a file; nothing is left to send
	nodeID         string // the file a completed upload made, "" when the server did not name it
}

// head asks how far the upload got. A HEAD answer has no body, so an error is known by its status alone: 410 is the
// upload's expiry and 404 an upload that is not there.
func (u *uploader) head(ctx context.Context) (headAnswer, error) {
	hdr := tusHeader()
	hdr.Set(completedHeader, "1")
	resp, err := u.cl.Do(ctx, client.Request{Method: http.MethodHead, Path: uploadRoute(u.rec.ID, ""), Header: hdr})
	if err != nil {
		var ae *client.APIError
		if errors.As(err, &ae) && ae.Code == "" {
			switch ae.Status {
			case http.StatusGone:
				ae.Code, ae.Message = "upload_expired", "the upload expired"
			case http.StatusNotFound:
				ae.Code, ae.Message = "not_found", "the upload is not on the server"
			}
		}
		return headAnswer{}, err
	}
	off, err1 := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	length, err2 := strconv.ParseInt(resp.Header.Get("Upload-Length"), 10, 64)
	if err1 != nil || err2 != nil || off < 0 || off > length {
		return headAnswer{}, errors.New("the server's answer gives no valid Upload-Offset and Upload-Length")
	}
	u.noteExpiry(resp.Header)
	ans := headAnswer{offset: off, length: length, awaiting: resp.Header.Get(uploadStateHeader) == awaitingCommit}
	if resp.Header.Get(uploadStateHeader) == completedState {
		ans.completed = true
		if n := resp.Header.Get(nodeIDHeader); id.Valid("nod", n) {
			ans.nodeID = n
		}
	}
	return ans, nil
}

// send sends the file from off, piece by piece, until the server holds all of it, and returns the new node's id. With
// sync, it first asks the server how far the upload got. After a failure that may pass (a dropped connection, a stall, a
// server error, a piece another request holds, a checksum or an offset the server refused) it asks again (HEAD) and
// goes on from the server's offset, so nothing the server kept is sent twice. It gives up after maxTries failures in a
// row with nothing gained. An expired upload is never retried.
func (u *uploader) send(ctx context.Context, off int64, sync bool) (string, error) {
	tries := 0
	resumeChecked := false
	for {
		if sync {
			h, err := u.head(ctx)
			if err != nil {
				if apiCode(err) == "not_found" && u.rec.OnConflict != "rename" &&
					off+min(u.piece, u.rec.Size-off) == u.rec.Size {
					// The upload is gone right after the piece that would have completed it: the server may
					// have made the file and dropped the row, with its answer lost on the way back.
					return "", fmt.Errorf("%w: %w", errGoneAfterLastPiece, err)
				}
				if !repeatable(err) {
					return "", err
				}
				if tries++; tries >= maxTries {
					return "", uploadGiveUp(ctx, err)
				}
				if perr := pause(ctx, tries, err); perr != nil {
					return "", perr
				}
				continue
			}
			if h.length != u.rec.Size {
				return "", fmt.Errorf("the upload on the server is %d bytes long and the file %d; it is not this file's",
					h.length, u.rec.Size)
			}
			if h.completed {
				return h.nodeID, nil
			}
			if h.awaiting {
				return u.commitAwaiting(ctx)
			}
			off, sync = h.offset, false
			u.recordSent(off)
		}
		if !resumeChecked {
			u.resumeNote = off > 0
			resumeChecked = true
		}
		if err := u.checkLocal(); err != nil {
			return "", err
		}
		n := min(u.piece, u.rec.Size-off)
		nodeID, next, err := u.patch(ctx, off, n)
		if err == nil {
			if nodeID != "" {
				return nodeID, nil
			}
			if next <= off || next > u.rec.Size {
				return "", fmt.Errorf("the server took the piece at %d and answered the offset %d", off, next)
			}
			off, tries = next, 0
			u.recordSent(off)
			if off == u.rec.Size {
				return "", errors.New("the server holds the whole file but named no file")
			}
			continue
		}
		switch code := apiCode(err); {
		case code == "upload_offset_mismatch", code == "checksum_mismatch", apiStatus(err) == 499, repeatable(err):
			sync = true
		default:
			return "", err
		}
		if tries++; tries >= maxTries {
			return "", uploadGiveUp(ctx, err)
		}
		if perr := pause(ctx, tries, err); perr != nil {
			return "", perr
		}
	}
}

// resolveMade finds the file an upload made when its last piece completed it but the answer was lost:
// the server dropped the upload's row, so a resync HEAD finds no upload. The file is found by the name
// and folder the upload began with, and must match the local file's size and SHA-256, so a like-named
// file that is not this upload's is never taken for it.
func (u *uploader) resolveMade(ctx context.Context, c *conn.Conn, rec uploadRecord) (string, error) {
	if rec.Name == "" {
		return "", errors.New("the record names no file")
	}
	parent, p := rec.Folder, path.Join(rec.Path, rec.Name)
	if rec.Parent != "" {
		parent, p = rec.Parent, rec.Name
	}
	var nodeID string
	if err := madeTries(ctx, func() (err error) { nodeID, err = findByPath(c, parent, p); return }); err != nil {
		return "", err
	}
	var v nodeView
	if err := madeTries(ctx, func() (err error) { v, err = statOf(ctx, u.cl, nodeID); return }); err != nil {
		return "", err
	}
	if v.Kind != "file" || v.Size != rec.Size || v.SHA256 == "" {
		return "", errors.New("the file there is not this upload's")
	}
	sum, err := wholeSHA256(u.file)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(v.SHA256, sum) {
		return "", errors.New("the file there has other contents")
	}
	fmt.Fprintf(u.stderr, "selfcloud: note: the server made %s, though its answer to the last piece was lost\n", rec.Name)
	return nodeID, nil
}

// madeTries runs one request of resolveMade, again after an error that may pass, up to maxTries in a row. Any other
// error returns at once; a repeatable one that outlasts the tries comes back as a madeUnaskedError.
func madeTries(ctx context.Context, do func() error) error {
	for tries := 0; ; {
		err := do()
		if err == nil || !repeatable(err) {
			return err
		}
		if tries++; tries >= maxTries {
			return &madeUnaskedError{cause: err}
		}
		if perr := pause(ctx, tries, err); perr != nil {
			return perr
		}
	}
}

// wholeSHA256 is the digest of the local file as it is now, for matching a file an upload may have made.
func wholeSHA256(f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("cannot read the local file: %w", err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("cannot read the local file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// patch sends one piece of n bytes at off, with the SHA-256 of its bytes. The bytes are read twice from the file, once to
// hash and once to send, so a piece is never held whole in memory.
func (u *uploader) patch(ctx context.Context, off, n int64) (nodeID string, next int64, err error) {
	u.sink.Set(off)
	if u.resumeNote {
		if note, ok := u.sink.(progress.Noter); ok {
			note.Note("going on from " + progress.FormatBytes(off))
		}
		u.resumeNote = false
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(u.file, off, n)); err != nil {
		return "", 0, fmt.Errorf("cannot read the local file: %w", err)
	}
	hdr := tusHeader()
	hdr.Set("Upload-Offset", strconv.FormatInt(off, 10))
	hdr.Set("Upload-Checksum", "sha256 "+base64.StdEncoding.EncodeToString(h.Sum(nil)))
	resp, err := u.cl.Stream(ctx, client.Request{Method: http.MethodPatch, Path: uploadRoute(u.rec.ID, ""), Header: hdr,
		ContentType: pieceType, Upload: &countingReader{r: io.NewSectionReader(u.file, off, n), sink: u.sink},
		UploadLength: n, UploadLimiter: u.limiter}, u.stall)
	if err != nil {
		// A cancel of this call wins over the answer that raced with it: the caller must see its own
		// context end, not a server status such as 499 for a request the server saw the client leave.
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		return "", 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	u.noteExpiry(resp.Header)
	next, err = strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		return "", 0, errors.New("the server's answer gives no valid Upload-Offset")
	}
	if nodeID = resp.Header.Get(nodeIDHeader); nodeID != "" && !id.Valid("nod", nodeID) {
		return "", 0, errors.New("the server's answer names a file that is not a node id")
	}
	return nodeID, next, nil
}

// checkLocal refuses to go on when the local file is not the one the upload began with: its pieces would not belong
// together.
func (u *uploader) checkLocal() error {
	fi, err := os.Stat(u.rec.Local)
	if err == nil && fi.Size() == u.rec.Size && fi.ModTime().Equal(u.rec.LocalModified) {
		return nil
	}
	return &exitcode.Error{Exit: exitcode.Failed, Name: "local_changed", Message: fmt.Sprintf("the local file %s "+
		"changed during the upload, so its pieces would not belong together; cancel the upload with selfcloud upload "+
		"cancel %s and start again", u.rec.Local, u.rec.ID)}
}

// recordSent keeps the offset the server acknowledged in the upload's record. A record that cannot be written is
// reported once; the upload goes on.
func (u *uploader) recordSent(off int64) {
	u.rec.Sent = off
	if err := saveUploadRecord(u.rec); err != nil && !u.noted {
		u.noted = true
		fmt.Fprintf(u.stderr, "selfcloud: note: the upload's record could not be updated: %v\n", err)
	}
}

// noteExpiry keeps the end the server last gave the upload.
func (u *uploader) noteExpiry(h http.Header) {
	if t, err := http.ParseTime(h.Get("Upload-Expires")); err == nil {
		u.rec.ExpiresAt = t
	}
}

// commit gives an upload that waits for a name its name, and returns the new node's document.
func (u *uploader) commit(ctx context.Context, name, onConflict string) ([]byte, error) {
	doc := map[string]string{}
	if name != "" {
		doc["name"] = name
	}
	if onConflict != "" {
		doc["on_conflict"] = onConflict
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	resp, err := u.cl.Do(ctx, client.Request{Method: http.MethodPost, Path: uploadRoute(u.rec.ID, "/commit"),
		Accept: "application/json", ContentType: "application/json", Body: b})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// commitAwaiting commits an upload whose bytes are all in and that waits for a name during a send,
// with the choice the upload began with: the name and on_conflict in its record. This run's
// --name, --rename or --replace may differ from that choice and must not be applied here. A record
// without a stored choice keeps the old answer, errAwaiting.
func (u *uploader) commitAwaiting(ctx context.Context) (string, error) {
	if u.rec.Name == "" || u.rec.OnConflict == "" {
		return "", errAwaiting
	}
	doc, err := u.commit(ctx, u.rec.Name, u.rec.OnConflict)
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(doc, &out); err != nil || !id.Valid("nod", out.ID) {
		return "", errors.New("the server's answer to the commit names no file")
	}
	return out.ID, nil
}

// isAwaiting reports whether err says the upload waits for a name.
func isAwaiting(err error) bool {
	if errors.Is(err, errAwaiting) {
		return true
	}
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Details["state"] == awaitingCommit
}

// sendRequest is what an upload sends and where. It holds no flag set and no argument list, so a whole-directory
// transfer can build one.
type sendRequest struct {
	rec        uploadRecord
	piece      int64
	explicit   bool
	parents    bool
	resume     bool
	name       string
	onConflict string
	stall      time.Duration
	limiter    *rate.Limiter
	bwlimit    int64
	jobs       int
	stderr     io.Writer
	tree       bool // a put -r file, whose breaker must see an uploadLimitError
}

// sendResult is what an upload made.
type sendResult struct {
	nodeID string
	doc    []byte
	uplID  string
}

// sendFile does an upload from the connection on: the limits, the creation or the resume, the pieces and the commit. It
// prints nothing on standard output; the command prints the result.
func sendFile(ctx context.Context, c *conn.Conn, req sendRequest, sink progress.Sink) (sendResult, error) {
	if sink == nil {
		sink = progress.Off
	}
	cl := c.Client
	rec := req.rec
	result := sendResult{uplID: rec.ID}
	lim, err := serverLimits(ctx, cl)
	if err != nil {
		sink.Stop()
		return result, err
	}
	piece, err := fitPiece(req.piece, req.explicit, lim.MaxChunkSize)
	if err != nil {
		sink.Stop()
		return result, err
	}
	piece = limitedPieceSize(piece, req.bwlimit, req.jobs)
	if lim.MaxFileSize > 0 && rec.Size > lim.MaxFileSize {
		sink.Stop()
		return result, exitcode.Usagef("the file is %d bytes, and this server takes files of at most %d bytes",
			rec.Size, lim.MaxFileSize)
	}
	rec.Server, rec.Profile = cl.BaseURL(), c.Profile
	f, err := os.Open(rec.Local)
	if err != nil {
		sink.Stop()
		return result, exitcode.Usagef("cannot read the local file %s", rec.Local)
	}
	defer f.Close()
	u := &uploader{cl: cl, rec: rec, file: f, piece: piece, stall: req.stall, stderr: req.stderr, sink: sink,
		limiter: req.limiter}

	var nodeID string
	var doc []byte
	if req.resume {
		h, herr := u.head(ctx)
		switch {
		case herr != nil && repeatable(herr):
			// The server is not answering now: the piece loop asks again, within its tries.
			nodeID, err = u.send(ctx, rec.Sent, true)
		case herr != nil && apiCode(herr) == "not_found" && rec.OnConflict != "rename" &&
			req.name == "" && req.onConflict == "":
			// A resume can be the first to learn that the last piece's answer was lost: the server made the
			// file and dropped the upload's row. resolveMade below checks the file at the upload's name; a
			// rename upload is left out, since the server may have taken another name, and so is a resume
			// that names the file, since it goes on under the person's choice.
			err = fmt.Errorf("%w: %w", errGoneAfterLastPiece, herr)
		case herr != nil:
			err = herr
		case h.completed:
			// The last piece made the file and only its answer was lost. Whatever the conflict mode, the server
			// names the file it made; a PATCH here would start a second upload.
			nodeID = h.nodeID
			fmt.Fprintf(req.stderr, "selfcloud: note: the server made the file, though its answer to the last piece was lost\n")
		case h.awaiting:
			doc, err = u.commit(ctx, req.name, req.onConflict)
		case req.name != "" || req.onConflict != "":
			err = exitcode.Usagef("--name, --rename and --replace apply to an upload that waits for a name; "+
				"this one holds %d of %d bytes, so it goes on under its own name", h.offset, h.length)
		default:
			nodeID, err = u.send(ctx, h.offset, false)
		}
	} else {
		nodeID, err = u.createWait(ctx, req.parents)
		if err == nil && nodeID == "" {
			nodeID, err = u.send(ctx, 0, false)
		}
	}
	if err != nil && errors.Is(err, errGoneAfterLastPiece) {
		madeID, rerr := u.resolveMade(ctx, c, rec)
		var unasked *madeUnaskedError
		switch {
		case rerr == nil:
			nodeID, err = madeID, nil
		case errors.As(rerr, &unasked):
			err = unasked
		default:
			u.madeErr = rerr
		}
	}
	result.nodeID, result.doc, result.uplID = nodeID, doc, u.rec.ID
	if err != nil {
		sink.Stop()
		// put -r's breaker must see an uploadLimitError from a piece too, so it is reported as it is, not explained
		// with the resume hint a single put prints.
		var ule *uploadLimitError
		if req.tree && errors.As(err, &ule) {
			return result, err
		}
		return result, u.explain(err)
	}
	if u.rec.ID != "" {
		if ferr := forgetUpload(u.rec.ID); ferr != nil {
			fmt.Fprintf(req.stderr, "selfcloud: note: the finished upload's record could not be removed: %v\n", ferr)
		}
	}
	if doc == nil && nodeID == "" {
		fmt.Fprintf(req.stderr, "selfcloud: note: the file was made, but it could not be read back: the server did not name it; "+
			"look for %s with selfcloud ls\n", u.rec.Name)
	} else if doc == nil {
		resp, serr := u.cl.Do(ctx, client.Request{Method: http.MethodGet, Path: nodeRoute(nodeID, ""),
			Accept: "application/json"})
		if serr != nil {
			fmt.Fprintf(req.stderr, "selfcloud: note: the file was made, but it could not be read back: %s\n", output.Clean(serr.Error()))
		} else {
			doc = resp.Body
		}
	}
	result.doc = doc
	sink.Finish()
	return result, nil
}

// limitedPieceSize keeps each limited piece within 20 seconds of paced transfer per parallel file; all files share
// one limiter, and the server's fixed read deadline is 30 seconds plus one second per MiB of piece cap, with proxies
// commonly capping a request near 100 seconds.
func limitedPieceSize(piece, bwlimit int64, jobs int) int64 {
	if bwlimit <= 0 {
		return piece
	}
	if jobs < 1 {
		jobs = 1
	}
	maxInt64 := int64(^uint64(0) >> 1)
	jobCount := int64(jobs)
	quotient, remainder := bwlimit/jobCount, bwlimit%jobCount
	paced := maxInt64
	if quotient <= maxInt64/20 {
		base, fraction := quotient*20, remainder*20/jobCount
		if base <= maxInt64-fraction {
			paced = base + fraction
		}
	}
	return min(piece, max(int64(64<<10), paced))
}

// printSend prints what an upload made, as the put command prints it.
func printSend(stdout, stderr io.Writer, g conn.Global, res sendResult) int {
	if res.doc == nil && res.nodeID == "" {
		// A completed upload the server did not name a file for; the note on standard error says so.
		if g.JSON {
			_ = output.JSON(stdout, map[string]any{})
		}
		return exitcode.OK
	}
	if res.doc == nil {
		if g.JSON {
			doc := map[string]any{"id": res.nodeID}
			if len(expiredParts) > 0 {
				doc["expired_parts"] = expiredParts
			}
			_ = output.JSON(stdout, doc)
		} else {
			_ = output.KeyValues(stdout, []output.KV{{Key: "id", Value: res.nodeID}})
		}
		return exitcode.OK
	}
	if g.JSON && len(expiredParts) > 0 {
		var doc map[string]any
		if err := json.Unmarshal(res.doc, &doc); err == nil {
			doc["expired_parts"] = expiredParts
			if err := output.JSON(stdout, doc); err != nil {
				return fail(stderr, g, err)
			}
			return exitcode.OK
		}
	}
	if err := printNode(stdout, res.doc, g.JSON); err != nil {
		return fail(stderr, g, err)
	}
	return exitcode.OK
}

// explain turns a failed upload into the error the person reads.
func (u *uploader) explain(err error) error {
	if u.rec.ID == "" {
		return err
	}
	var unasked *madeUnaskedError
	switch {
	case errors.As(err, &unasked):
		_ = forgetUpload(u.rec.ID)
		return &exitcode.Error{Exit: exitcode.NotFound, Name: "not_found", Message: fmt.Sprintf("the upload %s of %s "+
			"is no longer on the server, and the server could not be asked whether its last piece made the file (%s); "+
			"look for %s with selfcloud ls, and send it again only if it is not there", u.rec.ID, u.rec.Local,
			output.Clean(unasked.cause.Error()), u.rec.Name)}
	case apiCode(err) == "upload_expired":
		_ = forgetUpload(u.rec.ID)
		return &exitcode.Error{Exit: exitcode.UploadExpired, Name: "upload_expired", Message: fmt.Sprintf("the upload "+
			"of %s expired on the server (%s), which dropped what it held; the file must be sent again from the start: "+
			"run selfcloud put again", u.rec.Local, u.rec.ID)}
	case apiCode(err) == "not_found":
		_ = forgetUpload(u.rec.ID)
		return &exitcode.Error{Exit: exitcode.NotFound, Name: "not_found", Message: fmt.Sprintf("the upload %s of %s "+
			"is no longer on the server; if its last piece arrived, the file was made, so look for %s with selfcloud "+
			"ls; otherwise send it again", u.rec.ID, u.rec.Local, u.rec.Name), Cause: u.madeErr}
	case isAwaiting(err):
		u.recordSent(u.rec.Size)
		return &exitcode.Error{Exit: exitcode.Refused, Name: "conflict", Message: fmt.Sprintf("the name %s is taken in "+
			"that directory now; every byte of %s is on the server and the upload waits for a name: run selfcloud put "+
			"--resume %s with --name NEW, --rename or --replace", u.rec.Name, u.rec.Local, u.rec.ID)}
	}
	var ee *exitcode.Error
	if errors.As(err, &ee) && ee.Name == "local_changed" {
		return err
	}
	return withHint(err, fmt.Sprintf("the upload is kept: run selfcloud put --resume %s to go on", u.rec.ID))
}
