// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/fsutil"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/webhook"
)

// Resumable uploads follow tus 1.0.0 (design section 5). The protocol is built in: creation,
// creation-with-upload, expiration, checksum and termination.
//
// Bytes go straight into uploads/<account>/<upl> at the durable offset, through a 1 MiB buffer.
// After each piece the file is synced, and only then is the new offset recorded. The offset and the
// SHA-256 state recorded with it are the only truth: bytes past the offset are discarded before the
// next piece is written.

const (
	tusVersion    = "1.0.0"
	tusExtensions = "creation,creation-with-upload,expiration,checksum,termination"
	// uploadBodyType is the media type of a tus piece.
	uploadBodyType = "application/offset+octet-stream"
	// maxUploadMetadata bounds the Upload-Metadata header before it is parsed.
	maxUploadMetadata = 8 << 10
	// nodeHeader names the file a completing request made, since a 204 has no body.
	nodeHeader = "Selfcloud-Node-ID"
	// nodeETagHeader names the version of the file a completing request made.
	nodeETagHeader = "Selfcloud-Node-ETag"
	// stateHeader says an upload is waiting for a name (awaiting_commit).
	stateHeader = "Selfcloud-Upload-State"
	// completedHeader is the request header that opts a HEAD into the completed answer (decision 288). Without it a
	// finished upload is 404, as before, so a client that does not know the answer never sees a 200 it cannot read.
	completedHeader = "Selfcloud-Upload-Completed"
	// chunkHeader advertises upload.max_chunk_size, so clients behind a proxy pick a piece size.
	chunkHeader = "Selfcloud-Max-Chunk-Size"
)

// tusHeaders lists every header the upload routes read or write. The routes test checks that the
// OpenAPI document mentions each of them on the upload operations.
var tusHeaders = []string{"Tus-Resumable", "Tus-Version", "Tus-Extension", "Tus-Max-Size",
	"Tus-Checksum-Algorithm", "Upload-Offset", "Upload-Length", "Upload-Metadata", "Upload-Expires",
	"Upload-Checksum", chunkHeader, nodeHeader, nodeETagHeader, stateHeader, completedHeader, "Location"}

// uploadBufs are the 1 MiB copy buffers of PATCH bodies. Pooled, so memory stays flat per upload.
var uploadBufs = sync.Pool{New: func() any {
	b := make([]byte, 1<<20)
	return &b
}}

// tusVersionOK sets Tus-Resumable and refuses a request that does not speak tus 1.0.0.
func tusVersionOK(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Tus-Resumable", tusVersion)
	if r.Header.Get("Tus-Resumable") != tusVersion {
		w.Header().Set("Tus-Version", tusVersion)
		return apierr.New(apierr.PreconditionFailed, "Tus-Resumable must be 1.0.0")
	}
	return nil
}

// handleUploadOptions advertises the protocol and the limits. It needs no credential.
func (s *Server) handleUploadOptions(w http.ResponseWriter, r *http.Request) error {
	h := w.Header()
	h.Set("Tus-Resumable", tusVersion)
	h.Set("Tus-Version", tusVersion)
	h.Set("Tus-Extension", tusExtensions)
	h.Set("Tus-Checksum-Algorithm", "sha1,sha256")
	lim := s.settings().Upload
	h.Set("Tus-Max-Size", strconv.FormatInt(int64(lim.MaxFileSize), 10))
	h.Set(chunkHeader, strconv.FormatInt(int64(lim.MaxChunkSize), 10))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- headers and metadata ----

// parseDecimal reads a non-negative decimal header value.
func parseDecimal(field, v string) (int64, error) {
	if v == "" || len(v) > 19 {
		return 0, apierr.Newf(apierr.InvalidRequest, "%s must be a non-negative integer", field)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return 0, apierr.Newf(apierr.InvalidRequest, "%s must be a non-negative integer", field)
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, apierr.Newf(apierr.InvalidRequest, "%s must be a non-negative integer", field)
	}
	return n, nil
}

// parseUploadMetadata reads the tus Upload-Metadata header: comma-separated "key base64value" pairs,
// where the value is optional. Keys must be unique. Unknown keys are kept and ignored, as tus clients
// send their own.
func parseUploadMetadata(h string) (map[string]string, error) {
	out := map[string]string{}
	if h == "" {
		return out, nil
	}
	if len(h) > maxUploadMetadata {
		return nil, apierr.Newf(apierr.InvalidRequest, "Upload-Metadata is longer than %d bytes", maxUploadMetadata)
	}
	for _, pair := range strings.Split(h, ",") {
		key, val, _ := strings.Cut(strings.TrimSpace(pair), " ")
		if key == "" {
			return nil, apierr.New(apierr.InvalidRequest, "Upload-Metadata has an empty key")
		}
		for i := 0; i < len(key); i++ {
			if key[i] <= ' ' || key[i] > '~' {
				return nil, apierr.New(apierr.InvalidRequest, "Upload-Metadata keys are ASCII without spaces")
			}
		}
		if _, dup := out[key]; dup {
			return nil, apierr.Newf(apierr.InvalidRequest, "Upload-Metadata repeats the key %s", key)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(val))
		if err != nil {
			return nil, apierr.Newf(apierr.InvalidRequest, "Upload-Metadata value of %s is not base64", key)
		}
		out[key] = string(raw)
	}
	return out, nil
}

// chunkSum is a per-piece checksum from Upload-Checksum: "<algorithm> <base64 digest>".
type chunkSum struct {
	alg    string
	digest []byte
}

// parseChecksum reads Upload-Checksum. An empty header is no checksum.
func parseChecksum(h string) (*chunkSum, error) {
	if h == "" {
		return nil, nil
	}
	alg, val, ok := strings.Cut(strings.TrimSpace(h), " ")
	if !ok {
		return nil, apierr.New(apierr.InvalidRequest, "Upload-Checksum is \"<algorithm> <base64 digest>\"")
	}
	want := map[string]int{"sha256": sha256.Size, "sha1": sha1.Size}[alg]
	if want == 0 {
		return nil, apierr.New(apierr.InvalidRequest, "Upload-Checksum algorithm must be sha256 or sha1")
	}
	digest, err := base64.StdEncoding.DecodeString(val)
	if err != nil || len(digest) != want {
		return nil, apierr.New(apierr.InvalidRequest, "Upload-Checksum digest is not valid base64 for the algorithm")
	}
	return &chunkSum{alg: alg, digest: digest}, nil
}

func (c *chunkSum) newHash() hash.Hash {
	if c.alg == "sha1" {
		return sha1.New()
	}
	return sha256.New()
}

// uploadTarget is what Upload-Metadata names: where the file goes and how a clash is settled.
type uploadTarget struct {
	folder, parent, dirPath, name, nameKey, onConflict, mime, sha, ifMatch string
	parents                                                                bool
}

// uploadAccess checks the role on an upload's target. An upload aimed at a directory by ID needs
// minRole on that directory. One aimed at a path needs it on the deepest directory that exists on
// the path, since the rest is created under that one. The folder check is folded into both.
func uploadAccess(ctx context.Context, rd accessReader, p *auth.Principal, up *store.Upload, minRole string) error {
	if p != nil && p.Kind == auth.KindShareLink {
		// A visitor of an access link uploads nowhere; a drop link's visitor uploads into its own directory only.
		if !isDrop(p) {
			return notFound("upload")
		}
		return dropUploadAccess(ctx, rd, p, up)
	}
	if up.ParentID != "" {
		_, err := requireNodeRole(ctx, rd, p, up.ParentID, minRole)
		return err
	}
	segs, err := parsePath(up.DirPath)
	if err != nil {
		return err
	}
	_, _, err = writeAnchor(ctx, rd, p, up.FolderID, segs, minRole)
	return err
}

// readTarget checks the metadata fields with the same rules as the JSON API: IDs, paths and names.
func readTarget(meta map[string]string) (*uploadTarget, error) {
	t := &uploadTarget{folder: meta["folder"], parent: meta["parent"], onConflict: meta["on_conflict"], ifMatch: meta["if_match"]}
	if err := validID("fld", t.folder); err != nil {
		return nil, err
	}
	if t.parent != "" {
		if err := validID("nod", t.parent); err != nil {
			return nil, err
		}
	}
	if path, ok := meta["path"]; ok && path != "" {
		if t.parent != "" {
			return nil, apierr.New(apierr.InvalidRequest, "give parent or path, not both")
		}
		segs, err := parsePath(path)
		if err != nil {
			return nil, err
		}
		parts := make([]string, 0, len(segs))
		for _, sg := range segs {
			parts = append(parts, sg.name)
		}
		t.dirPath = strings.Join(parts, "/")
	}
	nameIn, ok := meta["name"]
	if !ok {
		nameIn = meta["filename"] // the tus-js-client and Uppy convention
	}
	name, key, err := names.Clean(nameIn)
	if err != nil {
		return nil, err
	}
	t.name, t.nameKey = name, key
	switch t.onConflict {
	case "":
		t.onConflict = "fail"
	case "fail", "rename", "replace":
	default:
		return nil, apierr.New(apierr.InvalidRequest, "on_conflict must be fail, rename or replace")
	}
	if _, ok := meta["if_match"]; ok {
		if t.onConflict != "replace" {
			return nil, apierr.New(apierr.InvalidRequest, "if_match needs on_conflict replace")
		}
		if !validUploadIfMatch(t.ifMatch) {
			return nil, apierr.New(apierr.InvalidRequest, "if_match must be a quoted ETag of at most 100 bytes")
		}
	}
	if v, ok := meta["parents"]; ok && v != "" {
		if t.parents, err = strconv.ParseBool(v); err != nil {
			return nil, apierr.New(apierr.InvalidRequest, "parents must be true or false")
		}
	}
	if v := meta["mime_type"]; v != "" {
		mt, _, err := mime.ParseMediaType(v)
		if err != nil || len(mt) > maxMimeLength {
			return nil, apierr.New(apierr.InvalidRequest, "mime_type is not a media type")
		}
		t.mime = mt
	}
	if v := meta["sha256"]; v != "" {
		raw, err := hex.DecodeString(v)
		if err != nil || len(raw) != sha256.Size {
			return nil, apierr.New(apierr.InvalidRequest, "sha256 must be the 64 hex digits of the file's SHA-256")
		}
		t.sha = hex.EncodeToString(raw)
	}
	return t, nil
}

func validUploadIfMatch(v string) bool {
	if len(v) > 100 || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return false
	}
	return !strings.Contains(v[1:len(v)-1], `"`)
}

