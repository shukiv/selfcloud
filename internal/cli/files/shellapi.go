// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
)

// Entry is one item of a directory as the shell shows it.
type Entry struct {
	ID, Name, Kind string // Kind is "file" or "dir", as the server says
	Size           int64
	Modified       string // the server's modified_at, unchanged
	ETag           string // the node's version, including the quotes
}

// FolderEntry is one folder the credential reaches.
type FolderEntry struct{ ID, Name, Kind, Role string }

// ErrNoSuchItem is what Lookup wraps when the path names nothing in the folder.
var ErrNoSuchItem = errors.New("no such file or directory")

// errBadListingID stops a listing whose item id is not an id: the shell hands ids to one-shot commands, where
// a value such as --token-file=... would be read as a flag.
var errBadListingID = errors.New("the server's listing holds an item whose id is not a node id")

// itemNotFound keeps both the exit code and ErrNoSuchItem in one error.
type itemNotFound struct{ message string }

func (e *itemNotFound) Error() string { return e.message }

func (e *itemNotFound) Unwrap() []error {
	return []error{
		&exitcode.Error{Exit: exitcode.NotFound, Name: "not_found", Message: e.message},
		ErrNoSuchItem,
	}
}

// Dial resolves the connection from the global flags, as every file command does.
func Dial(g conn.Global, stderr io.Writer) (*conn.Conn, error) { return connect(g, stderr) }

// OwnFolderID returns the person's own personal folder. A credential that is not a device sign-in has none.
func OwnFolderID(ctx context.Context, c *conn.Conn) (string, error) {
	if c.Kind != profile.KindDevice {
		return "", folderRequired()
	}
	return ownFolder(ctx, c)
}

// Folders lists every folder the credential reaches, in the server's order.
func Folders(ctx context.Context, c *conn.Conn) ([]FolderEntry, error) {
	items, _, err := listPages(c, request{method: http.MethodGet, path: "/api/v1/folders"}, true)
	if err != nil {
		return nil, err
	}
	out := make([]FolderEntry, 0, len(items))
	for _, raw := range items {
		var v struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Kind string `json:"kind"`
			Role string `json:"role"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, errors.New("the server's folder list is not a list of folders")
		}
		if !id.Valid("fld", v.ID) {
			return nil, errors.New("the server's folder list holds a folder whose id is not a folder id")
		}
		out = append(out, FolderEntry{ID: v.ID, Name: v.Name, Kind: v.Kind, Role: v.Role})
	}
	return out, nil
}

// ReadDir lists a directory at an absolute path in a folder, following every page.
func ReadDir(ctx context.Context, c *conn.Conn, folderID, dir string) ([]Entry, error) {
	if !id.Valid("fld", folderID) {
		return nil, errors.New("no drive folder is chosen")
	}
	p, err := remotePath(dir)
	if err != nil {
		return nil, err
	}
	items, _, err := listPages(c, request{method: http.MethodGet, path: folderRoute(folderID, "/children"),
		query: url.Values{"path": {p}}}, true)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(items))
	for _, raw := range items {
		v, err := decodeNode(raw)
		if err != nil {
			return nil, err
		}
		if !id.Valid("nod", v.ID) {
			return nil, errBadListingID
		}
		out = append(out, Entry{ID: v.ID, Name: v.Name, Kind: v.Kind, Size: v.Size, Modified: v.ModifiedAt, ETag: v.ETag})
	}
	return out, nil
}

// Lookup finds the item at an absolute path in a folder, matching a name the way the API does: by its
// names.Clean key, so the case and the Unicode form need not match.
func Lookup(ctx context.Context, c *conn.Conn, folderID, p string) (Entry, error) {
	if p == "/" {
		return Entry{}, exitcode.Usagef("the folder's root is not an item")
	}
	pp, err := remotePath(p)
	if err != nil {
		return Entry{}, err
	}
	dir, base := path.Split(pp)
	if dir != "/" {
		dir = strings.TrimSuffix(dir, "/")
	}
	_, key, err := names.Clean(base)
	if err != nil {
		return Entry{}, exitcode.Usagef("a name in the path is not valid: %s", err)
	}
	entries, err := ReadDir(ctx, c, folderID, dir)
	if err != nil {
		return Entry{}, err
	}
	for _, e := range entries {
		if _, k, err := names.Clean(e.Name); err == nil && k == key {
			return e, nil
		}
	}
	return Entry{}, &itemNotFound{message: "the path names nothing in the folder"}
}
