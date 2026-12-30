// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// Node is one drive node as the seam returns it. Raw is the server's JSON object, unchanged, so --json output can
// print it as today.
type Node struct {
	ID, FolderID, ParentID string
	Name, Kind             string // Kind is "file" or "dir", as the server says
	Size                   int64
	Modified               string // modified_at as the server sends it
	Raw                    json.RawMessage
}

// Drive exposes typed operations on a connected drive client.
type Drive struct{ C *conn.Conn }

// Conflict is what a move or copy does when the destination name exists (the API's on_conflict).
type Conflict string

const (
	// ConflictFail makes the server refuse a name conflict (its default).
	ConflictFail Conflict = ""
	// ConflictRename makes the server choose a name such as "name (1).ext".
	ConflictRename Conflict = "rename"
	// ConflictReplace replaces a node with the same name.
	ConflictReplace Conflict = "replace"
)

// Dest names a destination directory: ParentID (nod_...) or an absolute Path, with FolderID optional exactly as
// the mv/cp --folder flag works today (destination() in place.go).
type Dest struct{ FolderID, ParentID, Path string }

// ListPage is one page of a flat list; Next is the cursor for the next page ("" at the end).
type ListPage struct {
	Items []Node
	Next  string
}

// SearchQuery carries the values sent by the search command's flags and positional query.
type SearchQuery struct {
	Query, In, Kind, Type string
	Ext                   []string
	ModifiedAfter         string
	ModifiedBefore        string
	CreatedAfter          string
	CreatedBefore         string
	Newest, Starred       bool
	Shared                bool
	SizeMin, SizeMax      string
	Labels                []string
	Scope                 string
	Limit                 int
	LimitSet              bool
}

// SharedQuery carries the filters for the shared-with-me list.
type SharedQuery struct{ Recent bool }

// ListQuery carries the filters for the starred and recent lists.
type ListQuery struct{ Type, ModifiedAfter, ModifiedBefore string }

// MkdirOptions carries the folder root or parent, or the path form used by mkdir --parents.
type MkdirOptions struct {
	FolderID, ParentID, Path, Name string
	Parents                        bool
}

// Rename changes a node's name in its current directory.
func (d Drive) Rename(ctx context.Context, nodeID, name string) (Node, error) {
	if _, err := nodeArg(nodeID); err != nil {
		return Node{}, err
	}
	if err := checkName(name); err != nil {
		return Node{}, err
	}
	r, err := jsonRequest(http.MethodPatch, nodeRoute(nodeID, ""), map[string]string{"name": name})
	if err != nil {
		return Node{}, err
	}
	return seamNode(ctx, d.C, r)
}

// Move moves a node to a directory, optionally under a new name or conflict policy.
func (d Drive) Move(ctx context.Context, nodeID string, to Dest, name string, on Conflict) (Node, error) {
	return transferNode(ctx, d.C, nodeID, to, name, on, "/move")
}

// Copy copies a node to a directory, optionally under a new name or conflict policy.
func (d Drive) Copy(ctx context.Context, nodeID string, to Dest, name string, on Conflict) (Node, error) {
	return transferNode(ctx, d.C, nodeID, to, name, on, "/copy")
}

func transferNode(ctx context.Context, c *conn.Conn, nodeID string, to Dest, name string, on Conflict, suffix string) (Node, error) {
	if _, err := nodeArg(nodeID); err != nil {
		return Node{}, err
	}
	if name != "" {
		if err := checkName(name); err != nil {
			return Node{}, err
		}
	}
	if on != ConflictFail && on != ConflictRename && on != ConflictReplace {
		return Node{}, exitcode.Usagef("on_conflict is fail, rename or replace")
	}
	body := map[string]any{}
	switch {
	case to.Path != "" && to.ParentID == "":
		p, err := remotePath(to.Path)
		if err != nil {
			return Node{}, err
		}
		body["path"] = p
	case to.ParentID != "" && to.Path == "":
		pid, err := nodeArg(to.ParentID)
		if err != nil {
			return Node{}, err
		}
		body["parent"] = pid
	default:
		return Node{}, exitcode.Usagef("a destination is a node id or an absolute path")
	}
	if to.FolderID != "" {
		fid, err := folderArg(to.FolderID)
		if err != nil {
			return Node{}, err
		}
		body["folder"] = fid
	}
	if name != "" {
		body["name"] = name
	}
	if on != ConflictFail {
		body["on_conflict"] = string(on)
	}
	r, err := jsonRequest(http.MethodPost, nodeRoute(nodeID, suffix), body)
	if err != nil {
		return Node{}, err
	}
	return seamNode(ctx, c, r)
}