// restoreHash returns the SHA-256 of the first offset bytes, from the state recorded with them.
func restoreHash(state []byte, offset int64) (hash.Hash, error) {
	h := sha256.New()
	if offset == 0 {
		return h, nil
	}
	u, ok := h.(encoding.BinaryUnmarshaler)
	if !ok || len(state) == 0 {
		return nil, errors.New("upload has no hash state for its offset")
	}
	if err := u.UnmarshalBinary(state); err != nil {
		return nil, err
	}
	return h, nil
}

// ---- access to an upload ----

// uploadDeadline is when an upload expires, given that it was just created, or just written, at now:
// upload.expiry after now, but never upload.max_lifetime after its creation.
// uploadDeadlineFor is the expiry of an upload written at now. An import archive that no import has claimed expires
// imports.unclaimed_expiry_hours after its last write, whatever the uploads' own expiry says. A drop visitor's upload
// with no byte recorded yet expires dropNoProgressExpiry after its creation, so an empty one cannot hold a slot of
// the link's cap for a day. That includes a declared 0-byte upload: it normally completes at creation, but if
// completing fails the row stays open with nothing recorded. Pass an upload whose DurableOffset already counts the piece being recorded.
func (s *Server) uploadDeadlineFor(up *store.Upload, now time.Time) time.Time {
	deadline := s.uploadDeadline(up.CreatedAt, now)
	if up.VisitorID != "" && up.DurableOffset == 0 {
		if idle := up.CreatedAt.Add(dropNoProgressExpiry); idle.Before(deadline) {
			deadline = idle
		}
	}
	if up.Purpose == store.UploadPurposeImport {
		// The window runs from the last write: now is the write that sets this deadline, so an archive that is still
		// being written is not cut off after a day from its creation.
		if claim := now.Add(time.Duration(s.cfg.Imports.UnclaimedExpiryHours) * time.Hour); claim.Before(deadline) {
			return claim
		}
	}
	return deadline
}

func (s *Server) uploadDeadline(created, now time.Time) time.Time {
	idle := now.Add(s.cfg.Upload.Expiry.D())
	if hard := created.Add(s.cfg.Upload.MaxLifetime.D()); hard.Before(idle) {
		return hard
	}
	return idle
}

// uploadMadeBy says whether the principal is the one that made an upload, or its finished record. Every visitor of a
// drop link shares its principal, so the visitor must be this one too.
func uploadMadeBy(p *auth.Principal, createdBy, createdKind, visitorID string) bool {
	if createdBy != p.ID || createdKind != string(p.Kind) {
		return false
	}
	return !isDrop(p) || (p.Link.VisitorID != "" && visitorID == p.Link.VisitorID)
}

// ownedUpload loads an upload for its creator. Anyone else gets not_found, so upload IDs cannot be
// probed. An upload past its expiry, or past upload.max_lifetime, is upload_expired.
func (s *Server) ownedUpload(r *http.Request, p *auth.Principal, uplID string) (*store.Upload, error) {
	if !id.Valid("upl", uplID) {
		return nil, notFound("upload")
	}
	up, err := s.store.Upload(r.Context(), p.AccountID, uplID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("upload")
	}
	if err != nil {
		return nil, err
	}
	if !uploadMadeBy(p, up.CreatedBy, up.CreatedKind, up.VisitorID) {
		return nil, notFound("upload")
	}
	now := store.Now()
	if !up.ExpiresAt.After(now) || !now.Before(up.CreatedAt.Add(s.cfg.Upload.MaxLifetime.D())) {
		return nil, apierr.New(apierr.UploadExpired, "the upload expired; start it again")
	}
	return up, nil
}

// lockUpload takes the single PATCH slot of an upload. It returns false when another request
// holds it. The slot is per process, which suits a server that is not shared between processes.

// ---- creating ----

// uploadDirNow resolves the directory an upload lands in, read-only, for the early checks at
// creation. It returns nil when the directory does not exist yet and parents is set.
func (s *Server) uploadDirNow(r *http.Request, up *store.Upload) (*store.Node, error) {
	ctx := r.Context()
	if up.ParentID != "" {
		n, err := s.store.Node(ctx, up.AccountID, up.ParentID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && n.FolderID != up.FolderID) {
			return nil, notFound("parent")
		}
		if err != nil {
			return nil, err
		}
		if n.Kind != store.KindDir {
			return nil, apierr.New(apierr.InvalidRequest, "the parent is a file, not a directory")
		}
		return n, nil
	}
	root, err := s.store.RootNode(ctx, up.AccountID, up.FolderID)
	if err != nil {
		return nil, err
	}
	if up.DirPath == "" {
		return root, nil
	}
	segs, err := parsePath(up.DirPath)
	if err != nil {
		return nil, err
	}
	dir, err := walkDirs(ctx, func(ctx context.Context, parentID, key string) (*store.Node, error) {
		return s.store.Child(ctx, up.AccountID, parentID, key)
	}, root, segs)
	if err != nil {
		return nil, fileOnPath(ctx, s.store, principalOf(r), err, "parent directory")
	}
	if dir == nil && !up.Parents {
		return nil, notFound("parent directory")
	}
	return dir, nil
}

// handleCreateUpload starts an upload (tus creation). The body may carry the first piece
// (creation-with-upload). The caller needs write on the target folder.

// discardUploadFile removes an upload's file after its row was not committed. The sweep would
// remove it after the expiry anyway; this is just sooner.

// isUploadBody reports whether a request carries a tus piece.
func isUploadBody(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == uploadBodyType
}

// checkPieceSize refuses a piece over maxChunk (upload.max_chunk_size), or one that would pass the declared
// length, before its body is read. An unknown length (-1) is checked while streaming.
func checkPieceSize(contentLength, remaining, maxChunk int64) error {
	if contentLength > maxChunk {
		return chunkTooLarge(maxChunk)
	}
	if contentLength > remaining {
		return tooLargeUpload(remaining)
	}
	return nil
}

func chunkTooLarge(maxChunk int64) error {
	return apierr.Newf(apierr.ChunkTooLarge, "a piece may be at most %d bytes", maxChunk).
		With("max_chunk_size", maxChunk)
}

func tooLargeUpload(remaining int64) error {
	return apierr.New(apierr.TooLarge, "the piece goes past the declared length of the upload").
		With("limit_bytes", remaining)
}

// ---- pieces ----

