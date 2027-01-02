// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/store"
)

// maxPathLength bounds a path before it is split.
const maxPathLength = 4096

// maxMimeLength is the longest stored media type.
const maxMimeLength = 255

// pathSeg is one checked segment of a path: the name as stored and its key.
type pathSeg struct {
	name, key string
}

// parsePath splits a path such as "/a/b.txt" into checked segments. "" and "/" name the folder's
// root and have no segments. An empty segment, "." and ".." are refused, not resolved.
func parsePath(p string) ([]pathSeg, error) {
	if len(p) > maxPathLength {
		return nil, apierr.Newf(apierr.InvalidPath, "the path is longer than %d bytes", maxPathLength)
	}
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return nil, nil
	}
	parts := strings.Split(p, "/")
	out := make([]pathSeg, 0, len(parts))
	for _, part := range parts {
		name, key, err := names.Clean(part)
		if err != nil {
			return nil, apierr.Newf(apierr.InvalidPath, "the path is not valid: %s", apierr.From(err).Message)
		}
		out = append(out, pathSeg{name: name, key: key})
	}
	return out, nil
}

// newETag returns a strong entity tag, random so that it changes with every write.
func newETag() string { return store.NewETag() }

// dirETag is a directory's version token. A directory has no contents of its own to tag, so the token
// comes from its record: it changes with every write to the record (a rename, a move, a flag change).
func dirETag(n *store.Node) string {
	sum := sha256.Sum256([]byte(n.ID + "|" + strconv.FormatInt(n.ModifiedAt.UnixMilli(), 10)))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// nodeETag is the version token a node reports and If-Match checks: a file's ETag, or a directory's.
func nodeETag(n *store.Node) string {
	if n.Kind == store.KindFile {
		return n.ETag
	}
	return dirETag(n)
}

// checkIfMatch answers precondition_failed when If-Match names another version of the node than the
// one held. An absent If-Match checks nothing. Callers run it inside the write transaction, after the
// role check and before any change, so a refused request changes nothing.
func checkIfMatch(r *http.Request, n *store.Node) error {
	im := r.Header.Get("If-Match")
	if im == "" || im == nodeETag(n) {
		return nil
	}
	return apierr.New(apierr.PreconditionFailed, "the node changed since it was read; read it again")
}

// mimeOf returns the media type to store for a file: the one the client sent, else one from the
// name's extension, else application/octet-stream.
func mimeOf(header, name string) string {
	if mt, _, err := mime.ParseMediaType(header); err == nil && mt != "" && mt != "application/octet-stream" &&
		len(mt) <= maxMimeLength {
		return mt
	}
	if ext := path.Ext(name); ext != "" {
		if mt, ok := ebookMimeTypes[strings.ToLower(ext)]; ok {
			return mt
		}
		if t := mime.TypeByExtension(ext); t != "" {
			if mt, _, err := mime.ParseMediaType(t); err == nil {
				return mt
			}
		}
	}
	return "application/octet-stream"
}

// ebookMimeTypes fixes ebook upload types before mime.TypeByExtension, whose result depends on the host's mime.types.
var ebookMimeTypes = map[string]string{
	".epub": "application/epub+zip",
	".mobi": "application/x-mobipocket-ebook",
	".azw3": "application/vnd.amazon.mobi8-ebook",
	".azw":  "application/vnd.amazon.ebook",
	".fb2":  "application/x-fictionbook+xml",
	".cbz":  "application/vnd.comicbook+zip",
}

// validID reports an invalid ID in a body as invalid_request.
func validID(prefix, s string) error {
	if !id.Valid(prefix, s) {
		return apierr.Newf(apierr.InvalidRequest, "%s ID is not valid", prefix)
	}
	return nil
}

type nodeJSON struct {
	ID         string    `json:"id"`
	FolderID   string    `json:"folder_id"`
	ParentID   *string   `json:"parent_id"` // null for a folder's root
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Size       int64     `json:"size"`
	MimeType   string    `json:"mime_type,omitempty"`
	Type       string    `json:"type"` // the file type group (decision 110); "" for a folder, a shortcut or an unknown type
	ETag       string    `json:"etag,omitempty"`
	SHA256     string    `json:"sha256,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ModifiedAt time.Time `json:"modified_at"`
	// Role is the caller's role on the node. Listings and stat carry it; an account key gets
	// manager, the highest role, since it reaches everything in its account.
	Role string `json:"role,omitempty"`
	// NoDownload and EditorsCanShare are the node's own settings. They also reach its subtree; the
	// access rules read the ancestors.
	NoDownload      bool `json:"no_download"`
	EditorsCanShare bool `json:"editors_can_share"`
	// Editing says an office editor holds the file now (a live lock); EditingBy is that person's display name, "" when
	// the holder is an account key or has no name. Set by withEditing for a stat and a listing.
	Editing   bool   `json:"editing,omitempty"`
	EditingBy string `json:"editing_by,omitempty"`
	// CreatedBy and OwnerID are the IDs of the user (or key) that made the node and of the node's owner.
	// The interface shows "you" when one is the signed-in user.
	CreatedBy string `json:"created_by"`
	OwnerID   string `json:"owner_id"`
	// CreatedByName and OwnerName are the display names of those two users, for a caller of the account that reaches
	// the node: a stat and a listing carry them (addPeopleNames). A user with no name, a deleted user, and a link
	// visitor get none, and the interface then shows no row, never the ID.
	CreatedByName string `json:"created_by_name,omitempty"`
	OwnerName     string `json:"owner_name,omitempty"`
	// HasLink is set on a child of a listing that carries a link the caller may know of (design section 8): every live
	// link for a sharer, and the access links that policy lets through for anyone else. Visitors never see it.
	HasLink bool `json:"has_link,omitempty"`
	// Starred is the caller's own star on the node. It is set for a signed-in user and for a token acting as its
	// user; a key, an admin and a link visitor get no value.
	Starred *bool `json:"starred,omitempty"`
	// Color is a directory's palette colour and Description the item's text. Every reader sees them.
	Color       string `json:"color,omitempty"`
	Description string `json:"description,omitempty"`
	// HasThumbnail is set on an image file: true when its smallest thumbnail is ready. It is absent for other kinds
	// and for a link visitor (withThumbnails).
	HasThumbnail *bool `json:"has_thumbnail,omitempty"`
	// Tags are an audio file's title, artist, album and duration, once they have been read (decision 56). They are absent for
	// other kinds, for a link visitor (withThumbnails), and until the read has run.
	Tags *tagsJSON `json:"tags,omitempty"`
	// Target is what a shortcut points to, for a caller who reaches it. Unavailable is set on a shortcut whose
	// target the caller cannot reach or that was purged: the answer is the same for all three, and never names
	// the target. Both are set by withTargets, and a link visitor gets neither (see nodeJSONFor).
	Target      *shortcutTarget `json:"target,omitempty"`
	Unavailable bool            `json:"unavailable,omitempty"`
	// targetID is the shortcut's target as stored. It is used to find the target, never sent.
	targetID string
}

// nodeJSONFor is toNodeJSON as the caller may see it. An outsider — a visitor of a link that anyone can open, or a
// reader of another account's grant (decision 188) — sees no user IDs, and the root of its reach has no parent: it
// is not told where the item sits.
func nodeJSONFor(p *auth.Principal, n *store.Node) nodeJSON {
	out := toNodeJSON(n)
	if p.Outsider() {
		out.CreatedBy, out.OwnerID = "", ""
		out.FolderID, out.EditorsCanShare = "", false
		out.Starred = nil
		// An outsider learns nothing about a shortcut's target: no target, and no unavailable mark either.
		out.Target, out.Unavailable, out.targetID = nil, false, ""
		// The owner's colour and description are not for an outsider: a description may hold notes the
		// sharer did not mean to publish. Decision 6 means the signed-in readers of the item, not outsiders.
		out.Color, out.Description = "", ""
		switch {
		case p.Link != nil && n.ID == p.Link.Node:
			out.ParentID = nil
		case p.Ext != nil && n.ID == p.Ext.Node:
			out.ParentID = nil
		}
	}
	return out
}

// peopleNamesSeen reports whether p may learn the display names of the people who made and own a node of accountID:
// a signed-in member or owner of that account, a token acting for one, and the account's key. An installation admin,
// a link visitor and a caller of another account get none.
func peopleNamesSeen(p *auth.Principal, accountID string) bool {
	if p == nil || accountID == "" || p.AccountID != accountID {
		return false
	}
	return p.Kind == auth.KindAccountKey || p.Kind == auth.KindUser
}

// personName is the display name a response shows for the person id: the name for a caller peopleNamesSeen admits, and ""
// otherwise, or when the person has no display name. names is UserNames of the people read. Every surface that names a
// person uses this one function, so a comment's author, a notification's actor and a mail's actor agree.
func personName(p *auth.Principal, accountID string, names map[string]string, id string) string {
	if id == "" || !peopleNamesSeen(p, accountID) {
		return ""
	}
	return names[id]
}

// addPeopleNames sets the names of the creator and the owner of each item, for a caller peopleNamesSeen admits. One
// query names the whole list, whatever its length.
func (s *Server) addPeopleNames(ctx context.Context, p *auth.Principal, accountID string, items ...*nodeJSON) error {
	if len(items) == 0 || !peopleNamesSeen(p, accountID) {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, it := range items {
		for _, id := range []string{it.CreatedBy, it.OwnerID} {
			if id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	names, err := s.store.UserNames(ctx, accountID, ids)
	if err != nil {
		return err
	}
	for _, it := range items {
		it.CreatedByName, it.OwnerName = names[it.CreatedBy], names[it.OwnerID]
	}
	return nil
}

func toNodeJSON(n *store.Node) nodeJSON {
	out := nodeJSON{ID: n.ID, FolderID: n.FolderID, Name: n.Name, Kind: n.Kind, Size: n.Size, Type: n.TypeGroup,
		CreatedAt: n.CreatedAt, ModifiedAt: n.ModifiedAt, NoDownload: n.NoDownload,
		EditorsCanShare: n.EditorsCanShare, CreatedBy: n.CreatedBy, OwnerID: n.OwnerID,
		Color: n.Color, Description: n.Description}
	if n.Kind == store.KindShortcut {
		// Unavailable until withTargets finds the target reachable: a shortcut fails closed.
		out.Unavailable = true
		out.targetID = n.TargetID
	}
	if !n.IsRoot() {
		parent := n.ParentID
		out.ParentID = &parent
	}
	out.ETag = nodeETag(n)
	if n.Kind == store.KindFile {
		out.MimeType, out.SHA256 = n.MimeType, n.SHA256
	}
	return out
}

// nodeNotFound is what a node the caller cannot reach looks like.
func nodeNotFound() error { return notFound("node") }

// nodeAccess loads a node the caller reaches, with the role the caller holds on it. A node the
// caller cannot reach is not_found, and the answer is the same whether or not the node exists.
func (s *Server) nodeAccess(r *http.Request, nodeID string) (*store.Node, string, error) {
	if !id.Valid("nod", nodeID) {
		return nil, "", nodeNotFound()
	}
	return nodeAccessWith(r.Context(), s.store, principalOf(r), nodeID)
}

// nodeOf loads a node the caller holds at least minRole on. Below that role the caller already knows
// the node exists, so the answer is forbidden, not not_found.
func (s *Server) nodeOf(r *http.Request, nodeID, minRole string) (*store.Node, error) {
	if !id.Valid("nod", nodeID) {
		return nil, nodeNotFound()
	}
	return requireNodeRole(r.Context(), s.store, principalOf(r), nodeID, minRole)
}

// nodeFinder looks up the child of a directory by name key, from the store or a transaction.
type nodeFinder func(ctx context.Context, parentID, key string) (*store.Node, error)

// walkDirs follows the directories named by segs from root, without creating anything. It returns
// the last directory, or nil with no error when one on the way is missing. A file on the way is a
// notDirError; the caller answers it with fileOnPath.
func walkDirs(ctx context.Context, find nodeFinder, root *store.Node, segs []pathSeg) (*store.Node, error) {
	cur := root
	for _, seg := range segs {
		child, err := find(ctx, cur.ID, seg.key)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if child.Kind != store.KindDir {
			return nil, &notDirError{at: cur, name: seg.name}
		}
		cur = child
	}
	return cur, nil
}

// walkDirsTx follows segs from root inside a transaction, creating missing directories when create
// is set, each with its own audit entry. It returns the last directory.
func (s *Server) walkDirsTx(r *http.Request, tx *store.Tx, accountID, folderID string, root *store.Node,
	segs []pathSeg, create bool, by string) (*store.Node, error) {
	ctx := r.Context()
	cur := root
	for _, seg := range segs {
		child, err := tx.Child(ctx, accountID, cur.ID, seg.key)
		if err == nil {
			if child.Kind != store.KindDir {
				return nil, apierr.Newf(apierr.InvalidPath, "%s is a file, not a directory", seg.name)
			}
			cur = child
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if !create {
			return nil, notFound("parent directory")
		}
		dir, err := s.newNode(ctx, tx, accountID, folderID, cur.ID, seg, store.KindDir, by)
		if err != nil {
			return nil, err
		}
		if err := tx.InsertAudit(ctx, s.auditEntry(r, accountID, "node.create", dir.ID,
			map[string]any{"kind": store.KindDir, "name": seg.name, "parent": cur.ID}, folderID)); err != nil {
			return nil, err
		}
		cur = dir
	}
	return cur, nil
}

// newNode inserts a directory or file node under parentID with the given name, and returns it.
// ownerIn is the owner a new node gets in a folder: the folder's user inside a personal folder, and
// its creator everywhere else. It is the rule the store applies when a node is inserted, given here
// so that the node in memory matches the row.
func ownerIn(ctx context.Context, tx *store.Tx, accountID, folderID, creator string) (string, error) {
	f, err := tx.Folder(ctx, accountID, folderID)
	if errors.Is(err, store.ErrNotFound) {
		return creator, nil
	}
	if err != nil {
		return "", err
	}
	if f.Kind == store.KindPersonal {
		return f.OwnerUserID, nil
	}
	return creator, nil
}

func (s *Server) newNode(ctx context.Context, tx *store.Tx, accountID, folderID, parentID string, seg pathSeg,
	kind, by string) (*store.Node, error) {
	now := store.Now()
	owner, err := ownerIn(ctx, tx, accountID, folderID, by)
	if err != nil {
		return nil, err
	}
	n := &store.Node{ID: id.New("nod"), AccountID: accountID, FolderID: folderID, ParentID: parentID,
		Name: seg.name, NameKey: seg.key, Kind: kind, CreatedAt: now, ModifiedAt: now,
		CreatedBy: by, ModifiedBy: by, OwnerID: owner}
	if err := tx.InsertNode(ctx, n); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, apierr.New(apierr.Conflict, "a file or folder with this name already exists here")
		}
		return nil, err
	}
	return n, nil
}

// nameTakenBy checks a sibling name. It returns the node that has the key, if one does.
func nameTakenBy(existing *store.Node, err error) (*store.Node, error) {
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return existing, err
}

// nameConflict is the error for a name a sibling already has.
func nameConflict(existing *store.Node) error {
	return apierr.New(apierr.Conflict, "a file or folder with this name already exists here").
		With("id", existing.ID)
}

// renameNameConflict includes the sibling ID only when the caller can list its parent.
func renameNameConflict(ctx context.Context, tx *store.Tx, p *auth.Principal, parentID string, existing *store.Node) error {
	if _, _, err := nodeAccessWith(ctx, tx, p, parentID); err != nil {
		if apierr.From(err).Code == apierr.NotFound {
			return apierr.New(apierr.Conflict, "a file or folder with this name already exists here")
		}
		return err
	}
	return nameConflict(existing)
}

// oneRequestWriteRate is the limiter of every one-request write, per caller (server.go sets its size: 300 a minute).
const oneRequestWriteRate = "write.one_request"

// oneRequestLargeRate is the limiter of large or unsized one-request writes, per caller (server.go sets it: 60 a minute,
// as upload.create). A large write takes both limiters.
const oneRequestLargeRate = "write.one_request_large"

// oneRequestLargeBytes is the body size above which a one-request write also takes oneRequestLargeRate.
const oneRequestLargeBytes = 1 << 20

// writeBlob streams the request body into a new blob. It refuses, before writing, a body that
// declares itself larger than limit, and it stops writing at limit. The body must arrive within a
// deadline that grows with the cap, so a stalled client cannot hold a write open.
//
// Before any byte is read, the write is rate limited per caller and checked against the disk and the quota, as an
// upload is (sec1, decision 84). replaces is the size of the file the body replaces, 0 for a new file: only the growth
// counts against the quota.
func (s *Server) writeBlob(w http.ResponseWriter, r *http.Request, accountID string, limit, replaces int64) (blob.Committed, error) {
	if r.ContentLength > limit {
		return blob.Committed{}, tooLarge(limit)
	}
	p := principalOf(r)
	// Every one-request write takes the write.one_request limiter, large or small (sec1, decision 84). A large
	// or unsized body also takes write.one_request_large, which is the old 60 a minute, so a large write charges both.
	if p != nil {
		key := string(p.Kind) + ":" + p.ID
		if err := s.rateLimit(oneRequestWriteRate, key); err != nil {
			return blob.Committed{}, err
		}
		if r.ContentLength < 0 || r.ContentLength > oneRequestLargeBytes {
			if err := s.rateLimit(oneRequestLargeRate, key); err != nil {
				return blob.Committed{}, err
			}
		}
	}
	// The bytes are reserved while the body arrives, so writes that run together cannot each pass the disk check
	// against the same free space. The reservation is released when the write ends, success or not.
	release, err := s.reserveOneRequest(r.Context(), p, accountID, r.ContentLength, replaces, limit)
	if err != nil {
		return blob.Committed{}, err
	}
	defer release()
	s.setBodyDeadline(w, r, limit)
	wr, err := s.blobs.Create(r.Context(), accountID, limit)
	if err != nil {
		return blob.Committed{}, err
	}
	defer wr.Abort() //nolint:errcheck // removes the partial file unless Commit succeeded
	if _, err := io.Copy(wr, r.Body); err != nil {
		if errors.Is(err, blob.ErrTooLarge) {
			return blob.Committed{}, tooLarge(limit)
		}
		return blob.Committed{}, apierr.Wrap(apierr.InvalidRequest, "the request body could not be read", err)
	}
	return wr.Commit()
}

// writeBlobBytes writes a byte slice the server made into a new blob, as writeBlob writes a request body: the same
// one-request write rate per caller, the same disk and quota reservation before any byte lands, then Create, write and
// Commit. The caller removes the blob (discardBlob) if the write that follows fails.
func (s *Server) writeBlobBytes(ctx context.Context, p *auth.Principal, accountID string, data []byte) (blob.Committed, error) {
	if p != nil {
		if err := s.rateLimit(oneRequestWriteRate, string(p.Kind)+":"+p.ID); err != nil {
			return blob.Committed{}, err
		}
	}
	length := int64(len(data))
	release, err := s.reserveOneRequest(ctx, p, accountID, length, 0, length)
	if err != nil {
		return blob.Committed{}, err
	}
	defer release()
	wr, err := s.blobs.Create(ctx, accountID, length)
	if err != nil {
		return blob.Committed{}, err
	}
	defer wr.Abort() //nolint:errcheck // removes the partial file unless Commit succeeded
	if _, err := wr.Write(data); err != nil {
		return blob.Committed{}, apierr.Wrap(apierr.Internal, "the file's contents cannot be written", err)
	}
	return wr.Commit()
}

// oneRequestFlight counts the bytes of one-request writes whose bodies are still arriving (sec1, decision 84),
// in total and per account, as dropFlight does. An account's entry is deleted at zero.
type oneRequestFlight struct {
	mu        sync.Mutex
	total     int64
	byAccount map[string]int64
}

// reserveOneRequest refuses a one-request write the disk cannot hold, and one whose growth is more than the account's
// quota, before its body is read, and reserves its bytes until the returned func is called. The disk rule is the upload
// rule with the body as the bytes to hold: the free space less storage.min_free, which is what tus checks (diskUsable
// and checkDisk). The bytes already reserved by other one-request writes in flight count too, and so do the unwritten
// bytes of open uploads, so concurrent writes cannot each pass against the same free space. A body with no
// Content-Length (chunked) may be as large as the cap, so it is reserved as limit; the blob writer stops at limit, so
// the write cannot pass what was reserved. The quota is checked on the same length, and the write's own check still runs
// in its transaction.
func (s *Server) reserveOneRequest(ctx context.Context, p *auth.Principal, accountID string, length, replaces, limit int64) (func(), error) {
	if length < 0 {
		length = limit
	}
	release, err := s.reserveOneRequestDisk(ctx, accountID, length)
	if err != nil {
		return nil, err
	}
	if p != nil && length > replaces {
		if err := s.precheckSaveQuota(ctx, p, accountID, length-replaces); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

// reserveOneRequestDisk checks the disk for a body of length bytes, and on success adds the body to the bytes in flight.
// The check is the upload rule: the whole pool must hold what every open upload and every one-request write in flight
// still needs, and the account's own share (upload.max_disk_share_percent) caps what it holds, counting its unwritten
// upload bytes and its one-request bytes in flight. So one account's concurrent writes cannot take the pool and refuse
// every other account. The check and the reservation are one step under the flight lock.
func (s *Server) reserveOneRequestDisk(ctx context.Context, accountID string, length int64) (func(), error) {
	f := &s.oneFlight
	f.mu.Lock()
	defer f.mu.Unlock()
	usable, ok, err := s.diskUsable()
	if err != nil {
		return nil, err
	}
	need := max(length, 1)
	if ok {
		mine, unwritten, err := s.store.UnwrittenBytes(ctx, accountID)
		if err != nil {
			return nil, err
		}
		held, err := s.store.HeldBytes(ctx, accountID)
		if err != nil {
			return nil, err
		}
		if err := s.checkDisk(usable, mine+f.byAccount[accountID]+need, held, unwritten+f.total+need, true); err != nil {
			return nil, err
		}
	}
	if f.byAccount == nil {
		f.byAccount = map[string]int64{}
	}
	f.total += length
	f.byAccount[accountID] += length
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.total -= length
		if f.byAccount[accountID] -= length; f.byAccount[accountID] == 0 {
			delete(f.byAccount, accountID)
		}
	}, nil
}

// bodyProgressBytes and bodySlowestRate bound how a request body's read deadline follows progress. The
// deadline moves to now + upload.body_timeout only once at least bodyProgressBytes have arrived since the last
// move, so a client that sends a byte every few seconds cannot keep a slot open. A body must also end by
// upload.body_timeout + cap/bodySlowestRate, which is the ceiling: a body slower than that rate on average is cut
// even when it never stalls (64 MiB gives about 34 minutes).
const (
	bodyProgressBytes = 64 << 10
	bodySlowestRate   = 32 << 10 // bytes per second
)

// progressBody moves the read deadline of its request as the body arrives (see bodyProgressBytes).
type progressBody struct {
	io.ReadCloser
	timeout time.Duration
	ceiling time.Time
	unmoved int64
	now     func() time.Time
	set     func(time.Time)
}

func (b *progressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.unmoved += int64(n); b.unmoved >= bodyProgressBytes {
		b.unmoved = 0
		b.set(minTime(b.now().Add(b.timeout), b.ceiling))
	}
	return n, err
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// setBodyDeadline limits the time r's body may take to arrive. The first bytes are due within
// upload.body_timeout; after that the deadline follows progress (progressBody), so a slow but steady uplink
// completes and a stalled body ends upload.body_timeout after its last byte. Not every writer supports
// deadlines (test recorders do not); the cap still holds without one.
func (s *Server) setBodyDeadline(w http.ResponseWriter, r *http.Request, limit int64) {
	rc := http.NewResponseController(w)
	timeout := s.cfg.Upload.BodyTimeout.D()
	start := time.Now()
	b := &progressBody{
		ReadCloser: r.Body,
		timeout:    timeout,
		ceiling:    start.Add(timeout + time.Duration(limit/bodySlowestRate)*time.Second),
		now:        time.Now,
		set:        func(t time.Time) { _ = rc.SetReadDeadline(t) },
	}
	b.set(minTime(start.Add(timeout), b.ceiling))
	r.Body = b
}

func tooLarge(limit int64) error {
	return apierr.Newf(apierr.TooLarge, "a file written in one request may be at most %d bytes; "+
		"larger files need resumable uploads", limit).With("limit_bytes", limit)
}

// ---- reading ----

func (s *Server) handleStatNode(w http.ResponseWriter, r *http.Request) error {
	n, role, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	p := principalOf(r)
	out := nodeJSONFor(p, n)
	out.Role = role
	if err := s.addPeopleNames(r.Context(), p, n.AccountID, &out); err != nil {
		return err
	}
	if err := s.withTargets(r.Context(), p, &out); err != nil {
		return err
	}
	if err := s.withThumbnails(r.Context(), p, n.AccountID, &out); err != nil {
		return err
	}
	if err := s.withEditing(r.Context(), p, n.AccountID, &out); err != nil {
		return err
	}
	if p.Kind == auth.KindUser {
		if err := s.withStarred(r, p.UserID, []*nodeJSON{&out}); err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// callerRankCap is the highest rank the caller may carry on any node: a token's cap, and manager for
// everything else. Children of a listing are capped the same way, so a token never lists more than
// it may act on.
func callerRankCap(p *auth.Principal) int {
	if p.Token != nil {
		return store.RoleRank(tokenRoleCap(p.Token))
	}
	return store.RoleRank(store.RoleManager)
}

// writeChildren answers a page of a directory's children. role is the caller's role on dir. Each
// child's role is the higher of that and its own permissions, so the parent's role is worked out
// once for the whole listing, and only the children's direct permissions are read per page.
func (s *Server) writeChildren(w http.ResponseWriter, r *http.Request, dir *store.Node, role string) error {
	page, err := pageParams(r)
	if err != nil {
		return err
	}
	if page.Cursor != "" {
		page.Cursor, err = s.openListCursor("children", dir.ID, page.Cursor)
		if err != nil {
			return childCursorBad
		}
	}
	ctx := r.Context()
	p := principalOf(r)
	order, sorted, err := childSortParams(r)
	if err != nil {
		return err
	}
	filter, err := listFilterParams(r)
	if err != nil {
		return err
	}
	// An outsider sees no shortcut in a listing. A filter for shortcuts therefore answers an empty page with no cursor,
	// before any SQL runs: a cursor after a page the outsider cannot see in full would show that hidden rows exist
	// (decision 110).
	if p.Outsider() && filter.Kind == store.KindShortcut {
		writeJSON(w, http.StatusOK, listResponse[nodeJSON]{Items: []nodeJSON{}})
		return nil
	}
	// A filter forces the sorted walk (decision 110): with no sort it is name ascending, so the cursor always has a place.
	sorted = sorted || filter.Active()
	var kids []*store.Node
	var next string
	if sorted {
		kids, next, err = s.sortedChildren(r, dir, order, filter, page)
	} else {
		if isSortedCursor(page.Cursor) {
			return childCursorBad
		}
		kids, next, err = s.store.Children(ctx, dir.AccountID, dir.ID, page)
		if err != nil {
			return storeErr(err)
		}
	}
	if err != nil {
		return err
	}
	if next != "" {
		next, err = s.sealListCursor("children", dir.ID, next)
		if err != nil {
			return err
		}
	}
	var ranks map[string]int
	if p.Kind == auth.KindUser {
		if ranks, err = s.store.ChildRanks(ctx, dir.AccountID, dir.ID, p.UserID); err != nil {
			return err
		}
	}
	cap := callerRankCap(p)
	base := min(store.RoleRank(role), cap)
	links, err := s.childLinkBadges(ctx, dir, p, role)
	if err != nil {
		return err
	}
	out := listResponse[nodeJSON]{Items: []nodeJSON{}, NextCursor: next}
	for _, k := range kids {
		// An outsider sees no shortcut in a listing: a shortcut's name is the only thing it could show.
		if p.Outsider() && k.Kind == store.KindShortcut {
			continue
		}
		j := nodeJSONFor(p, k)
		j.Role = store.RoleOfRank(max(base, min(ranks[k.ID], cap)))
		j.HasLink = links[k.ID]
		out.Items = append(out.Items, j)
	}
	if len(out.Items) > 0 {
		ptrs := make([]*nodeJSON, len(out.Items))
		for i := range out.Items {
			ptrs[i] = &out.Items[i]
		}
		if err := s.addPeopleNames(ctx, p, dir.AccountID, ptrs...); err != nil {
			return err
		}
		if err := s.withTargets(ctx, p, ptrs...); err != nil {
			return err
		}
		if err := s.withThumbnails(ctx, p, dir.AccountID, ptrs...); err != nil {
			return err
		}
		if err := s.withEditing(ctx, p, dir.AccountID, ptrs...); err != nil {
			return err
		}
		if p.Kind == auth.KindUser {
			if err := s.withStarred(r, p.UserID, ptrs); err != nil {
				return err
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// childLinkBadges says which children of dir show a link badge to the caller. An outsider sees none. A sharer
// (a manager, or the account key) sees a badge for every live link, drop links included, as its link list does. Anyone
// else sees a badge only for the links its listing would show: access links that the team space's policy lets through,
// and anyone links while the account's switch is on. Children are never a folder's root, so members_only admits none.
// One query reads the links of the listing and one reads the folder's policy.
func (s *Server) childLinkBadges(ctx context.Context, dir *store.Node, p *auth.Principal, role string) (map[string]bool, error) {
	out := map[string]bool{}
	if p.Outsider() {
		return out, nil
	}
	kinds, err := s.store.ChildLinkKinds(ctx, dir.AccountID, dir.ID, time.Now())
	if err != nil || len(kinds) == 0 {
		return out, err
	}
	// A delegated token never manages links, whoever it acts for: an account key's token is a key in every other
	// check, so the token is tested first.
	sharer := p.Token == nil && seesFullChain(p, role)
	var orgOK, anyoneOK bool
	if !sharer {
		f, err := s.store.Folder(ctx, dir.AccountID, dir.FolderID)
		if err != nil {
			return nil, err
		}
		orgOK = (f.Kind == store.KindPersonal || f.AllowLinks) && !f.MembersOnly
		if anyoneOK, err = s.store.SharingPolicy(ctx, dir.AccountID); err != nil {
			return nil, err
		}
		anyoneOK = anyoneOK && orgOK
	}
	for node, k := range kinds {
		switch {
		case sharer:
			out[node] = k.Organisation || k.Anyone || k.Drop
		default:
			out[node] = (k.Organisation && orgOK) || (k.Anyone && anyoneOK)
		}
	}
	return out, nil
}

func (s *Server) handleListNodeChildren(w http.ResponseWriter, r *http.Request) error {
	dir, role, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if dir.Kind == store.KindShortcut {
		return apierr.New(apierr.InvalidRequest, "a shortcut has no children; open its target instead")
	}
	if dir.Kind != store.KindDir {
		return apierr.New(apierr.InvalidRequest, "this node is a file, not a directory")
	}
	return s.writeChildren(w, r, dir, role)
}

// handleListPathChildren lists a directory of a folder by its path; ?path= empty or "/" is the root.
// The path is walked before the access check, because the directory may sit below a root the caller
// cannot reach while the caller holds a permission on it. A path the caller cannot reach answers
// not_found, the same as a missing one.
func (s *Server) handleListPathChildren(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := callerCheck(p); err != nil {
		return err
	}
	fld := r.PathValue("fld")
	if p.Token != nil && !p.Token.Reaches(fld) {
		return notFound("folder")
	}
	segs, err := parsePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	ctx := r.Context()
	root, err := s.store.RootNode(ctx, p.AccountID, fld)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("folder")
	}
	if err != nil {
		return err
	}
	dir, err := walkDirs(ctx, func(ctx context.Context, parentID, key string) (*store.Node, error) {
		return s.store.Child(ctx, p.AccountID, parentID, key)
	}, root, segs)
	if err != nil {
		return fileOnPath(ctx, s.store, p, err, "path")
	}
	if dir == nil {
		return notFound("path")
	}
	dir, role, err := nodeAccessWith(ctx, s.store, p, dir.ID)
	if err != nil {
		if apierr.From(err).Code == apierr.NotFound {
			return notFound("path")
		}
		return err
	}
	return s.writeChildren(w, r, dir, role)
}

// ---- creating ----

// handleMkdir makes a directory in a folder. With parents, missing directories on the way are
// made, and an existing directory is answered with 200 rather than a conflict. The body either
// gives a path, or gives parent (a node ID) and name (fu2, decision 74: the parent form).
func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Path    string `json:"path"`
		Parents bool   `json:"parents"`
		Parent  string `json:"parent"`
		Name    string `json:"name"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Parent != "" {
		if in.Path != "" || in.Parents {
			return apierr.New(apierr.InvalidRequest, "give a parent and a name, or a path, not both")
		}
		return s.mkdirUnder(w, r, in.Parent, in.Name)
	}
	if in.Name != "" {
		return apierr.New(apierr.InvalidRequest, "a name goes with a parent; give a path otherwise")
	}
	segs, err := parsePath(in.Path)
	if err != nil {
		return err
	}
	if len(segs) == 0 {
		return apierr.New(apierr.InvalidPath, "the path names the folder's root, which already exists")
	}
	ctx := r.Context()
	p := principalOf(r)
	fld := r.PathValue("fld")
	// The directory is made under the deepest one that exists, so that is where contributor is needed.
	if _, _, err := writeAnchor(ctx, s.store, p, fld, segs[:len(segs)-1], store.RoleContributor); err != nil {
		return err
	}
	var out *store.Node
	created := false
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		f, _, err := writeAnchor(ctx, tx, p, fld, segs[:len(segs)-1], store.RoleContributor)
		if err != nil {
			return err
		}
		root, err := tx.RootNode(ctx, f.AccountID, f.ID)
		if err != nil {
			return err
		}
		parent, err := s.walkDirsTx(r, tx, f.AccountID, f.ID, root, segs[:len(segs)-1], in.Parents, p.ID)
		if err != nil {
			return err
		}
		leaf := segs[len(segs)-1]
		existing, err := nameTakenBy(tx.Child(ctx, f.AccountID, parent.ID, leaf.key))
		if err != nil {
			return err
		}
		if existing != nil {
			if in.Parents && existing.Kind == store.KindDir {
				out = existing
				return nil
			}
			return nameConflict(existing)
		}
		dir, err := s.newNode(ctx, tx, f.AccountID, f.ID, parent.ID, leaf, store.KindDir, p.ID)
		if err != nil {
			return err
		}
		out, created = dir, true
		return tx.InsertAudit(ctx, s.auditEntry(r, f.AccountID, "node.create", dir.ID,
			map[string]any{"kind": store.KindDir, "name": leaf.name, "parent": parent.ID}, f.ID))
	})
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		w.Header().Set("Location", "/api/v1/nodes/"+out.ID)
	}
	writeJSON(w, status, toNodeJSON(out))
	return nil
}

