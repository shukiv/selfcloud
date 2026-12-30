// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"golang.org/x/time/rate"
)

// TreeEvents receives a directory transfer's progress. Calls may come from several goroutines at once (parallel
// jobs); an implementation must be safe for that.
type TreeEvents interface {
	// Planned reports the totals once, before the first file.
	Planned(files int, bytes int64)
	// DirMade reports a directory created at the destination.
	DirMade(rel string)
	// FileStarted reports that a file begins and returns its progress receiver.
	FileStarted(rel string, size int64) FileEvents
	// Skipped reports an item left alone.
	Skipped(rel string, reason string)
	// Failed reports an item failure; other files continue.
	Failed(rel string, err error)
	// Renamed reports an upload name mapping.
	Renamed(rel, to string)
}

// FileEvents follows one file.
type FileEvents interface {
	// Progress reports bytes of this file done so far.
	Progress(done int64)
	// Finished reports that the file arrived and was verified.
	Finished()
	// Stopped reports that cancellation stopped the file before completion.
	Stopped()
}

// TransferOptions are the transfer settings used by the directory transfer.
type TransferOptions struct {
	// Piece is the chunk size; zero selects the server default.
	Piece int64
	// Stall is the maximum time without transfer progress.
	Stall time.Duration
	// Limiter limits the shared transfer rate; nil disables limiting.
	Limiter *rate.Limiter
	// Limit is the reportable rate in bytes per second.
	Limit int64
}

// UploadJob describes a local directory upload.
type UploadJob struct {
	// Local is an existing local directory.
	Local string
	// Folder is the remote folder identifier; TopName and Dest select its remote target.
	Folder, TopName, Dest string
	// Parents creates missing destination directories; Replace and Rename choose conflict handling.
	Parents, Replace, Rename bool
	// Checksum hashes same-sized files before deciding to skip them.
	Checksum bool
	// Jobs is the number of concurrent files.
	Jobs int
	// Explicit records whether Piece was explicitly selected by the caller.
	Explicit bool
	// Transfer contains the piece, stall and rate settings.
	Transfer TransferOptions
}

// DownloadJob describes a remote directory download.
type DownloadJob struct {
	// Folder and Source select the remote directory; Dest is the local directory.
	Folder, Source, Dest string
	// Overwrite allows replacing different local files; Checksum compares same-sized files.
	Overwrite, Checksum bool
	// ExpectName is the server name of the top folder the caller listed; another name fails with a RenamedError
	// before anything is read or written. Empty means no check.
	ExpectName string
	// Jobs is the number of concurrent files.
	Jobs int
	// Transfer contains the piece and stall settings.
	Transfer TransferOptions
}

// TreeItemResult describes one item reported by a directory transfer.
type TreeItemResult struct {
	// Rel is the path relative to the transferred tree.
	Rel string
	// ID is the remote identifier for a sent item.
	ID string
	// Size is the number of bytes transferred or examined.
	Size int64
	// Reason describes a skipped item.
	Reason string
	// VerifiedEqual means a skipped local file's SHA-256 matched the drive's during this download.
	VerifiedEqual bool
	// Message describes a failed item.
	Message string
	// Code is the CLI exit code associated with a failure.
	Code int
	// SHA256 is the verified content digest when available.
	SHA256 string
	// Checked describes how downloaded content was checked.
	Checked string
}

// TreeResult contains the collected outcome needed by callers of Upload and Download.
type TreeResult struct {
	// Sent contains successfully uploaded files.
	Sent []TreeItemResult
	// Got contains successfully downloaded files.
	Got []TreeItemResult
	// Made contains created directories.
	Made []string
	// Skipped contains items left alone.
	Skipped []TreeItemResult
	// Failed contains files that could not be transferred.
	Failed []TreeItemResult
	// Renamed contains upload paths whose names were mapped.
	Renamed []string
	// NotStarted contains uploads not begun after repeated server refusal.
	NotStarted []string
	// ExpiredParts contains stale partial downloads removed during startup.
	ExpiredParts []ExpiredPart
	// RefusedNames counts download names the local filesystem refused.
	RefusedNames int
	// BytesMoved is the total bytes in completed files.
	BytesMoved int64
	// ExitCode is the command exit code for the completed transfer.
	ExitCode int
}