// chunkWriter writes a piece at its offset and feeds the running hashes with exactly the bytes that
// reached the file.
type chunkWriter struct {
	f   *os.File
	off int64
	h   hash.Hash
	ch  hash.Hash // the piece's own checksum, when the client sent one
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	n, err := c.f.WriteAt(p, c.off)
	c.off += int64(n)
	c.h.Write(p[:n])
	if c.ch != nil {
		c.ch.Write(p[:n])
	}
	return n, err
}

// appendChunk streams the request body into the upload at its durable offset, then syncs and
// records the new offset. A body that stops early keeps the bytes that arrived: they are synced and
// recorded, and the error is returned. A piece that fails its checksum or passes its limits is
// removed again, so nothing is appended. The caller holds the upload's PATCH slot.

func marshalHash(h hash.Hash) ([]byte, error) {
	m, ok := h.(encoding.BinaryMarshaler)
	if !ok {
		return nil, errors.New("hash cannot be saved")
	}
	return m.MarshalBinary()
}

// recordPiece syncs the file and then records the new offset, in a transaction that checks access
// again. The upload struct is updated when the record is committed.
func (s *Server) recordPiece(ctx context.Context, p *auth.Principal, up *store.Upload, f *os.File,
	from, to int64, state []byte, expires time.Time) error {
	if err := fsutil.Datasync(f); err != nil {
		return apierr.Wrap(apierr.Internal, "the piece could not be synced to disk", err)
	}
	now := store.Now()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if err := uploadAccess(ctx, tx, p, up, store.RoleContributor); err != nil {
			return err
		}
		if err := tx.RecordUploadProgress(ctx, up.AccountID, up.ID, from, to, state, now, expires); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return notFound("upload")
			}
			return err
		}
		if isDrop(p) {
			// A drop upload reserves the bytes it has received, in the transaction that records them.
			return s.applyUsage(ctx, tx, p, up.AccountID, store.FolderChange{FolderID: up.FolderID,
				Change: store.UsageChange{Reserved: to - from}})
		}
		return nil
	})
	if err != nil {
		return err
	}
	up.DurableOffset, up.HashState, up.ExpiresAt, up.UpdatedAt = to, state, expires, now
	return nil
}

// handlePatchUpload appends a piece (tus PATCH). It answers 204 with the new Upload-Offset. A piece
// that completes the upload also completes the file; the new node's ID comes back in a header.

// ---- completing ----

// completeUpload turns a finished upload into a file. It checks the whole-file SHA-256 if the client
// gave one, then, in one transaction: it re-checks access on the folder the upload row names, moves
// the file into blobs/ (idempotent, so a retry after a crash is safe), records the blob and creates
// or replaces the node, updates usage, audits, and deletes the upload. A name clash under fail
// leaves the upload complete and waiting.

// uploadParentTx resolves the target directory inside the completion transaction, creating missing
// directories when the upload asked for parents.
func (s *Server) uploadParentTx(r *http.Request, tx *store.Tx, p *auth.Principal, up *store.Upload) (*store.Node, error) {
	ctx := r.Context()
	if up.ParentID != "" {
		n, err := tx.Node(ctx, up.AccountID, up.ParentID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("parent")
		}
		if err != nil {
			return nil, err
		}
		if n.FolderID != up.FolderID {
			if !isDrop(p) {
				return nil, notFound("parent")
			}
			// A drop link's directory was moved to another folder since the upload began: the file lands
			// where the directory is now, so a finished transfer is not lost to the move.
			up.FolderID = n.FolderID
		}
		if n.Kind != store.KindDir {
			return nil, apierr.New(apierr.InvalidRequest, "the parent is a file, not a directory")
		}
		return n, nil
	}
	root, err := tx.RootNode(ctx, up.AccountID, up.FolderID)
	if err != nil {
		return nil, err
	}
	if up.DirPath == "" {
		return root, nil
	}
	segs, err := parsePath(up.DirPath)
	if err != nil {
		return nil, err
	}
	return s.walkDirsTx(r, tx, up.AccountID, up.FolderID, root, segs, up.Parents, p.ID)
}

// ---- reading, deleting ----

// handleHeadUpload reports how far an upload got, for resuming. Only its creator may ask.

// handleDeleteUpload terminates an upload: its row and its file go at once. It needs write on the
// folder, and waits its turn behind a piece in progress.

// uploadSlot is the PATCH slot of one upload while a request holds it.
type uploadSlot struct {
	stop     func()        // makes the holder's pending body read fail
	released chan struct{} // closed when the holder gives the slot back
	// lastByte is the time the holder last took a body byte, as Unix nanoseconds. The holder's start
	// time counts as its first byte, so a holder that has sent nothing has a defined age.
	lastByte atomic.Int64
}

// sawByte records that the holder has just taken a body byte.
func (u *uploadSlot) sawByte() { u.lastByte.Store(time.Now().UnixNano()) }

// stalled reports whether the holder has taken no body byte for at least stall.
func (u *uploadSlot) stalled(stall time.Duration) bool {
	return time.Since(time.Unix(0, u.lastByte.Load())) >= stall
}

// slotBody updates its slot's last-byte time as the holder reads its request body, so a newcomer can
// tell a live piece from a half-open connection.
type slotBody struct {
	r    io.ReadCloser
	slot *uploadSlot
}

func (b *slotBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.slot.sawByte()
	}
	return n, err
}

func (b *slotBody) Close() error { return b.r.Close() }

// takeUploadSlot takes the slot of an upload for the request that owns w. A slot held by a request
// that has stopped sending (a half-open connection, say) is asked to stop, and this request waits up
// to uploadSlotWait for it to let go. Only a holder that has sent no body byte for uploadSlotStall is
// stopped: a newcomer whose bytes are still moving holds a live piece, not a dead request. The stall
// is re-checked on every pass, since a holder can stall after this request arrives. A holder that
// does not let go in time keeps the slot, and this request gets busy (409 locked). The returned slot
// and func let the caller record its body and give the slot back.
func (s *Server) takeUploadSlot(w http.ResponseWriter, uplID string) (*uploadSlot, func(), error) {
	deadline := time.Now().Add(s.uploadSlotWait)
	for {
		s.uploadSlotMu.Lock()
		cur := s.uploadSlots[uplID]
		if cur == nil {
			me := &uploadSlot{released: make(chan struct{})}
			me.sawByte()
			// Setting a read deadline in the past fails the holder's body read at once, which is what
			// stops a request whose client has vanished without closing the connection.
			me.stop = func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()) }
			s.uploadSlots[uplID] = me
			s.uploadSlotMu.Unlock()
			return me, func() {
				s.uploadSlotMu.Lock()
				if s.uploadSlots[uplID] == me {
					delete(s.uploadSlots, uplID)
				}
				s.uploadSlotMu.Unlock()
				close(me.released)
			}, nil
		}
		stalled := cur.stalled(s.uploadSlotStall)
		s.uploadSlotMu.Unlock()
		if stalled {
			cur.stop()
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return nil, nil, busyError()
		}
		// Wait for a release or the next stall check, whichever comes first, so a holder that stalls
		// after this request arrives is still stopped within uploadSlotWait.
		timer := time.NewTimer(min(wait, s.uploadSlotStall))
		select {
		case <-cur.released:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// uploadSlotHeld reports whether a request holds the PATCH slot of the upload right now. The sweep leaves such an
// upload alone, so a piece that is slow to arrive is not swept under its sender.
func (s *Server) uploadSlotHeld(uplID string) bool {
	s.uploadSlotMu.Lock()
	defer s.uploadSlotMu.Unlock()
	return s.uploadSlots[uplID] != nil
}

func busyError() error {
	return apierr.New(apierr.Locked, "another request is writing this upload; retry after it finishes")
}

// uploadOffsetMismatch is the refusal of a piece whose Upload-Offset is not the upload's durable offset.
func uploadOffsetMismatch(offset, durable int64) error {
	return apierr.Newf(apierr.UploadOffsetMismatch, "Upload-Offset is %d; the upload is at %d", offset, durable).
		With("offset", durable)
}

// diskUsable is the disk space uploads may still be promised: the free space of the data directory
// less storage.min_free. ok is false where free space cannot be read, and then no disk check is made.
func (s *Server) diskUsable() (usable int64, ok bool, err error) {
	free, err := s.freeBytes(s.cfg.DataDir)
	if errors.Is(err, fsutil.ErrUnsupported) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, apierr.Wrap(apierr.Internal, "the free disk space could not be read", err)
	}
	return max(0, int64(free)-int64(s.settings().Storage.MinFree)), true, nil
}