// mkdirUnder makes the directory name in the directory parentID, which the URL's folder must hold (fu2, decision 74).
// The parent is found by its ID, so a parent renamed or moved since the caller read it still receives the directory.
// The caller needs contributor on the parent, checked again inside the write. A parent in the trash, or of another
// account, is not_found, as for every write; a file, or a name that is not one path element, is refused.
func (s *Server) mkdirUnder(w http.ResponseWriter, r *http.Request, parentID, name string) error {
	segs, err := parsePath("/" + name)
	if err != nil {
		return err
	}
	if len(segs) != 1 {
		return apierr.New(apierr.InvalidPath, "a name is one element of a path, with no slash and not empty")
	}
	ctx := r.Context()
	p := principalOf(r)
	fld := r.PathValue("fld")
	leaf := segs[0]
	if _, err := s.nodeOf(r, parentID, store.RoleContributor); err != nil {
		return err
	}
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		parent, err := requireNodeRole(ctx, tx, p, parentID, store.RoleContributor)
		if err != nil {
			return err
		}
		if parent.FolderID != fld {
			return nodeNotFound()
		}
		if parent.Kind != store.KindDir {
			return apierr.New(apierr.InvalidRequest, "the parent is not a folder")
		}
		existing, err := nameTakenBy(tx.Child(ctx, parent.AccountID, parent.ID, leaf.key))
		if err != nil {
			return err
		}
		if existing != nil {
			return nameConflict(existing)
		}
		dir, err := s.newNode(ctx, tx, parent.AccountID, parent.FolderID, parent.ID, leaf, store.KindDir, p.ID)
		if err != nil {
			return err
		}
		out = dir
		return tx.InsertAudit(ctx, s.auditEntry(r, parent.AccountID, "node.create", dir.ID,
			map[string]any{"kind": store.KindDir, "name": leaf.name, "parent": parent.ID}, parent.FolderID))
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/nodes/"+out.ID)
	writeJSON(w, http.StatusCreated, toNodeJSON(out))
	return nil
}