// Mkdir creates a directory at a folder path or under a parent directory.
func (d Drive) Mkdir(ctx context.Context, o MkdirOptions) (Node, error) {
	fid, err := folderArg(o.FolderID)
	if err != nil {
		return Node{}, err
	}
	body := map[string]any{}
	switch {
	case o.ParentID != "":
		if o.Path != "" || o.Parents {
			return Node{}, exitcode.Usagef("give a parent and a name, or a path, not both")
		}
		pid, err := nodeArg(o.ParentID)
		if err != nil {
			return Node{}, err
		}
		if err := checkName(o.Name); err != nil {
			return Node{}, err
		}
		body["parent"], body["name"] = pid, o.Name
	case o.Path != "":
		p, err := remotePath(o.Path)
		if err != nil {
			return Node{}, err
		}
		if p == "/" {
			return Node{}, exitcode.Usagef("the path names the folder's root, which already exists")
		}
		body["path"] = p
		body["parents"] = o.Parents
	default:
		return Node{}, exitcode.Usagef("mkdir needs a path or a parent and name")
	}
	r, err := jsonRequest(http.MethodPost, folderRoute(fid, "/directories"), body)
	if err != nil {
		return Node{}, err
	}
	return seamNode(ctx, d.C, r)
}

// Trash moves one node to the Trash.
func (d Drive) Trash(ctx context.Context, nodeID string) error {
	return d.TrashVersion(ctx, nodeID, "")
}

// TrashVersion moves a node to the Trash only if its version still matches etag. An empty etag skips the check.
func (d Drive) TrashVersion(ctx context.Context, nodeID, etag string) error {
	if _, err := nodeArg(nodeID); err != nil {
		return err
	}
	r := request{method: http.MethodDelete, path: nodeRoute(nodeID, "")}
	if etag != "" {
		r.header = http.Header{"If-Match": {etag}}
	}
	_, err := sendContext(ctx, d.C, r)
	return err
}