// overShare tells which of the given accounts are near or over their share of the disk: unwritten plus held bytes above
// 90% of the share. The value is the bytes above that line. An account that holds nothing beyond its usage is never
// listed. Where the disk cannot be read it answers nothing, so no early relief happens.
func (s *Server) overShare(ctx context.Context, accounts []string) (map[string]int64, error) {
	usable, ok, err := s.diskUsable()
	if err != nil || !ok {
		return nil, nil
	}
	share := usable * int64(s.cfg.Upload.MaxDiskSharePercent) / 100
	out := map[string]int64{}
	for _, acc := range accounts {
		h, err := s.store.HeldBytes(ctx, acc)
		if err != nil {
			return nil, err
		}
		if h <= 0 {
			continue
		}
		mine, _, err := s.store.UnwrittenBytes(ctx, acc)
		if err != nil {
			return nil, err
		}
		if excess := mine + h - share*90/100; excess > 0 {
			out[acc] = excess
		}
	}
	return out, nil
}

// checkDisk refuses uploads the disk cannot hold. mine is the unwritten bytes of the caller's
// account and total those of every account; held is the bytes the account keeps on disk beyond its usage (purged or
// replaced content waiting out blobs.delete_grace, import archives), which count against its share; usable is from
// diskUsable. Two rules:
//
//   - the whole pool, total, must fit in usable: the disk must hold what every open upload still
//     has to write (install-wide);
//   - when creating, mine plus held must stay within upload.max_disk_share_percent of usable, so that no one
//     account can take the whole pool and refuse every other account's uploads, and purging and uploading again
//     cannot fill the disk.
//
// Each refusal is storage_full, with details.scope "server" or "account".
func (s *Server) checkDisk(usable, mine, held, total int64, creating bool) error {
	if total > usable {
		return apierr.New(apierr.StorageFull, "the server's disk does not have room for this upload").
			With("required_bytes", total).With("available_bytes", usable).With("scope", "server").With("reason", "disk")
	}
	if creating {
		share := usable * int64(s.cfg.Upload.MaxDiskSharePercent) / 100
		if mine+held > share {
			e := apierr.New(apierr.StorageFull, "this account already holds its share of the disk for uploads").
				With("required_bytes", mine+held).With("available_bytes", share).With("scope", "account")
			if held > 0 {
				e = e.With("held_bytes", held)
			}
			return e
		}
	}
	return nil
}

// checkDiskNow is the install-wide disk check for a piece. It reads the counts outside a transaction;
// a piece adds no unwritten bytes, so only the install-wide rule applies.
func (s *Server) checkDiskNow(ctx context.Context, accountID string, size int64) error {
	usable, ok, err := s.diskUsable()
	if err != nil || !ok {
		return err
	}
	mine, total, err := s.store.UnwrittenBytes(ctx, accountID)
	if err != nil {
		return err
	}
	// The bytes about to be written count too, so a single entry larger than the usable space is refused before any byte
	// of it is written.
	return s.checkDisk(usable, mine, 0, total+size, false)
}

// checkDiskTx is checkDiskNow inside a write: the unwritten bytes are read through tx, so the check and the reservation
// it allows see the same totals (decision 120). size is the full reservation the write is about to take. inFlight is the
// bytes of one-request pieces still arriving, which hold the disk in memory, not in the database; a caller
// that passes it holds the flight lock across the write. When heldBytes is supplied, the account's share must
// cover the new reservation, its unwritten bytes and the held bytes returned by the caller.
func (s *Server) checkDiskTx(ctx context.Context, tx *store.Tx, accountID string, size, inFlight int64,
	heldBytes func() (int64, error)) error {
	usable, ok, err := s.diskUsable()
	if err != nil || !ok {
		return err
	}
	mine, total, err := tx.UnwrittenBytes(ctx, accountID)
	if err != nil {
		return err
	}
	if heldBytes == nil {
		return s.checkDisk(usable, mine, 0, total+size+inFlight, false)
	}
	held, err := heldBytes()
	if err != nil {
		return err
	}
	return s.checkDisk(usable, mine+size, held, total+size+inFlight, true)
}

// reserveTx reserves an upload's declared length, inside tx, the transaction that inserted it: the
// disk must hold the account's share and the whole pool, and the account's quota (or its reservation
// cap) must allow the length. A refusal rolls the whole creation back. A drop upload reserves nothing
// here: it holds the bytes it receives, as they arrive (see recordPiece).
func (s *Server) reserveTx(ctx context.Context, tx *store.Tx, p *auth.Principal, up *store.Upload) error {
	if up.VisitorID != "" {
		return nil
	}
	usable, ok, err := s.diskUsable()
	if err != nil {
		return err
	}
	if ok {
		mine, total, err := tx.UnwrittenBytes(ctx, up.AccountID)
		if err != nil {
			return err
		}
		held, err := tx.HeldBytes(ctx, up.AccountID)
		if err != nil {
			return err
		}
		if err := s.checkDisk(usable, mine, held, total, true); err != nil {
			return err
		}
	}
	if up.Purpose == store.UploadPurposeImport {
		// An archive is reserved against the quota like any upload, until its import holds it. A user holds a
		// limited number of them, so an unclaimed archive cannot pile up.
		n, err := tx.CountArchiveUploads(ctx, up.AccountID, p.ID)
		if err != nil {
			return err
		}
		if n > s.cfg.Imports.MaxArchiveUploadsPerUser {
			return apierr.New(apierr.Conflict, "too many import archives are waiting; start or cancel an import first").
				With("reason", "too_many_archives")
		}
	}
	return s.applyUsage(ctx, tx, p, up.AccountID, store.FolderChange{FolderID: up.FolderID,
		Change: store.UsageChange{Reserved: up.Length}})
}

// uploadPurpose is the purpose an upload's metadata asks for: an archive for an import, or nothing.
func uploadPurpose(meta map[string]string) string {
	if meta["kind"] == store.UploadPurposeImport {
		return store.UploadPurposeImport
	}
	return ""
}

// importUploadTarget is the target of an archive upload for an import: the caller's own folder, where the upload's row
// lives until the import takes it. Only a signed-in user may upload an archive, and only while imports are on for the
// account. The name is kept for the record; the archive never becomes a node, so no clash is settled here.
func (s *Server) importUploadTarget(ctx context.Context, p *auth.Principal, meta map[string]string) (*uploadTarget, error) {
	if err := importCaller(p); err != nil {
		return nil, err
	}
	if !s.cfg.Imports.Enabled || !s.cfg.Imports.Archive.Enabled {
		return nil, apierr.New(apierr.Forbidden, "archive imports are turned off on this server")
	}
	on, err := s.store.ImportSwitchOn(ctx, p.AccountID)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, apierr.New(apierr.Forbidden, "archive imports are turned off for this account").With("reason", "account_off")
	}
	folder, err := s.store.PersonalFolder(ctx, p.AccountID, p.UserID)
	if err != nil {
		return nil, apierr.New(apierr.Forbidden, "the caller has no personal folder to hold the archive")
	}
	nameIn, ok := meta["name"]
	if !ok {
		nameIn = meta["filename"]
	}
	if nameIn == "" {
		nameIn = "archive"
	}
	name, key, err := names.Clean(nameIn)
	if err != nil {
		return nil, err
	}
	return &uploadTarget{folder: folder.ID, name: name, nameKey: key, onConflict: "rename"}, nil
}

