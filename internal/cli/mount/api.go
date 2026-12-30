// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mount builds a file tree of a signed-in person's drive. It asks the server only through the
// public HTTP API, so the server needs no change, and it keeps the tree's inodes, names, cached blocks and changes
// feeds. A FUSE adapter in phase B presents it as a mount; the tree itself is plain Go and has no build tag.
package mount

import (
	"context"
	"errors"
	"time"
)

// Folder is a space the caller reaches, as GET /api/v1/folders lists it.
type Folder struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	RootNodeID string `json:"root_node_id"`
	Hidden     bool   `json:"hidden"`
}

// Node is one directory or file, as a listing or a change carries it. Only the parts the tree needs are kept.
type Node struct {
	ID         string    `json:"id"`
	ParentID   string    `json:"parent_id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	ETag       string    `json:"etag"`
	Size       int64     `json:"size"`
	SHA256     string    `json:"sha256"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Change is one entry of a space's changes feed.
type Change struct {
	NodeID  string `json:"node_id"`
	Removed bool   `json:"removed"`
	Relist  bool   `json:"relist"`
	Node    *Node  `json:"node,omitempty"`
}

// Usage is the caller's storage against its account's quota, as GET /api/v1/accounts/{acc}/usage reports it. Limited is
// false when the account has no quota, which the mount shows as a large fixed size.
type Usage struct {
	Limited bool
	Total   int64 // the quota, when Limited
	Used    int64
	Free    int64 // the bytes the quota leaves free, when Limited
}

// Feed is one page of a space's changes feed.
type Feed struct {
	Changes []Change `json:"changes"`
	Cursor  string   `json:"cursor"`
	HasMore bool     `json:"has_more"`
	// RetryAfter is the wait a 200 answer with Retry-After asks for: the server refused to hold the long poll. It is
	// a successful answer, not an error.
	RetryAfter time.Duration `json:"-"`
}

// The sentinels a caller can test with errors.Is. Each API method wraps the server's error around the one that fits.
var (
	ErrForbidden      = errors.New("forbidden")
	ErrNotFound       = errors.New("not found")
	ErrChanged        = errors.New("the file changed")
	ErrGone           = errors.New("the changes cursor is gone")
	ErrPrecondition   = errors.New("upload precondition failed")
	ErrAwaitingCommit = errors.New("upload awaits commit")
	ErrConflict       = errors.New("upload target conflicts")
	ErrNameTaken      = errors.New("upload name is taken")
	ErrQuota          = errors.New("storage quota exceeded")
	ErrTransient      = errors.New("temporary upload failure")
	// ErrInvalidTarget is a move the client refused before sending it: no retry can make it valid.
	ErrInvalidTarget = errors.New("invalid move target")
)

// UploadTarget is the destination checked by the resumable upload API.
type UploadTarget struct{ Folder, Parent, Name, OnConflict, IfMatch string }

// MoveTarget is the destination of an existing node.
type MoveTarget struct{ Folder, Parent, Name, OnConflict string }

// UploadStatus is the server's answer to a HEAD on an upload that asks for the completed answer.
type UploadStatus struct {
	// Completed is true when the server finished the upload. False means the upload is still open.
	Completed bool
	// NodeID and ETag name the file the finished upload made, as the server's own answer gives them. They are empty
	// when the caller may no longer read that file.
	NodeID, ETag string
}

// API is everything the mount asks the server. Every method honours ctx: its deadline cuts the call short.
type API interface {
	// Folders lists the spaces the caller reaches, every page.
	Folders(ctx context.Context) ([]Folder, error)
	// Shared lists the nodes shared with the caller, every page. An account key or a folder-list token is refused
	// with ErrForbidden.
	Shared(ctx context.Context) ([]Node, error)
	// Children lists a directory: parent is a fld_ id (a space's top level) or a nod_ id, every page.
	Children(ctx context.Context, parent string) ([]Node, error)
	CreateDirectory(ctx context.Context, folder, parent, name string) (Node, error)
	MoveNode(ctx context.Context, nodeID, etag string, target MoveTarget) (Node, error)
	DeleteNode(ctx context.Context, nodeID, etag string) error
	// ReadRange reads n bytes of a file from offset off, of the pinned version etag, whose whole size is size. It
	// answers ErrChanged when the server's version is not the one asked for.
	ReadRange(ctx context.Context, nodeID, etag string, off, n, size int64) ([]byte, error)
	// ChangesStart names the cursor a space's feed starts after.
	ChangesStart(ctx context.Context, folderID string) (string, error)
	// Changes reads a page after cursor. wait is the seconds to hold for a change, 0 for no hold. ErrGone is a
	// cursor below the prune mark.
	Changes(ctx context.Context, folderID, cursor string, wait int) (Feed, error)
	// Usage reads the caller's account quota and usage. A credential that reaches no account quota is refused.
	Usage(ctx context.Context) (Usage, error)
	CreateUpload(ctx context.Context, target UploadTarget, size int64) (uploadID, nodeID, nodeETag string, err error)
	UploadOffset(ctx context.Context, uploadID string) (int64, error)
	UploadPiece(ctx context.Context, uploadID string, off int64, piece []byte) (next int64, nodeID, nodeETag string, err error)
	CommitUpload(ctx context.Context, uploadID, name, onConflict string, ifMatch *string) (nodeID, nodeETag string, err error)
	DeleteUpload(ctx context.Context, uploadID string) error
	// CheckUpload asks whether an upload finished. A live upload answers Completed false; one that is gone, expired
	// or never finished answers ErrGone.
	CheckUpload(ctx context.Context, uploadID string) (UploadStatus, error)
	MaxPiece(ctx context.Context) (int64, error)
}