// Ancestors returns the node's reachable parent directories, topmost first.
func (d Drive) Ancestors(ctx context.Context, nodeID string) ([]Node, error) {
	if _, err := nodeArg(nodeID); err != nil {
		return nil, err
	}
	resp, err := sendContext(ctx, d.C, request{method: http.MethodGet, path: nodeRoute(nodeID, "/ancestors")})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Ancestors []json.RawMessage `json:"ancestors"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return nil, errors.New("the server's answer is not an ancestors list")
	}
	return nodes(doc.Ancestors)
}

// Children returns one page of a directory node's children, as the drive's folder listings do.
func (d Drive) Children(ctx context.Context, nodeID, cursor string) (ListPage, error) {
	if _, err := nodeArg(nodeID); err != nil {
		return ListPage{}, err
	}
	return listSeam(ctx, d.C, nodeRoute(nodeID, "/children"), nil, cursor)
}

// Starred returns one page of the caller's starred nodes.
func (d Drive) Starred(ctx context.Context, q ListQuery, cursor string) (ListPage, error) {
	query, err := listValues(q)
	if err != nil {
		return ListPage{}, err
	}
	return listSeam(ctx, d.C, "/api/v1/starred", query, cursor)
}

// Recent returns one page of the caller's recently viewed or edited nodes.
func (d Drive) Recent(ctx context.Context, q ListQuery, cursor string) (ListPage, error) {
	query, err := listValues(q)
	if err != nil {
		return ListPage{}, err
	}
	return listSeam(ctx, d.C, "/api/v1/recent", query, cursor)
}

func listValues(q ListQuery) (url.Values, error) {
	query := url.Values{}
	if q.Type != "" {
		query.Set("type", q.Type)
	}
	for _, pair := range []struct{ input, key string }{{q.ModifiedAfter, "modified_after"}, {q.ModifiedBefore, "modified_before"}} {
		if pair.input != "" {
			ms, err := epochMilli(pair.input)
			if err != nil {
				return nil, err
			}
			query.Set(pair.key, ms)
		}
	}
	return query, nil
}

// SharedWithMe returns one page of nodes shared with the caller.
func (d Drive) SharedWithMe(ctx context.Context, q SharedQuery, cursor string) (ListPage, error) {
	query := url.Values{}
	if q.Recent {
		query.Set("order", "recent")
	}
	return listSeam(ctx, d.C, "/api/v1/shared", query, cursor)
}

// Search returns one page matching the query and its filters.
func (d Drive) Search(ctx context.Context, q SearchQuery, cursor string) (ListPage, error) {
	query, err := searchValues(q)
	if err != nil {
		return ListPage{}, err
	}
	if q.Query == "" && !searchHasFilter(query) {
		return ListPage{}, exitcode.Usagef("search needs a query or a filter")
	}
	return listSeam(ctx, d.C, "/api/v1/search", query, cursor)
}

func searchValues(q SearchQuery) (url.Values, error) {
	switch q.In {
	case "", "name", "content":
	default:
		return nil, exitcode.Usagef("--in is name or content")
	}
	if q.In == "content" && q.Query == "" {
		return nil, exitcode.Usagef("--in content needs a query")
	}
	switch q.Kind {
	case "", "file", "dir", "shortcut":
	default:
		return nil, exitcode.Usagef("--kind is file, dir or shortcut")
	}
	if len(q.Labels) > 4 {
		return nil, exitcode.Usagef("search takes at most 4 --label filters")
	}
	for _, label := range q.Labels {
		field, value, ok := strings.Cut(label, ":")
		if !ok || field == "" || value == "" {
			return nil, exitcode.Usagef("a label filter is written FIELD:VALUE")
		}
	}
	nExts := 0
	for _, v := range q.Ext {
		nExts += len(strings.Split(v, ","))
	}
	if nExts > 8 {
		return nil, exitcode.Usagef("search takes at most 8 --ext values")
	}
	if q.LimitSet && (q.Limit < 1 || q.Limit > 50) {
		return nil, exitcode.Usagef("--limit is between 1 and 50")
	}
	if q.Scope != "" {
		if _, err := nodeArg(q.Scope); err != nil {
			return nil, err
		}
	}
	query := url.Values{}
	if q.Query != "" {
		query.Set("q", q.Query)
	}
	if q.In != "" {
		query.Set("in", q.In)
	}
	if q.Kind != "" {
		query.Set("kind", q.Kind)
	}
	if q.Type != "" {
		query.Set("type", q.Type)
	}
	if len(q.Ext) > 0 {
		query.Set("ext", strings.Join(q.Ext, ","))
	}
	for _, pair := range []struct{ input, key string }{{q.ModifiedAfter, "modified_after"}, {q.ModifiedBefore, "modified_before"}, {q.CreatedAfter, "created_after"}, {q.CreatedBefore, "created_before"}} {
		if pair.input != "" {
			ms, err := epochMilli(pair.input)
			if err != nil {
				return nil, err
			}
			query.Set(pair.key, ms)
		}
	}
	if q.Newest {
		query.Set("order", "newest")
	}
	if q.Starred {
		query.Set("starred", "true")
	}
	if q.Shared {
		query.Set("shared", "true")
	}
	for _, pair := range []struct{ input, flag, key string }{{q.SizeMin, "--size-min", "size_min"}, {q.SizeMax, "--size-max", "size_max"}} {
		if pair.input != "" {
			n, err := searchSize(pair.flag, pair.input)
			if err != nil {
				return nil, err
			}
			query.Set(pair.key, n)
		}
	}
	for _, label := range q.Labels {
		query.Add("label", label)
	}
	if q.Scope != "" {
		query.Set("scope", q.Scope)
	}
	if q.LimitSet {
		query.Set("limit", strconv.Itoa(q.Limit))
	}
	return query, nil
}

func listSeam(ctx context.Context, c *conn.Conn, path string, query url.Values, cursor string) (ListPage, error) {
	if query == nil {
		query = url.Values{}
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	resp, err := sendContext(ctx, c, request{method: http.MethodGet, path: path, query: query})
	if err != nil {
		return ListPage{}, err
	}
	var doc struct {
		Items []json.RawMessage `json:"items"`
		Next  string            `json:"next_cursor"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return ListPage{}, errors.New("the server's answer is not a list")
	}
	items, err := nodes(doc.Items)
	if err != nil {
		return ListPage{}, err
	}
	return ListPage{Items: items, Next: doc.Next}, nil
}

func seamNode(ctx context.Context, c *conn.Conn, r request) (Node, error) {
	resp, err := sendContext(ctx, c, r)
	if err != nil {
		return Node{}, err
	}
	return nodeFromRaw(resp.Body)
}

func nodes(raws []json.RawMessage) ([]Node, error) {
	items := make([]Node, 0, len(raws))
	for _, raw := range raws {
		n, err := nodeFromRaw(raw)
		if err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	return items, nil
}

func nodeFromRaw(raw json.RawMessage) (Node, error) {
	var v struct {
		ID       string  `json:"id"`
		FolderID string  `json:"folder_id"`
		ParentID *string `json:"parent_id"`
		Name     string  `json:"name"`
		Kind     string  `json:"kind"`
		Size     int64   `json:"size"`
		Modified string  `json:"modified_at"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return Node{}, errors.New("the server's answer is not a node")
	}
	parent := ""
	if v.ParentID != nil {
		parent = *v.ParentID
	}
	return Node{ID: v.ID, FolderID: v.FolderID, ParentID: parent, Name: v.Name, Kind: v.Kind, Size: v.Size, Modified: v.Modified, Raw: append(json.RawMessage(nil), raw...)}, nil
}