// handleCreateUpload starts an upload (tus creation). The body may carry the first piece
// (creation-with-upload). The caller needs write on the target folder, and may hold only so many
// unfinished uploads.
func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) error {
	if err := tusVersionOK(w, r); err != nil {
		return err
	}
	length, err := parseDecimal("Upload-Length", r.Header.Get("Upload-Length"))
	if err != nil {
		return apierr.New(apierr.InvalidRequest, "Upload-Length is required; deferred lengths are not supported")
	}
	if maxFile := int64(s.settings().Upload.MaxFileSize); length > maxFile {
		return apierr.Newf(apierr.TooLarge, "a file may be at most %d bytes", maxFile).With("limit_bytes", maxFile)
	}
	meta, err := parseUploadMetadata(r.Header.Get("Upload-Metadata"))
	if err != nil {
		return err
	}
	p := principalOf(r)
	ctx := r.Context()
	// A drop link's visitor is charged its own limits, before any read of the database. Its uploads are not
	// charged to the generic per-caller limit, which would trip before the drop limits and hide their answer.
	if isDrop(p) {
		if err := s.chargeAll(append(s.addressCharges("drop.ip", r), charge{"drop.link", p.ID})...); err != nil {
			return err
		}
	}
	// An import archive is a signed-in user's: a drop-link visitor or a key cannot send one.
	if meta["kind"] == store.UploadPurposeImport {
		if err := importCaller(p); err != nil {
			return err
		}
	}
	var (
		tgt   *uploadTarget
		state *store.ShareLinkState
	)
	if isDrop(p) {
		tgt, state, err = s.dropTarget(ctx, p, meta)
	} else if meta["kind"] == store.UploadPurposeImport {
		tgt, err = s.importUploadTarget(ctx, p, meta)
	} else {
		tgt, err = readTarget(meta)
	}
	if err != nil {
		return err
	}
	if _, hasIfMatch := meta["if_match"]; hasIfMatch && (isDrop(p) || meta["kind"] == store.UploadPurposeImport) {
		return apierr.New(apierr.InvalidRequest, "if_match needs on_conflict replace")
	}
	sum, err := parseChecksum(r.Header.Get("Upload-Checksum"))
	if err != nil {
		return err
	}
	var uploader struct{ name, email string }
	if isDrop(p) {
		if uploader.name, uploader.email, err = uploaderFields(meta, state.Link.AskName); err != nil {
			return err
		}
	}
	withBody := isUploadBody(r)
	if withBody {
		if off := r.Header.Get("Upload-Offset"); off != "" && off != "0" {
			return apierr.New(apierr.InvalidRequest, "a creation with a body starts at Upload-Offset 0")
		}
		if err := checkPieceSize(r.ContentLength, length, int64(s.settings().Upload.MaxChunkSize)); err != nil {
			return err
		}
	}
	if !isDrop(p) {
		if err := s.rateLimit("upload.create", string(p.Kind)+":"+p.ID); err != nil {
			return err
		}
	}
	now := store.Now()
	up := &store.Upload{ID: id.New("upl"), AccountID: p.AccountID, FolderID: tgt.folder,
		ParentID: tgt.parent, DirPath: tgt.dirPath, Parents: tgt.parents, Name: tgt.name, NameKey: tgt.nameKey,
		OnConflict: tgt.onConflict, IfMatch: tgt.ifMatch, MimeType: mimeOf(tgt.mime, tgt.name), SHA256: tgt.sha, Length: length,
		BlobID: id.New("blb"), CreatedBy: p.ID, CreatedKind: string(p.Kind), CreatedAt: now, UpdatedAt: now,
		ExpiresAt: s.uploadDeadline(now, now), UploaderName: uploader.name, UploaderEmail: uploader.email,
		Purpose: uploadPurpose(meta)}
	if isDrop(p) {
		up.VisitorID = p.Link.VisitorID
	}
	up.ExpiresAt = s.uploadDeadlineFor(up, now)
	if err := uploadAccess(ctx, s.store, p, up, store.RoleContributor); err != nil {
		return err
	}

	// Checked before anything is written: the directory and a name already taken (fail).
	dir, err := s.uploadDirNow(r, up)
	if err != nil {
		return err
	}
	if dir != nil && up.OnConflict == "fail" {
		if taken, err := nameTakenBy(s.store.Child(ctx, up.AccountID, dir.ID, up.NameKey)); err != nil {
			return err
		} else if taken != nil {
			return nameConflict(taken)
		}
	}
	if err := s.blobs.CreateUpload(up.AccountID, up.ID); err != nil {
		return apierr.Wrap(apierr.Internal, "the upload file could not be created", err)
	}
	// The disk, the quota and the reservation are checked in the transaction that inserts the upload,
	// so two creations cannot both pass on the same space.
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		if err := uploadAccess(ctx, tx, p, up, store.RoleContributor); err != nil {
			return err
		}
		if isDrop(p) {
			// The link's own cap, across its visitors, in place of the caller's.
			if n, err := tx.CountOpenUploads(ctx, up.AccountID, p.ID, string(p.Kind)); err != nil {
				return err
			} else if n >= dropMaxOpen {
				return tooManyUploads("link", dropMaxOpen)
			}
			// A visitor ID costs one request to mint, so the link's cap alone is not enough: each visitor has its own.
			if n, err := tx.CountOpenUploadsByVisitor(ctx, up.AccountID, p.ID, string(p.Kind), up.VisitorID); err != nil {
				return err
			} else if n >= dropMaxOpenPerVisitor {
				return tooManyUploads("visitor", dropMaxOpenPerVisitor)
			}
		} else if n, err := tx.CountOpenUploads(ctx, up.AccountID, p.ID, string(p.Kind)); err != nil {
			return err
		} else if n >= s.cfg.Upload.MaxOpenPerPrincipal {
			return tooManyUploads("caller", s.cfg.Upload.MaxOpenPerPrincipal)
		}
		if n, err := tx.CountAccountUploads(ctx, up.AccountID); err != nil {
			return err
		} else if n >= s.cfg.Upload.MaxOpenPerAccount {
			return tooManyUploads("account", s.cfg.Upload.MaxOpenPerAccount)
		}
		// The directory's folder is read here, in the transaction that writes the row: a move since the check above
		// must not leave the upload in the folder the directory left. Such a creation is refused, as a missing
		// directory is, so no row is written that could never complete.
		if up.ParentID != "" {
			parent, err := tx.Node(ctx, up.AccountID, up.ParentID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && parent.FolderID != up.FolderID) {
				return notFound("parent")
			}
			if err != nil {
				return err
			}
		}
		if err := tx.InsertUpload(ctx, up); err != nil {
			return err
		}
		if err := s.reserveTx(ctx, tx, p, up); err != nil {
			return err
		}
		details := map[string]any{"folder": up.FolderID, "name": up.Name, "length": up.Length}
		if isDrop(p) {
			details["via"] = "share_link"
		}
		return tx.InsertAudit(ctx, s.auditEntry(r, up.AccountID, "upload.create", up.ID, details, up.FolderID))
	})
	if err != nil {
		s.discardUploadFile(up)
		return err
	}

	if withBody {
		slot, release, err := s.takeUploadSlot(w, up.ID) // the upload is new, so this never waits
		if err != nil {
			return s.dropFailedCreation(r, p, up, err)
		}
		r.Body = &slotBody{r: r.Body, slot: slot}
		err = s.appendChunk(w, r, p, up, sum)
		release()
		if err != nil {
			return s.dropFailedCreation(r, p, up, dropRefusal(p, err))
		}
	}
	if up.DurableOffset == up.Length && up.Purpose != store.UploadPurposeImport {
		node, err := s.completeUpload(r, p, up, nil)
		if err != nil {
			// The upload stays while it waits for a name; the reply names it, and Location says where.
			markAwaiting(w, up, err)
			return err
		}
		if !isDrop(p) {
			// A visitor is not told the new node's ID: the link's creator sees the file, not the visitor.
			w.Header().Set(nodeHeader, node.ID)
			w.Header().Set(nodeETagHeader, nodeETag(node))
		}
	}
	h := w.Header()
	h.Set("Location", s.cfg.PublicURL+"/api/v1/uploads/"+up.ID)
	h.Set("Upload-Offset", strconv.FormatInt(up.DurableOffset, 10))
	h.Set("Upload-Expires", up.ExpiresAt.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusCreated)
	return nil
}

// dropFailedCreation removes an upload whose creation-with-upload failed before completing: the
// client got no Location for it, so nothing else refers to it. It returns the error to send.
func (s *Server) dropFailedCreation(r *http.Request, p *auth.Principal, up *store.Upload, cause error) error {
	err := s.store.Write(context.WithoutCancel(r.Context()), func(tx *store.Tx) error {
		return s.removeUploadTx(r, tx, up, "creation failed")
	})
	if err != nil {
		s.log.Warn("cannot drop a failed upload", "upload", up.ID, "error", err)
	}
	s.discardUploadFile(up)
	return cause
}

// tooManyUploads is the refusal for an open-upload cap.
func tooManyUploads(scope string, limit int) error {
	return apierr.Newf(apierr.TooManyUploads, "this %s holds the most unfinished uploads it may (%d); finish or delete some",
		scope, limit).With("scope", scope).With("limit", limit)
}

// removeUploadTx deletes an upload's row, in a transaction, with its audit entry. Its files are
// removed by discardUploadFile once the transaction has committed.
func (s *Server) removeUploadTx(r *http.Request, tx *store.Tx, up *store.Upload, reason string) error {
	if err := tx.DeleteUpload(r.Context(), up.AccountID, up.ID); errors.Is(err, store.ErrNotFound) {
		return notFound("upload")
	} else if err != nil {
		return err
	}
	return tx.InsertAudit(r.Context(), s.auditEntry(r, up.AccountID, "upload.delete", up.ID,
		map[string]any{"reason": reason, "length": up.Length, "durable_offset": up.DurableOffset}, up.FolderID))
}