// handleCreateFile writes a new small file from the request body. The path is ?path=/a/b.txt and
// ?parents=true makes missing directories. A file that exists is a conflict; with If-None-Match: *
// it is a precondition failure.
func (s *Server) handleCreateFile(w http.ResponseWriter, r *http.Request) error {
	segs, err := parsePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if len(segs) == 0 {
		return apierr.New(apierr.InvalidPath, "the path names the folder's root, not a file")
	}
	parents := false
	if v := r.URL.Query().Get("parents"); v != "" {
		if parents, err = strconv.ParseBool(v); err != nil {
			return apierr.New(apierr.InvalidRequest, "parents must be true or false")
		}
	}
	ifNoneMatch := r.Header.Get("If-None-Match")
	if ifNoneMatch != "" && ifNoneMatch != "*" {
		return apierr.New(apierr.InvalidRequest, "If-None-Match may only be *")
	}
	ctx := r.Context()
	p := principalOf(r)
	leaf := segs[len(segs)-1]
	dirs := segs[:len(segs)-1]
	mt := mimeOf(r.Header.Get("Content-Type"), leaf.name)

	// The directory the file lands in needs contributor. Checked before the body is written, so a
	// refused name or role costs no disk.
	fld := r.PathValue("fld")
	f, _, err := writeAnchor(ctx, s.store, p, fld, dirs, store.RoleContributor)
	if err != nil {
		return err
	}
	if err := s.checkFreeName(ctx, p, f, dirs, leaf, parents, ifNoneMatch != ""); err != nil {
		return err
	}
	c, err := s.writeBlob(w, r, f.AccountID, int64(s.settings().Upload.MaxSmallFileSize), 0)
	if err != nil {
		return err
	}
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		if _, _, err := writeAnchor(ctx, tx, p, f.ID, dirs, store.RoleContributor); err != nil {
			return err
		}
		root, err := tx.RootNode(ctx, f.AccountID, f.ID)
		if err != nil {
			return err
		}
		parent, err := s.walkDirsTx(r, tx, f.AccountID, f.ID, root, dirs, parents, p.ID)
		if err != nil {
			return err
		}
		existing, err := nameTakenBy(tx.Child(ctx, f.AccountID, parent.ID, leaf.key))
		if err != nil {
			return err
		}
		if existing != nil {
			if ifNoneMatch != "" {
				return apierr.New(apierr.PreconditionFailed, "a file with this name already exists")
			}
			return nameConflict(existing)
		}
		if err := tx.InsertBlob(ctx, &store.Blob{ID: c.ID, AccountID: f.AccountID, Size: c.Size,
			SHA256: c.SHA256, State: store.BlobLive, CreatedAt: store.Now()}); err != nil {
			return err
		}
		n, err := s.newNode(ctx, tx, f.AccountID, f.ID, parent.ID, leaf, store.KindFile, p.ID)
		if err != nil {
			return err
		}
		n.Size, n.MimeType, n.BlobID, n.ETag, n.SHA256 = c.Size, mt, c.ID, newETag(), c.SHA256
		n.ContentTag = store.NewContentTag()
		if err := tx.UpdateNode(ctx, n); err != nil {
			return err
		}
		// The quota is checked here, in the transaction that makes the file.
		if err := s.applyUsage(ctx, tx, p, f.AccountID, store.FolderChange{FolderID: f.ID,
			Change: store.UsageChange{Bytes: c.Size, Files: 1}}); err != nil {
			return err
		}
		out = n
		if err := noteEdit(ctx, tx, p, f.AccountID, n.ID); err != nil {
			return err
		}
		return tx.InsertAudit(ctx, s.auditEntry(r, f.AccountID, "node.create", n.ID,
			map[string]any{"kind": store.KindFile, "name": leaf.name, "parent": parent.ID, "size": c.Size}, f.ID))
	})
	if err != nil {
		s.discardBlob(f.AccountID, c.ID)
		return err
	}
	s.queueUploadedAudio(ctx, out)
	w.Header().Set("Location", "/api/v1/nodes/"+out.ID)
	writeJSON(w, http.StatusCreated, toNodeJSON(out))
	return nil
}

