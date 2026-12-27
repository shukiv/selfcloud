// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// UploadFileJob describes the upload of one local file.
type UploadFileJob struct {
	// Local is a regular local file. A symbolic link is not followed.
	Local string
	// Folder is the remote folder identifier; Dest is a directory path in it, where "" is its root.
	Folder, Dest string
	// Replace makes a new version of a file of the same name; Rename lets the server take a free name.
	Replace, Rename bool
	// Explicit records whether Transfer.Piece was explicitly selected by the caller.
	Explicit bool
	// Transfer contains the piece, stall and rate settings.
	Transfer TransferOptions
}

// DownloadFileJob describes the download of one remote file.
type DownloadFileJob struct {
	// Folder and Source select the remote file: a path in the folder, or a node id with no folder.
	Folder, Source string
	// Dest is the local directory the file is written in, under the server's name made safe to write.
	Dest string
	// Overwrite replaces a regular file of that name once the download is complete and checked.
	Overwrite bool
	// ExpectName is the server name the caller listed. When set and the node now has another name, the download
	// fails with a RenamedError before anything is written. Empty means no check.
	ExpectName string
	// Transfer contains the piece and stall settings.
	Transfer TransferOptions
}

// UploadFile sends one local file with put's code: checked, resumable pieces, an upload record, and put's name mapping.
// An upload this client began for the same file and place goes on from what the server holds, as put -r's does
// (resumable). It prints nothing. The result's Rel is the file's name on the server, which Rename may have made a free
// one; it is the name it was sent under when the server's answer gives none.
func UploadFile(ctx context.Context, c *conn.Conn, job UploadFileJob, ev FileEvents) (TreeItemResult, error) {
	if c == nil || c.Client == nil {
		return TreeItemResult{}, fmt.Errorf("upload requires a connection")
	}
	if ctx.Err() != nil {
		return TreeItemResult{}, ctx.Err()
	}
	if job.Replace && job.Rename {
		return TreeItemResult{}, exitcode.Usagef("--replace and --rename cannot be used together")
	}
	if job.Transfer.Stall <= 0 {
		return TreeItemResult{}, exitcode.Usagef("--stall-timeout must be longer than zero")
	}
	pruneTransferState(io.Discard)
	local, err := filepath.Abs(job.Local)
	if err != nil {
		return TreeItemResult{}, exitcode.Usagef("the local file's path cannot be made absolute")
	}
	// The file is checked here and opened by sendFile: the window between is narrow, and the file is the person's own.
	fi, err := os.Lstat(local)
	switch {
	case err != nil:
		return TreeItemResult{}, exitcode.Usagef("cannot read the local file %s", local)
	case fi.IsDir():
		return TreeItemResult{}, exitcode.Usagef("put sends one file, and %s is a directory", local)
	case fi.Mode()&os.ModeSymlink != 0:
		return TreeItemResult{}, exitcode.Usagef("%s is a symbolic link, which is not followed", local)
	case !fi.Mode().IsRegular():
		return TreeItemResult{}, exitcode.Usagef("put sends a regular file, and %s is not one", local)
	}
	name, _, err := sendName(local)
	if err != nil {
		return TreeItemResult{}, err
	}
	remote := ""
	if job.Dest != "" {
		p, err := remotePath(job.Dest)
		if err != nil {
			return TreeItemResult{}, err
		}
		if p != "/" {
			remote = p
		}
	}
	fid, err := resolveFolder(ctx, c, job.Folder)
	if err != nil {
		return TreeItemResult{}, err
	}
	onConflict := "fail"
	switch {
	case job.Replace:
		onConflict = "replace"
	case job.Rename:
		onConflict = "rename"
	}
	rec := uploadRecord{Local: local, Size: fi.Size(), LocalModified: fi.ModTime(), Name: name, OnConflict: onConflict,
		Folder: fid, Path: remote, Server: c.Client.BaseURL(), Profile: c.Profile}
	piece := job.Transfer.Piece
	if piece == 0 {
		piece = defaultPieceSize
	}
	req := sendRequest{rec: rec, piece: piece, explicit: job.Explicit, stall: job.Transfer.Stall,
		limiter: job.Transfer.Limiter, bwlimit: job.Transfer.Limit, jobs: 1, stderr: io.Discard}
	if old, commit, ok := resumable(knownUploads(), rec); ok {
		req.rec, req.resume, req.onConflict = old, true, commit
	}
	if ev == nil {
		ev = nullFileEvents{}
	}
	res, err := sendFile(ctx, c, req, &treeEventSink{Sink: progress.Off, events: ev})
	if err != nil {
		if ctx.Err() != nil {
			return TreeItemResult{Rel: name}, ctx.Err()
		}
		return TreeItemResult{Rel: name}, err
	}
	nodeID, final := res.nodeID, name
	if res.doc != nil {
		if v, err := decodeNode(res.doc); err == nil {
			if nodeID == "" {
				nodeID = v.ID
			}
			if v.Name != "" {
				final = v.Name
			}
		}
	}
	return TreeItemResult{Rel: final, ID: nodeID, Size: fi.Size()}, nil
}