// discardUploadFile removes an upload's file and any blob a completion moved into blobs/ without
// committing it. Call it only after the upload's row has been deleted in a committed transaction:
// then no commit can still turn that blob into a file a node refers to.
func (s *Server) discardUploadFile(up *store.Upload) {
	if err := s.blobs.RemoveUpload(up.AccountID, up.ID); err != nil {
		s.log.Warn("cannot remove an upload file", "upload", up.ID, "error", err)
	}
	if err := s.blobs.Remove(up.AccountID, up.BlobID); err != nil {
		s.log.Warn("cannot remove an uncommitted blob", "blob", up.BlobID, "error", err)
	}
}

// awaitingState is the Selfcloud-Upload-State of an upload whose bytes are all in, waiting for a name.
const awaitingState = "awaiting_commit"

// completedState is the Selfcloud-Upload-State of a finished upload, answered only to a HEAD that carries completedHeader.
const completedState = "completed"

// markAwaiting adds the headers that let a client find an upload waiting for a name: its URL and its
// state. It does nothing for other errors.
func markAwaiting(w http.ResponseWriter, up *store.Upload, err error) {
	if apierr.From(err).Details["state"] != awaitingState {
		return
	}
	w.Header().Set("Location", "/api/v1/uploads/"+up.ID)
	w.Header().Set(stateHeader, awaitingState)
}

// appendChunk streams the request body into the upload at its durable offset, then syncs and
// records the new offset. A body that stops early keeps the bytes that arrived, synced and recorded,
// and the error is returned, unless the piece carries a checksum: then it cannot be verified, so it
// is dropped. A piece that fails its checksum or its limits is also dropped, so nothing is appended.
// The caller holds the upload's PATCH slot.
func (s *Server) appendChunk(w http.ResponseWriter, r *http.Request, p *auth.Principal, up *store.Upload, sum *chunkSum) error {
	ctx := r.Context()
	start := up.DurableOffset
	remaining := up.Length - start
	// The piece size is read once, so the check and the cap below agree even if the settings change meanwhile.
	maxChunk := int64(s.settings().Upload.MaxChunkSize)
	if err := checkPieceSize(r.ContentLength, remaining, maxChunk); err != nil {
		return err
	}
	chunkCap := min(maxChunk, remaining)
	// The piece's bytes are already in the reservation the disk check counts, so none are added. A drop upload
	// reserves nothing ahead, so its piece must fit the disk and the quota now, for the bytes it brings.
	if isDrop(p) {
		release, err := s.admitDropPiece(ctx, up, pieceBytes(r, chunkCap))
		if err != nil {
			return err
		}
		defer release()
	} else if err := s.checkDiskNow(ctx, up.AccountID, 0); err != nil {
		return err
	}
	h, err := restoreHash(up.HashState, start)
	if err != nil {
		return apierr.Wrap(apierr.Internal, "the upload's state is damaged", err)
	}
	f, err := s.openUploadFile(up)
	if err != nil {
		return err
	}
	defer f.Close()
	// Bytes past the durable offset came from a crash or a refused piece: they are not part of the
	// upload. A file shorter than the offset has lost data.
	st, err := f.Stat()
	if err != nil {
		return apierr.Wrap(apierr.Internal, "the upload's file could not be read", err)
	}
	if st.Size() < start {
		return apierr.New(apierr.Internal, "the upload's file is shorter than its recorded offset")
	}
	if st.Size() > start {
		if err := f.Truncate(start); err != nil {
			return apierr.Wrap(apierr.Internal, "the upload's file could not be trimmed", err)
		}
	}

	s.setBodyDeadline(w, r, maxChunk)
	cw := &chunkWriter{f: f, off: start, h: h}
	if sum != nil {
		cw.ch = sum.newHash()
	}
	buf := uploadBufs.Get().(*[]byte)
	defer uploadBufs.Put(buf)
	_, copyErr := io.CopyBuffer(cw, io.LimitReader(r.Body, chunkCap), *buf)
	if s.afterPieceWrite != nil {
		s.afterPieceWrite(up.ID)
	}

	// A body longer than the cap is refused, not cut short.
	if copyErr == nil && cw.off-start == chunkCap {
		var one [1]byte
		m, perr := io.ReadFull(r.Body, one[:])
		switch {
		case m == 1:
			_ = f.Truncate(start) // a failed truncate is repaired before the next piece
			if maxChunk <= remaining {
				return chunkTooLarge(maxChunk)
			}
			return tooLargeUpload(remaining)
		case perr != io.EOF:
			copyErr = perr
		}
	}
	if copyErr != nil && sum != nil {
		// Cut short, so the checksum cannot be checked: the piece is dropped whole.
		_ = f.Truncate(start) // a failed truncate is repaired before the next piece
		return apierr.Wrap(apierr.InvalidRequest, "the request body was cut short; the piece is dropped, send it again", copyErr)
	}
	if copyErr == nil && sum != nil && !bytes.Equal(cw.ch.Sum(nil), sum.digest) {
		_ = f.Truncate(start) // a failed truncate is repaired before the next piece
		return apierr.New(apierr.ChecksumMismatch, "the piece does not match its Upload-Checksum; send it again").
			With("offset", start)
	}

	if got := cw.off - start; got > 0 {
		state, err := marshalHash(cw.h)
		if err != nil {
			return apierr.Wrap(apierr.Internal, "the hash state could not be saved", err)
		}
		recorded := *up
		recorded.DurableOffset = cw.off
		expires := s.uploadDeadlineFor(&recorded, store.Now())
		if err := s.recordPiece(ctx, p, up, f, start, cw.off, state, expires); err != nil {
			_ = f.Truncate(start) // a failed truncate is repaired before the next piece
			return dropRefusal(p, err)
		}
	}
	if copyErr != nil {
		return apierr.Wrap(apierr.InvalidRequest, "the request body could not be read", copyErr)
	}
	return nil
}

// openUploadFile opens an upload's file for a piece. A file missing while nothing is recorded yet
// (the offset is 0) is made again, since no byte is lost. Missing after that is an internal fault.
func (s *Server) openUploadFile(up *store.Upload) (*os.File, error) {
	f, err := s.blobs.OpenUpload(up.AccountID, up.ID)
	if errors.Is(err, fs.ErrNotExist) && up.DurableOffset == 0 {
		if err := s.blobs.CreateUpload(up.AccountID, up.ID); err != nil {
			return nil, apierr.Wrap(apierr.Internal, "the upload's file could not be made again", err)
		}
		f, err = s.blobs.OpenUpload(up.AccountID, up.ID)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, apierr.New(apierr.Internal, "the upload's file is missing")
	}
	if err != nil {
		return nil, apierr.Wrap(apierr.Internal, "the upload's file could not be opened", err)
	}
	return f, nil
}