// checkFreeName is the read-only check before a file is written: the folder's directories exist (or
// parents is set), and the name is free. It is repeated inside the write transaction.
func (s *Server) checkFreeName(ctx context.Context, p *auth.Principal, f *store.Folder, dirs []pathSeg,
	leaf pathSeg, parents, ifNoneMatch bool) error {
	root, err := s.store.RootNode(ctx, f.AccountID, f.ID)
	if err != nil {
		return err
	}
	parent, err := walkDirs(ctx, func(ctx context.Context, parentID, key string) (*store.Node, error) {
		return s.store.Child(ctx, f.AccountID, parentID, key)
	}, root, dirs)
	if err != nil {
		return fileOnPath(ctx, s.store, p, err, "parent directory")
	}
	if parent == nil {
		if !parents {
			return notFound("parent directory")
		}
		return nil
	}
	existing, err := nameTakenBy(s.store.Child(ctx, f.AccountID, parent.ID, leaf.key))
	if err != nil {
		return err
	}
	if existing == nil {
		return nil
	}
	if ifNoneMatch {
		return apierr.New(apierr.PreconditionFailed, "a file with this name already exists")
	}
	return nameConflict(existing)
}

// discardBlob removes a blob whose database change did not commit. Its file is unreferenced, so
// the collector would remove it later anyway; this just does it now.
func (s *Server) discardBlob(accountID, blobID string) {
	if err := s.blobs.Remove(accountID, blobID); err != nil {
		s.log.Warn("cannot remove an uncommitted blob", "blob", blobID, "error", err)
	}
}