// ExpiredPart describes a stale partial download removed during startup.
type ExpiredPart struct {
	// Path is the removed partial file path.
	Path string
	// Size is its prior size in bytes.
	Size int64
	// IdleSeconds is how long it had been idle.
	IdleSeconds int64
}

type nullFileEvents struct{}

func (nullFileEvents) Progress(int64) {}
func (nullFileEvents) Finished()      {}
func (nullFileEvents) Stopped()       {}

type treeOutputPlan struct {
	Header   string
	Local    string
	Remote   string
	FolderID string
}

type treeOutputFactory func(files int, bytes int64, plan treeOutputPlan) *treeOutput

func runUpload(ctx context.Context, dial func() (*conn.Conn, error), job UploadJob, newOut treeOutputFactory) (*treeOutput, int, error) {
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	pruneTransferState(io.Discard)
	if job.Jobs < 1 || job.Jobs > 8 {
		return nil, 0, exitcode.Usagef("--jobs takes a number from 1 to 8")
	}
	if job.Transfer.Stall <= 0 {
		return nil, 0, exitcode.Usagef("--stall-timeout must be longer than zero")
	}
	local, err := filepath.Abs(job.Local)
	if err != nil {
		return nil, 0, exitcode.Usagef("the local directory's path cannot be made absolute")
	}
	fi, err := os.Stat(local)
	if err != nil {
		return nil, 0, exitcode.Usagef("cannot read the local directory %s", local)
	}
	if !fi.IsDir() {
		return nil, 0, exitcode.Usagef("put -r sends a directory, and %s is not one", local)
	}
	top := job.TopName
	var change nameChange
	if top == "" {
		top, change = uploadName(filepath.Base(local))
		if change != 0 {
			top, _, err = uploadTargetName(top)
			if err != nil {
				return nil, 0, exitcode.Usagef("cannot send: %s", err)
			}
		}
	}
	if err := checkName(top); err != nil {
		return nil, 0, err
	}
	c, err := dial()
	if err != nil {
		return nil, 0, err
	}
	fid, err := resolveFolder(ctx, c, job.Folder)
	if err != nil {
		return nil, 0, err
	}
	dest := job.Dest
	if dest == "" {
		dest = "/"
	}
	if err := ensureRemoteDir(ctx, c, fid, dest, job.Parents); err != nil {
		return nil, 0, err
	}
	tree, err := scanLocal(local, top, change)
	if err != nil {
		return nil, 0, err
	}
	piece := job.Transfer.Piece
	if piece == 0 {
		piece = defaultPieceSize
	}
	plan := treeOutputPlan{Local: filepath.Base(local), Remote: path.Join(dest, top), FolderID: fid}
	plan.Header = plan.Local + "/ -> " + plan.Remote
	out := newOut(len(tree.files), tree.bytes, plan)
	out.setFileSizes(tree.files)
	if out.events != nil {
		out.events.Planned(len(tree.files), tree.bytes)
	}
	code := putTree(ctx, c, fid, dest, tree, job.Parents, job.Replace, job.Rename, job.Checksum, job.Jobs,
		piece, job.Explicit, job.Transfer.Stall, job.Transfer.Limiter, job.Transfer.Limit, out, out.stderr)
	return out, code, nil
}