// handlePatchUpload appends a piece (tus PATCH). It answers 204 with the new Upload-Offset. A piece
// that completes the upload also completes the file; the new node's ID comes back in a header. A
// piece that completes an upload whose name is taken answers 409 conflict and leaves it waiting for
// a name (see handleCommitUpload).
func (s *Server) handlePatchUpload(w http.ResponseWriter, r *http.Request) error {
	if err := tusVersionOK(w, r); err != nil {
		return err
	}
	if !isUploadBody(r) {
		return apierr.Newf(apierr.UnsupportedMedia, "the body must be %s", uploadBodyType)
	}
	offset, err := parseDecimal("Upload-Offset", r.Header.Get("Upload-Offset"))
	if err != nil {
		return err
	}
	sum, err := parseChecksum(r.Header.Get("Upload-Checksum"))
	if err != nil {
		return err
	}
	p := principalOf(r)
	uplID := r.PathValue("upl")
	// Read the upload before taking its slot: a stale request at an older offset must not stop the
	// piece that is going on now, so it is refused here and never touches the slot.
	up, err := s.ownedUpload(r, p, uplID)
	if err != nil {
		return err
	}
	if offset != up.DurableOffset {
		return uploadOffsetMismatch(offset, up.DurableOffset)
	}
	slot, release, err := s.takeUploadSlot(w, uplID)
	if err != nil {
		return err
	}
	defer release()
	r.Body = &slotBody{r: r.Body, slot: slot}
	// Read again under the slot: a piece that ran before us may have moved the offset.
	up, err = s.ownedUpload(r, p, uplID)
	if err != nil {
		return err
	}
	if err := uploadAccess(r.Context(), s.store, p, up, store.RoleContributor); err != nil {
		return s.dropEnded(r, p, up, err)
	}
	if offset != up.DurableOffset {
		return uploadOffsetMismatch(offset, up.DurableOffset)
	}
	if up.DurableOffset < up.Length {
		if err := s.appendChunk(w, r, p, up, sum); err != nil {
			return s.dropEnded(r, p, up, dropRefusal(p, err))
		}
	} else if r.ContentLength > 0 {
		return tooLargeUpload(0)
	}
	if up.DurableOffset == up.Length && up.Purpose != store.UploadPurposeImport {
		node, err := s.completeUpload(r, p, up, nil)
		if err != nil {
			markAwaiting(w, up, err)
			return s.dropEnded(r, p, up, err)
		}
		if !isDrop(p) {
			// A visitor is not told the new node's ID: the link's creator sees the file, not the visitor.
			w.Header().Set(nodeHeader, node.ID)
			w.Header().Set(nodeETagHeader, nodeETag(node))
		}
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(up.DurableOffset, 10))
	w.Header().Set("Upload-Expires", up.ExpiresAt.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- completing ----

// completionTimeout bounds a completion's transaction. It runs on a context detached from the
// request, so a client that disconnects at the last byte does not roll back finished work.
const completionTimeout = 30 * time.Second

// completeUpload turns a finished upload into a file. It checks the whole-file SHA-256 if the client
// gave one, then in one transaction: re-checks access on the folder the row names, settles the name,
// records the blob, creates or replaces the node, updates usage, audits, deletes the upload row, and
// only then moves the file into blobs/ (the last step, so a failure before it leaves nothing behind).
// A name taken under fail leaves the upload waiting for a name: it answers conflict with
// details.state "awaiting_commit", and nothing moves. override, when set, is a new target for the
// upload (a commit); it is saved in the same transaction.
func (s *Server) completeUpload(r *http.Request, p *auth.Principal, up *store.Upload, override *uploadTarget) (*store.Node, error) {
	// Every completion path comes here (creation, PATCH, commit). An import archive is never a file: it becomes one only
	// as the import's source (decision 92), so a commit of it is refused and nothing is made.
	if up.Purpose == store.UploadPurposeImport {
		return nil, apierr.New(apierr.Conflict, "an import archive is not a file").With("reason", "import_archive")
	}
	h, err := restoreHash(up.HashState, up.Length)
	if err != nil {
		return nil, apierr.Wrap(apierr.Internal, "the upload's state is damaged", err)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if up.SHA256 != "" && digest != up.SHA256 {
		// The contents cannot be fixed in place, so the upload is dropped and must start again.
		s.dropCompleted(r, p, up, "checksum mismatch")
		return nil, apierr.New(apierr.ChecksumMismatch, "the file does not match the SHA-256 given at creation; the upload was dropped").
			With("expected", up.SHA256).With("actual", digest)
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), completionTimeout)
	defer cancel()
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Upload(ctx, up.AccountID, up.ID)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("upload")
		}
		if err != nil {
			return err
		}
		if cur.DurableOffset != cur.Length {
			return apierr.New(apierr.UploadOffsetMismatch, "the upload is not complete")
		}
		if override != nil {
			cur.ParentID, cur.DirPath, cur.Parents = override.parent, override.dirPath, override.parents
			cur.Name, cur.NameKey, cur.OnConflict = override.name, override.nameKey, override.onConflict
			cur.IfMatch = override.ifMatch
			cur.UpdatedAt = store.Now()
			if err := tx.UpdateUploadTarget(ctx, cur); err != nil {
				return storeNameErr(err)
			}
		}
		// Everything below uses the folder the row names, which is the one checked here.
		if err := uploadAccess(ctx, tx, p, cur, store.RoleContributor); err != nil {
			return err
		}
		parent, err := s.uploadParentTx(r, tx, p, cur)
		if err != nil {
			return err
		}
		plan := &transferPlan{folderID: cur.FolderID, parent: parent, name: cur.Name, key: cur.NameKey}
		taken, err := nameTakenBy(tx.Child(ctx, cur.AccountID, parent.ID, cur.NameKey))
		if err != nil {
			return err
		}
		if cur.OnConflict == "replace" && cur.IfMatch != "" && (taken == nil ||
			(taken.Kind == store.KindFile && nodeETag(taken) != cur.IfMatch)) {
			return apierr.New(apierr.PreconditionFailed, "the file changed since it was read; commit the upload under another name").
				With("upload_id", cur.ID).With("state", awaitingState)
		}
		if taken != nil {
			if cur.OnConflict == "fail" {
				return apierr.New(apierr.Conflict, "a file or folder with this name already exists here; "+
					"commit the upload under another name").With("upload_id", cur.ID).With("state", awaitingState)
			}
			if err := applyConflict(ctx, tx, plan, taken, cur.OnConflict, store.KindFile, ""); err != nil {
				return err
			}
			if err := requireReplaceRole(ctx, tx, p, plan); err != nil {
				return err
			}
		}
		now := store.Now()
		if err := tx.InsertBlob(ctx, &store.Blob{ID: cur.BlobID, AccountID: cur.AccountID, Size: cur.Length,
			SHA256: digest, State: store.BlobLive, CreatedAt: now}); err != nil {
			return err
		}
		var action string
		var delta, files int64
		if plan.replaced != nil {
			n := plan.replaced
			prev := n.Size
			// The replaced content is kept as a version. Its new content counts in full, and the
			// reservation taken at creation already checked it against the quota. Below, DeleteUpload
			// releases that reservation and the usage takes the bytes, so the net change is zero.
			delta = cur.Length
			if err := s.keepVersion(ctx, tx, n, p.ID, now, true); err != nil {
				return err
			}
			n.BlobID, n.Size, n.MimeType, n.ETag, n.SHA256 = cur.BlobID, cur.Length, cur.MimeType, newETag(), digest
			n.ContentTag = store.NewContentTag()
			n.ModifiedAt, n.ModifiedBy = now, p.ID
			if err := tx.UpdateNode(ctx, n); err != nil {
				return storeNameErr(err)
			}
			out, action = n, "node.write"
			if err := tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, action, n.ID,
				map[string]any{"size": cur.Length, "previous_size": prev, "upload": cur.ID}, cur.FolderID)); err != nil {
				return err
			}
		} else {
			n := &store.Node{ID: id.New("nod"), AccountID: cur.AccountID, FolderID: cur.FolderID, ParentID: parent.ID,
				Name: plan.name, NameKey: plan.key, Kind: store.KindFile, Size: cur.Length, MimeType: cur.MimeType,
				BlobID: cur.BlobID, ETag: newETag(), SHA256: digest, CreatedAt: now, ModifiedAt: now,
				CreatedBy: p.ID, ModifiedBy: p.ID}
			details := map[string]any{"kind": store.KindFile, "name": n.Name, "parent": parent.ID, "size": cur.Length,
				"upload": cur.ID}
			link, dropLink := (*store.ShareLink)(nil), isDrop(p)
			if dropLink {
				// A file a visitor sent belongs to the link's creator, as a file the creator made would; an account key
				// creator owns it as the key does. The visitor's name and email are recorded, not verified.
				if link, err = tx.ShareLink(ctx, cur.AccountID, p.ID); err != nil {
					return err
				}
				// The owner the store gives the node on insert: a personal folder's user, else the link's creator.
				f, err := tx.Folder(ctx, cur.AccountID, cur.FolderID)
				if err != nil {
					return err
				}
				n.OwnerID = dropNodeOwner(f, link.CreatedBy)
				details["via"] = "share_link"
				details["uploader_name"], details["uploader_email"] = cur.UploaderName, cur.UploaderEmail
			}
			if err := tx.InsertNode(ctx, n); err != nil {
				return storeNameErr(err)
			}
			out, action, delta, files = n, "node.create", cur.Length, 1
			if err := tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, action, n.ID, details, cur.FolderID)); err != nil {
				return err
			}
			if dropLink && link.Notify {
				if err := tx.AddDropFile(ctx, cur.AccountID, link.ID); err != nil {
					return err
				}
			}
		}
		// Completion turns the reservation into usage, for a new file and for a replacement alike: DeleteUpload
		// releases the reservation and the usage takes the bytes in the same transaction. Nothing is checked
		// against the quota here. The reservation was checked when the upload was created, so a quota lowered
		// while the upload was going does not strand a file that has been written in full.
		// The upload reports the file it made or replaced. The audit entry above reports the file itself.
		if err := tx.EmitEvent(ctx, cur.AccountID, "upload.completed", now,
			webhook.UploadCompleted{UploadID: cur.ID, File: store.FileEvent(out)}); err != nil {
			return err
		}
		// A user who completes an upload has edited the file (replaced or created). Drop visitors record nothing.
		if err := noteEdit(ctx, tx, p, cur.AccountID, out.ID); err != nil {
			return err
		}
		// The upload's record outlives the row for as long as the row would have lived, so a client that missed this
		// answer can still learn which file it made.
		if err := tx.InsertCompletedUpload(ctx, &store.CompletedUpload{ID: cur.ID, AccountID: cur.AccountID, NodeID: out.ID,
			NodeETag: out.ETag, CreatedBy: cur.CreatedBy, CreatedKind: cur.CreatedKind, VisitorID: cur.VisitorID,
			Length: cur.Length, CompletedAt: now, ExpiresAt: s.uploadDeadlineFor(cur, now)}); err != nil {
			return err
		}
		if err := tx.DeleteUpload(ctx, cur.AccountID, cur.ID); err != nil {
			return err
		}
		if err := tx.AdjustUsage(ctx, cur.AccountID, cur.FolderID, store.UsageChange{Bytes: delta, Files: files}); err != nil {
			return err
		}
		// The last step before commit: the file moves only once every check and insert has passed.
		// If the commit fails after this, the file is in blobs/ with no row, and discardUploadFile
		// removes it when the upload is deleted or expires.
		if err := s.blobs.FinishUpload(cur.AccountID, cur.ID, cur.BlobID); err != nil {
			return apierr.Wrap(apierr.Internal, "the file could not be committed", err)
		}
		if s.beforeCommitUpload != nil {
			return s.beforeCommitUpload()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.queueUploadedAudio(ctx, out)
	return out, nil
}