// ---- editing ----

// handleRenameNode changes a node's name and its sharing flags. The name needs editor, and so does
// no_download; editors_can_share needs manager, since it lets editors share. Every field is optional,
// but a request must name at least one. A folder's root has no name, so its name is refused.
func (s *Server) handleRenameNode(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name            *string   `json:"name"`
		NoDownload      *bool     `json:"no_download"`
		EditorsCanShare *bool     `json:"editors_can_share"`
		Color           optString `json:"color"`
		Description     optString `json:"description"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	p := principalOf(r)
	if p.Impersonator != "" && (in.NoDownload != nil || in.EditorsCanShare != nil) {
		return impersonationRefused()
	}
	if in.Name == nil && in.NoDownload == nil && in.EditorsCanShare == nil && !in.Color.set && !in.Description.set {
		return apierr.New(apierr.InvalidRequest, "give name, no_download, editors_can_share, color or description")
	}
	var name, key string
	if in.Name != nil {
		var err error
		if name, key, err = names.Clean(*in.Name); err != nil {
			return err
		}
	}
	// A colour is one of the palette names, or null to clear it; a description is cleaned here, so a bad one is
	// refused before anything is looked up.
	var color, desc string
	if in.Color.set {
		var err error
		if color, err = colorOf(in.Color); err != nil {
			return err
		}
	}
	if in.Description.set && !in.Description.null {
		var err error
		if desc, err = cleanDescription(in.Description.val); err != nil {
			return err
		}
	}
	need := store.RoleEditor
	if in.EditorsCanShare != nil {
		need = store.RoleManager
	}
	n, err := s.nodeOf(r, r.PathValue("nod"), need)
	if err != nil {
		return err
	}
	if n.IsRoot() && in.Name != nil {
		return apierr.New(apierr.InvalidRequest, "a folder's root has no name; rename the folder instead")
	}
	ctx := r.Context()
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Node(ctx, n.AccountID, n.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nodeNotFound()
		}
		if err != nil {
			return err
		}
		if _, err := requireNodeRole(ctx, tx, p, cur.ID, need); err != nil {
			return err
		}
		if err := checkIfMatch(r, cur); err != nil {
			return err
		}
		if in.Color.set && cur.Kind != store.KindDir {
			return apierr.New(apierr.InvalidRequest, "only a directory has a colour")
		}
		appearance := map[string]any{}
		if in.Color.set {
			cur.Color = color
			appearance["color"] = orNil(color)
		}
		if in.Description.set {
			cur.Description = desc
			appearance["description"] = orNil(desc)
		}
		var renamed *string
		if in.Name != nil {
			if taken, err := nameTakenBy(tx.Child(ctx, cur.AccountID, cur.ParentID, key)); err != nil {
				return err
			} else if taken != nil && taken.ID != cur.ID {
				return renameNameConflict(ctx, tx, p, cur.ParentID, taken)
			}
			from := cur.Name
			renamed = &from
			cur.Name, cur.NameKey = name, key
		}
		sharing := map[string]any{}
		if in.NoDownload != nil {
			cur.NoDownload = *in.NoDownload
			sharing["no_download"] = cur.NoDownload
		}
		if in.EditorsCanShare != nil {
			cur.EditorsCanShare = *in.EditorsCanShare
			sharing["editors_can_share"] = cur.EditorsCanShare
		}
		cur.ModifiedAt, cur.ModifiedBy = store.Now(), p.ID
		if cur.Kind == store.KindFile {
			// Every write changes the ETag, as the API promises; a rename is a write.
			cur.ETag = newETag()
		}
		if err := tx.UpdateNode(ctx, cur); err != nil {
			return storeNameErr(err)
		}
		out = cur
		if renamed != nil {
			if err := tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, "node.rename", cur.ID,
				map[string]any{"from": *renamed, "to": name}, cur.FolderID)); err != nil {
				return err
			}
		}
		if len(sharing) > 0 {
			if err := tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, "node.sharing", cur.ID, sharing, cur.FolderID)); err != nil {
				return err
			}
		}
		if len(appearance) > 0 {
			// The description's text stays out of the log: only that it changed, or was cleared, is recorded.
			if _, ok := appearance["description"]; ok {
				state := "changed"
				if desc == "" {
					state = "cleared"
				}
				appearance["description"] = state
			}
			return tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, "node.appearance", cur.ID, appearance, cur.FolderID))
		}
		return nil
	})
	if err != nil {
		return err
	}
	j := toNodeJSON(out)
	if err := s.withTargets(ctx, p, &j); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, j)
	return nil
}

// storeNameErr maps a sibling clash found by the store to a conflict.
func storeNameErr(err error) error {
	if errors.Is(err, store.ErrConflict) {
		return apierr.New(apierr.Conflict, "a file or folder with this name already exists here")
	}
	return err
}

// deleteAccess allows a permanent delete to resume a claimed root. Ordinary trash and
// descendants of a trashed directory stay unreachable through the nodes route.
func deleteAccess(ctx context.Context, rd interface {
	accessReader
	Purging(context.Context, string, string) (bool, error)
}, p *auth.Principal, nodeID string, permanent bool) (*store.Node, error) {
	if !permanent {
		return requireNodeRole(ctx, rd, p, nodeID, store.RoleEditor)
	}
	retry, err := rd.Purging(ctx, p.AccountID, nodeID)
	if err != nil {
		return nil, err
	}
	n, role, err := nodeAccessIn(ctx, rd, p, nodeID, retry)
	if err != nil {
		return nil, err
	}
	if store.RoleRank(role) < store.RoleRank(store.RoleManager) {
		return nil, roleTooLow(store.RoleManager)
	}
	return n, nil
}

// handleDeleteNode deletes a file, or a folder with everything in it. By default the node goes to the trash:
// it keeps its contents, its permissions and its usage, and a restore brings it back until trash.retention
// purges it. With permanent=true it is deleted at once, which needs manager, since it cannot be undone. The
// blobs are left for the collector; usage comes down only for a permanent delete.
func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) error {
	permanent, err := permanentParam(r)
	if err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	ctx, p := r.Context(), principalOf(r)
	n, err := deleteAccess(ctx, s.store, p, nodeID, permanent)
	if err != nil {
		return err
	}
	if n.IsRoot() {
		return apierr.New(apierr.InvalidRequest, "a folder's root cannot be deleted; delete the folder instead")
	}
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		cur, err := deleteAccess(ctx, tx, p, nodeID, permanent)
		if err != nil {
			return err
		}
		if err := checkIfMatch(r, cur); err != nil {
			return err
		}
		if permanent {
			return s.purgeIn(r, tx, cur)
		}
		return s.trashIn(r, tx, cur, p.ID)
	})
	if err != nil {
		return err
	}
	if permanent {
		s.finishPurge(ctx, n.AccountID, n.ID)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handlePutContent replaces a file's contents. It needs If-Match with the ETag the caller read, so
// two editors cannot overwrite each other. The new contents are a new blob; the old one is left
// for the collector.
func (s *Server) handlePutContent(w http.ResponseWriter, r *http.Request) error {
	ifMatch := r.Header.Get("If-Match")
	if ifMatch == "" {
		return apierr.New(apierr.PreconditionRequired, "If-Match is required: send the ETag from the last read")
	}
	if !strings.HasPrefix(ifMatch, `"`) {
		return apierr.New(apierr.InvalidRequest, "If-Match must be the ETag of the version being replaced")
	}
	n, err := s.nodeOf(r, r.PathValue("nod"), store.RoleContributor)
	if err != nil {
		return err
	}
	if n.Kind != store.KindFile {
		return apierr.New(apierr.InvalidRequest, "a folder has no contents to replace")
	}
	if n.ETag != ifMatch {
		return apierr.New(apierr.PreconditionFailed, "the file changed since it was read; read it again")
	}
	// A live lock answers before the body is read, as it does for any replacement (the in-transaction check in
	// replaceContent is kept for a lock taken in the meantime), so a bad body on a locked file gets the lock's 409.
	live, err := liveLockOf(r.Context(), s.store, n.AccountID, n.ID)
	if err != nil {
		return err
	}
	if live != nil {
		return &store.LockedError{Current: live.LockID, Reason: "the file is open in an office editor"}
	}
	// The rule of decision 113 (putRule): whether the body must be UTF-8 text, and the type the file is stored as. The
	// check is here and not in replaceContent, which WOPI PutFile also calls, so an office save is unchanged.
	hdr := r.Header.Get("Content-Type")
	mustBeText, mt := putRule(n.Name, n.MimeType, hdr, mimeOf(hdr, n.Name))
	c, err := s.writeBlob(w, r, n.AccountID, int64(s.settings().Upload.MaxSmallFileSize), n.Size)
	if err != nil {
		return err
	}
	if mustBeText {
		if err := s.requireUTF8(n.AccountID, c.ID); err != nil {
			s.discardBlob(n.AccountID, c.ID)
			return err
		}
	}
	ctx := r.Context()
	p := principalOf(r)
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Node(ctx, n.AccountID, n.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nodeNotFound()
		}
		if err != nil {
			return err
		}
		_, role, err := nodeAccessWith(ctx, tx, p, cur.ID)
		if err != nil {
			return err
		}
		if store.RoleRank(role) < store.RoleRank(store.RoleContributor) {
			return roleTooLow(store.RoleContributor)
		}
		if cur.ETag != ifMatch {
			return apierr.New(apierr.PreconditionFailed, "the file changed since it was read; read it again")
		}
		out, err = s.replaceContent(ctx, r, tx, p, cur, c, mt, "", store.RoleRank(role) >= store.RoleRank(store.RoleEditor))
		return err
	})
	if err != nil {
		s.discardBlob(n.AccountID, c.ID)
		return err
	}
	s.queueUploadedAudio(ctx, out)
	writeJSON(w, http.StatusOK, toNodeJSON(out))
	return nil
}