// DownloadFile fetches one remote file with get's code: ranges into a part file that the next call for the same file
// and directory goes on from, the size and SHA-256 checked, and the server's name made safe to write. It prints
// nothing. The result's Rel is the local name.
func DownloadFile(ctx context.Context, c *conn.Conn, job DownloadFileJob, ev FileEvents) (TreeItemResult, error) {
	res, err := downloadFile(ctx, c, job, ev)
	return res, seamError(err)
}

// LocalName is the name get writes a file of the server under, when the destination is a directory: the server's
// name checked with get's rules for a name on this computer, or why get refuses it.
func LocalName(server string) (string, error) {
	name, err := serverName(server)
	return name, seamError(err)
}

// seamError drops get's advice to name the destination on the command line: a caller of the seam has none, so the
// reason is given in plain words alone.
func seamError(err error) error {
	if err == nil {
		return nil
	}
	code, name, msg := exitcode.Of(err)
	if plain, ok := strings.CutSuffix(msg, "; "+nameHint); ok {
		return &exitcode.Error{Exit: code, Name: name, Message: plain}
	}
	return err
}

func downloadFile(ctx context.Context, c *conn.Conn, job DownloadFileJob, ev FileEvents) (TreeItemResult, error) {
	if c == nil || c.Client == nil {
		return TreeItemResult{}, fmt.Errorf("download requires a connection")
	}
	if ctx.Err() != nil {
		return TreeItemResult{}, ctx.Err()
	}
	if job.Transfer.Stall <= 0 {
		return TreeItemResult{}, exitcode.Usagef("--stall-timeout must be longer than zero")
	}
	pruneTransferState(io.Discard)
	var nodeID string
	if strings.HasPrefix(job.Source, "/") {
		p, err := remotePath(job.Source)
		if err != nil {
			return TreeItemResult{}, err
		}
		if p == "/" {
			return TreeItemResult{}, exitcode.Usagef("get takes a file, and / is the folder's root")
		}
		fid, err := resolveFolder(ctx, c, job.Folder)
		if err != nil {
			return TreeItemResult{}, err
		}
		if nodeID, err = findByPath(c, fid, p); err != nil {
			return TreeItemResult{}, err
		}
	} else {
		if job.Folder != "" {
			return TreeItemResult{}, exitcode.Usagef("--folder goes with a path; a node id names its own folder")
		}
		var err error
		if nodeID, err = nodeArg(job.Source); err != nil {
			return TreeItemResult{}, err
		}
	}
	// A trailing separator names a directory, where the file takes the server's name.
	dst, err := openDestination(strings.TrimSuffix(job.Dest, string(filepath.Separator))+string(filepath.Separator),
		job.Overwrite)
	if err != nil {
		return TreeItemResult{}, err
	}
	defer dst.close()
	v, ver, err := fileVersion(ctx, signedIn{c.Client}, nodeID)
	if err != nil {
		return TreeItemResult{}, err
	}
	if err := checkExpectName(job.ExpectName, v.Name); err != nil {
		return TreeItemResult{}, err
	}
	piece := job.Transfer.Piece
	if piece == 0 {
		piece = defaultPieceSize
	}
	if ev == nil {
		ev = nullFileEvents{}
	}
	got, err := fetchFile(ctx, c, fetchRequest{nodeID: nodeID, v: v, ver: ver, dst: dst, opts: dlOptions{piece: piece,
		stall: job.Transfer.Stall, overwrite: job.Overwrite}, verb: "get", stderr: io.Discard},
		&treeEventSink{Sink: progress.Off, events: ev})
	if err != nil {
		if ctx.Err() != nil {
			return TreeItemResult{}, ctx.Err()
		}
		return TreeItemResult{}, err
	}
	return TreeItemResult{Rel: filepath.Base(got.Path), Size: got.Size, SHA256: got.SHA256, Checked: got.Checked}, nil
}

// ErrRenamed is the sentinel of a download whose item has another name on the drive than the caller listed.
var ErrRenamed = errors.New("renamed on the drive")

// RenamedError says a listed item was renamed on the drive. Old and New are the names made safe to write.
type RenamedError struct{ Old, New string }

func (e *RenamedError) Error() string {
	return fmt.Sprintf("%s was renamed on the drive to %s; list again", e.Old, e.New)
}

// Is makes errors.Is(err, ErrRenamed) true.
func (e *RenamedError) Is(target error) bool { return target == ErrRenamed }

// checkExpectName returns a RenamedError when expect is set and the node's raw server name differs from it.
func checkExpectName(expect, server string) error {
	if expect == "" || expect == server {
		return nil
	}
	safe := func(n string) string {
		if s, err := LocalName(n); err == nil {
			return s
		}
		return "a name this computer cannot use"
	}
	return &RenamedError{Old: safe(expect), New: safe(server)}
}