func runDownload(ctx context.Context, dial func() (*conn.Conn, error), job DownloadJob, newOut treeOutputFactory) (*treeOutput, int, error) {
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	pruneTransferState(io.Discard)
	if job.Jobs < 1 || job.Jobs > 8 {
		return nil, 0, exitcode.Usagef("--jobs takes a number from 1 to 8")
	}
	if job.Transfer.Stall <= 0 {
		return nil, 0, exitcode.Usagef("--stall-timeout must be longer than zero")
	}
	local, err := filepath.Abs(job.Dest)
	if err != nil {
		return nil, 0, exitcode.Usagef("the destination's path cannot be made absolute")
	}
	root, err := os.OpenRoot(local)
	if err != nil {
		return nil, 0, exitcode.Usagef("the destination directory %s cannot be opened", local)
	}
	defer root.Close()
	c, err := dial()
	if err != nil {
		return nil, 0, err
	}
	var nodeID string
	if strings.HasPrefix(job.Source, "/") {
		p, e := remotePath(job.Source)
		if e != nil {
			return nil, 0, e
		}
		if p == "/" {
			return nil, 0, exitcode.Usagef("get -r takes a directory, and / is the folder's root")
		}
		fid, e := resolveFolder(ctx, c, job.Folder)
		if e != nil {
			return nil, 0, e
		}
		nodeID, err = findByPath(c, fid, p)
	} else {
		if job.Folder != "" {
			return nil, 0, exitcode.Usagef("--folder goes with a path; a node id names its own folder")
		}
		nodeID, err = nodeArg(job.Source)
	}
	if err != nil {
		return nil, 0, err
	}
	v, err := statOf(ctx, c.Client, nodeID)
	if err != nil {
		return nil, 0, err
	}
	if v.Kind != "dir" {
		return nil, 0, exitcode.Usagef("get -r takes a directory, and the node is not one")
	}
	if err := checkExpectName(job.ExpectName, v.Name); err != nil {
		return nil, 0, err
	}
	top, err := serverName(v.Name)
	if err != nil {
		return nil, 0, err
	}
	tree, err := scanRemote(ctx, c, nodeID, top)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, stoppedDownload()
		}
		return nil, 0, err
	}
	plan := treeOutputPlan{Header: path.Join(top, "") + " -> " + filepath.Join(local, top)}
	out := newOut(len(tree.files), tree.bytes, plan)
	out.setFileSizes(tree.files)
	if out.events != nil {
		out.events.Planned(len(tree.files), tree.bytes)
	}
	transfer := job.Transfer
	if transfer.Piece == 0 {
		transfer.Piece = defaultPieceSize
	}
	code := downloadTree(ctx, c, root, local, tree, job.Overwrite, job.Checksum, job.Jobs, transfer, out, out.stderr)
	return out, code, nil
}

// Upload sends every file under a local directory using an existing connection.
func Upload(ctx context.Context, c *conn.Conn, job UploadJob, ev TreeEvents) (TreeResult, error) {
	if c == nil || c.Client == nil {
		return TreeResult{}, fmt.Errorf("upload requires a connection")
	}
	out, code, err := runUpload(ctx, func() (*conn.Conn, error) { return c, nil }, job, func(files int, bytes int64, _ treeOutputPlan) *treeOutput {
		t := newTreeOutput(io.Discard, io.Discard, conn.Global{}, transferFlags{limit: job.Transfer.Limit}, files, bytes, true, "")
		t.events = ev
		return t
	})
	if err != nil {
		return TreeResult{}, err
	}
	return out.result(code), nil
}

// Download fetches every file under a remote directory using an existing connection.
func Download(ctx context.Context, c *conn.Conn, job DownloadJob, ev TreeEvents) (TreeResult, error) {
	if c == nil || c.Client == nil {
		return TreeResult{}, fmt.Errorf("download requires a connection")
	}
	out, code, err := runDownload(ctx, func() (*conn.Conn, error) { return c, nil }, job, func(files int, bytes int64, _ treeOutputPlan) *treeOutput {
		t := newTreeOutput(io.Discard, io.Discard, conn.Global{}, transferFlags{}, files, bytes, false, "")
		t.events = ev
		return t
	})
	if err != nil {
		return TreeResult{}, seamError(err)
	}
	return out.result(code), nil
}