// replaceContent is the one way a file's content is replaced by a request: a PUT, and the WOPI PutFile. The new
// blob is recorded, its full size is charged to the folder (the old content stays as a version, which counts toward
// the quota, so the growth is the new size, not the difference: design section 8, Versions), the old content is kept
// as a version, the node takes the new content and a new ETag, the edit is noted for Recent, and node.write is
// audited, which reports file.updated. It runs inside tx. cur must be the node as read in tx, and its role checked.
//
// holder is the lock ID the caller holds on the file: "" for a PUT. A file that a live lock holds takes only its
// holder's replacement. Within one lock (one editing session), the first replacement keeps the content before it as
// the lock's version, and the later ones make no version: they replace the content and charge only the change in
// size, since the content they replace is not kept (decision 32). The version is kept until pruning removes it, and
// then the next replacement makes one.
func (s *Server) replaceContent(ctx context.Context, r *http.Request, tx *store.Tx, p *auth.Principal,
	cur *store.Node, c blob.Committed, mt, holder string, pruneVersions bool) (*store.Node, error) {
	live, err := liveLockOf(ctx, tx, cur.AccountID, cur.ID)
	if err != nil {
		return nil, err
	}
	if live != nil && live.LockID != holder {
		return nil, &store.LockedError{Current: live.LockID, Reason: "the file is open in an office editor"}
	}
	sameSession := false
	if live != nil && live.VersionID != "" {
		_, err := tx.Version(ctx, cur.AccountID, cur.ID, live.VersionID)
		switch {
		case err == nil:
			sameSession = true
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	delta := c.Size
	if sameSession {
		delta = c.Size - cur.Size
	}
	if err := tx.InsertBlob(ctx, &store.Blob{ID: c.ID, AccountID: cur.AccountID, Size: c.Size,
		SHA256: c.SHA256, State: store.BlobLive, CreatedAt: store.Now()}); err != nil {
		return nil, err
	}
	prev := cur.Size
	if err := s.applyUsage(ctx, tx, p, cur.AccountID, store.FolderChange{FolderID: cur.FolderID,
		Change: store.UsageChange{Bytes: delta}}); err != nil {
		return nil, err
	}
	if !sameSession {
		vid, err := s.keepVersionID(ctx, tx, cur, p.ID, store.Now(), pruneVersions)
		if err != nil {
			return nil, err
		}
		if live != nil {
			if err := tx.SetLockVersion(ctx, cur.AccountID, cur.ID, live.LockID, vid); err != nil {
				return nil, err
			}
		}
	}
	cur.BlobID, cur.Size, cur.MimeType, cur.ETag, cur.SHA256 = c.ID, c.Size, mt, newETag(), c.SHA256
	cur.ContentTag = store.NewContentTag()
	cur.ModifiedAt, cur.ModifiedBy = store.Now(), p.ID
	if err := tx.UpdateNodeHeld(ctx, cur, holder); err != nil {
		return nil, err
	}
	if err := noteEdit(ctx, tx, p, cur.AccountID, cur.ID); err != nil {
		return nil, err
	}
	if err := tx.InsertAudit(ctx, s.auditEntry(r, cur.AccountID, "node.write", cur.ID,
		map[string]any{"size": c.Size, "previous_size": prev}, cur.FolderID)); err != nil {
		return nil, err
	}
	return cur, nil
}

// atWrite runs the test hook, if a test set one, just before a mutating request takes the write
// lock. Production leaves it nil.
func (s *Server) atWrite() {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
}