// dropCompleted deletes a completed upload that cannot be committed, with its audit entry.
func (s *Server) dropCompleted(r *http.Request, p *auth.Principal, up *store.Upload, reason string) {
	err := s.store.Write(context.WithoutCancel(r.Context()), func(tx *store.Tx) error {
		return s.removeUploadTx(r, tx, up, reason)
	})
	if err != nil {
		s.log.Warn("cannot drop an upload", "upload", up.ID, "error", err)
	}
	s.discardUploadFile(up)
}

// handleHeadUpload reports how far an upload got, for resuming. Only its creator may ask. An upload
// whose bytes are all in and that waits for a name says so in Selfcloud-Upload-State.
func (s *Server) handleHeadUpload(w http.ResponseWriter, r *http.Request) error {
	if err := tusVersionOK(w, r); err != nil {
		return err
	}
	p := principalOf(r)
	up, err := s.ownedUpload(r, p, r.PathValue("upl"))
	if err != nil {
		if r.Header.Get(completedHeader) == "1" && apierr.From(err).Code == apierr.NotFound {
			return s.answerCompletedUpload(w, r, p, r.PathValue("upl"), err)
		}
		return err
	}
	if err := uploadAccess(r.Context(), s.store, p, up, store.RoleViewer); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Upload-Offset", strconv.FormatInt(up.DurableOffset, 10))
	h.Set("Upload-Length", strconv.FormatInt(up.Length, 10))
	h.Set("Upload-Expires", up.ExpiresAt.UTC().Format(http.TimeFormat))
	h.Set("Cache-Control", "no-store")
	if up.DurableOffset == up.Length {
		h.Set(stateHeader, awaitingState)
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// answerCompletedUpload answers a HEAD that asked for the completed answer, when there is no live upload: the upload's
// record, if it is the caller's and has not expired, gives 200 with the state completed. The file's ID and the ETag
// its commit made (none for a record made before it was stored) come with it only for a caller that may read the file
// now, and never for a drop visitor. Every miss returns miss, the same not_found as without the header, so an ID
// cannot be probed.
func (s *Server) answerCompletedUpload(w http.ResponseWriter, r *http.Request, p *auth.Principal, uplID string, miss error) error {
	if !id.Valid("upl", uplID) {
		return miss
	}
	c, err := s.store.CompletedUpload(r.Context(), p.AccountID, uplID)
	if errors.Is(err, store.ErrNotFound) {
		return miss
	}
	if err != nil {
		return err
	}
	if !uploadMadeBy(p, c.CreatedBy, c.CreatedKind, c.VisitorID) || !c.ExpiresAt.After(store.Now()) {
		return miss
	}
	h := w.Header()
	h.Set("Upload-Offset", strconv.FormatInt(c.Length, 10))
	h.Set("Upload-Length", strconv.FormatInt(c.Length, 10))
	h.Set(stateHeader, completedState)
	h.Set("Cache-Control", "no-store")
	if !isDrop(p) {
		n, _, err := nodeAccessWith(r.Context(), s.store, p, c.NodeID)
		if err != nil && apierr.From(err).Code != apierr.NotFound {
			return err
		}
		if err == nil {
			h.Set(nodeHeader, n.ID)
			// The tag the commit made, never the current one: a client that deletes by it meets 412 once the
			// file has changed.
			if c.NodeETag != "" {
				h.Set(nodeETagHeader, c.NodeETag)
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// handleDeleteUpload terminates an upload: its row and its files go at once. It needs write on the
// folder, and takes its turn behind a piece in progress.
func (s *Server) handleDeleteUpload(w http.ResponseWriter, r *http.Request) error {
	if err := tusVersionOK(w, r); err != nil {
		return err
	}
	p := principalOf(r)
	uplID := r.PathValue("upl")
	up, err := s.ownedUpload(r, p, uplID)
	if err != nil {
		return err
	}
	_, release, err := s.takeUploadSlot(w, uplID)
	if err != nil {
		return err
	}
	defer release()
	ctx := r.Context()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		if err := uploadAccess(ctx, tx, p, up, store.RoleContributor); err != nil {
			return err
		}
		return s.removeUploadTx(r, tx, up, "terminated")
	})
	if err != nil {
		return s.dropEnded(r, p, up, err)
	}
	s.discardUploadFile(up)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// commitBody is the target a waiting upload is committed to. A missing parent or path keeps the
// upload's directory; a missing name or on_conflict keeps the upload's own.
type commitBody struct {
	Parent     *string `json:"parent"`
	Path       *string `json:"path"`
	Name       *string `json:"name"`
	OnConflict *string `json:"on_conflict"`
	IfMatch    *string `json:"if_match"`
}

// handleCommitUpload completes an upload that waits for a name. Only its creator may commit it, and
// only while it waits. The completion runs again with the new target, which is checked for access
// and for a free name; on success it answers 201 with the file.
func (s *Server) handleCommitUpload(w http.ResponseWriter, r *http.Request) error {
	var in commitBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalOf(r)
	uplID := r.PathValue("upl")
	if _, err := s.ownedUpload(r, p, uplID); err != nil {
		return err
	}
	_, release, err := s.takeUploadSlot(w, uplID)
	if err != nil {
		return err
	}
	defer release()
	up, err := s.ownedUpload(r, p, uplID)
	if err != nil {
		return err
	}
	if up.DurableOffset != up.Length {
		return apierr.New(apierr.Conflict, "the upload is not waiting for a name").With("state", "uploading")
	}
	meta := map[string]string{"folder": up.FolderID, "name": up.Name, "on_conflict": up.OnConflict}
	if up.IfMatch != "" {
		meta["if_match"] = up.IfMatch
	}
	if in.Name != nil {
		meta["name"] = *in.Name
	}
	if in.OnConflict != nil {
		meta["on_conflict"] = *in.OnConflict
	}
	if in.IfMatch != nil {
		if *in.IfMatch == "" {
			delete(meta, "if_match")
		} else {
			meta["if_match"] = *in.IfMatch
		}
	}
	if in.Parent != nil {
		meta["parent"] = *in.Parent
	}
	if in.Path != nil {
		meta["path"] = *in.Path
	}
	tgt, err := readTarget(meta)
	if err != nil {
		return err
	}
	if in.Parent == nil && in.Path == nil {
		tgt.parent, tgt.dirPath = up.ParentID, up.DirPath
	}
	tgt.parents = up.Parents
	node, err := s.completeUpload(r, p, up, tgt)
	if err != nil {
		markAwaiting(w, up, err)
		return err
	}
	w.Header().Set("Location", "/api/v1/nodes/"+node.ID)
	writeJSON(w, http.StatusCreated, toNodeJSON(node))
	return nil
}
