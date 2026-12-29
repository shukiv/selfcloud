// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/mount"
)

const recordKeep = 50

// tokenRun matches a long token-like value after a word that introduces a secret, so CI logs of this public
// repository never carry one whole.
var tokenRun = regexp.MustCompile(`(?i)((?:token|key|sig|bearer)[^A-Za-z0-9_-]{0,3}|=|bearer )([A-Za-z0-9_-]{20,})`)

func redact(s string) string {
	return tokenRun.ReplaceAllStringFunc(s, func(m string) string {
		sub := tokenRun.FindStringSubmatch(m)
		return sub[1] + sub[2][:4] + "…"
	})
}

// recordAPI wraps a mount.API and keeps the last recordKeep failed calls, so a test that sees only EIO from FUSE
// can say which server call failed and why. It changes no call, order, result or error.
type recordAPI struct {
	mount.API
	start time.Time
	mu    sync.Mutex
	lines []string
}

func newRecordAPI(inner mount.API) *recordAPI {
	return &recordAPI{API: inner, start: time.Now()}
}

func (r *recordAPI) note(method, args string, err error) {
	if err == nil {
		return
	}
	line := fmt.Sprintf("%8.3fs %s(%s): %s", time.Since(r.start).Seconds(), method, args, redact(err.Error()))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > recordKeep {
		r.lines = r.lines[len(r.lines)-recordKeep:]
	}
}

// Dump returns the recorded lines, oldest first.
func (r *recordAPI) Dump() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) == 0 {
		return "no API call failed"
	}
	return strings.Join(r.lines, "\n")
}

// printOnFail prints the record when the test has failed; a green run prints nothing.
func (r *recordAPI) printOnFail(t *testing.T) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("failed API calls, most recent %d:\n%s", recordKeep, r.Dump())
		}
	})
}

// lockedNotes is a goroutine-safe Options.Notes writer.
type lockedNotes struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (n *lockedNotes) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.buf.Write(p)
}

func (n *lockedNotes) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.buf.String()
}

// printNotesOnFail logs what the mount noted when the test has failed; a green run prints nothing.
func printNotesOnFail(t *testing.T, n *lockedNotes) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("mount notes:\n%s", n.String())
		}
	})
}

func (r *recordAPI) Folders(ctx context.Context) ([]mount.Folder, error) {
	v, err := r.API.Folders(ctx)
	r.note("Folders", "", err)
	return v, err
}

func (r *recordAPI) Shared(ctx context.Context) ([]mount.Node, error) {
	v, err := r.API.Shared(ctx)
	r.note("Shared", "", err)
	return v, err
}

func (r *recordAPI) Children(ctx context.Context, parent string) ([]mount.Node, error) {
	v, err := r.API.Children(ctx, parent)
	r.note("Children", "parent="+parent, err)
	return v, err
}

func (r *recordAPI) CreateDirectory(ctx context.Context, folder, parent, name string) (mount.Node, error) {
	v, err := r.API.CreateDirectory(ctx, folder, parent, name)
	r.note("CreateDirectory", fmt.Sprintf("folder=%s parent=%s name=%q", folder, parent, name), err)
	return v, err
}

func (r *recordAPI) MoveNode(ctx context.Context, nodeID, etag string, target mount.MoveTarget) (mount.Node, error) {
	v, err := r.API.MoveNode(ctx, nodeID, etag, target)
	r.note("MoveNode", fmt.Sprintf("node=%s etag=%s to folder=%s parent=%s name=%q onConflict=%s", nodeID, etag, target.Folder, target.Parent, target.Name, target.OnConflict), err)
	return v, err
}

func (r *recordAPI) DeleteNode(ctx context.Context, nodeID, etag string) error {
	err := r.API.DeleteNode(ctx, nodeID, etag)
	r.note("DeleteNode", fmt.Sprintf("node=%s etag=%s", nodeID, etag), err)
	return err
}

func (r *recordAPI) ReadRange(ctx context.Context, nodeID, etag string, off, n, size int64) ([]byte, error) {
	v, err := r.API.ReadRange(ctx, nodeID, etag, off, n, size)
	r.note("ReadRange", fmt.Sprintf("node=%s etag=%s off=%d n=%d size=%d", nodeID, etag, off, n, size), err)
	return v, err
}

func (r *recordAPI) ChangesStart(ctx context.Context, folderID string) (string, error) {
	v, err := r.API.ChangesStart(ctx, folderID)
	r.note("ChangesStart", "folder="+folderID, err)
	return v, err
}

func (r *recordAPI) Changes(ctx context.Context, folderID, cursor string, wait int) (mount.Feed, error) {
	v, err := r.API.Changes(ctx, folderID, cursor, wait)
	r.note("Changes", fmt.Sprintf("folder=%s cursor=%s wait=%d", folderID, cursor, wait), err)
	return v, err
}

func (r *recordAPI) Usage(ctx context.Context) (mount.Usage, error) {
	v, err := r.API.Usage(ctx)
	r.note("Usage", "", err)
	return v, err
}

func (r *recordAPI) CreateUpload(ctx context.Context, target mount.UploadTarget, size int64) (string, string, string, error) {
	a, b, c, err := r.API.CreateUpload(ctx, target, size)
	r.note("CreateUpload", fmt.Sprintf("folder=%s parent=%s name=%q onConflict=%s ifMatch=%s size=%d", target.Folder, target.Parent, target.Name, target.OnConflict, target.IfMatch, size), err)
	return a, b, c, err
}

func (r *recordAPI) UploadOffset(ctx context.Context, uploadID string) (int64, error) {
	v, err := r.API.UploadOffset(ctx, uploadID)
	r.note("UploadOffset", "upload="+uploadID, err)
	return v, err
}

func (r *recordAPI) UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (int64, string, string, error) {
	a, b, c, err := r.API.UploadPiece(ctx, uploadID, off, piece)
	r.note("UploadPiece", fmt.Sprintf("upload=%s off=%d len=%d", uploadID, off, len(piece)), err)
	return a, b, c, err
}

func (r *recordAPI) CommitUpload(ctx context.Context, uploadID, name, onConflict string, ifMatch *string) (string, string, error) {
	a, b, err := r.API.CommitUpload(ctx, uploadID, name, onConflict, ifMatch)
	match := "none"
	if ifMatch != nil {
		match = *ifMatch
	}
	r.note("CommitUpload", fmt.Sprintf("upload=%s name=%q onConflict=%s ifMatch=%s", uploadID, name, onConflict, match), err)
	return a, b, err
}

func (r *recordAPI) DeleteUpload(ctx context.Context, uploadID string) error {
	err := r.API.DeleteUpload(ctx, uploadID)
	r.note("DeleteUpload", "upload="+uploadID, err)
	return err
}

func (r *recordAPI) MaxPiece(ctx context.Context) (int64, error) {
	v, err := r.API.MaxPiece(ctx)
	r.note("MaxPiece", "", err)
	return v, err
}
