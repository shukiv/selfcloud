// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
)

// readStall bounds a content read that stops moving: a range fetch is small, so a stall this long is a failure.
const readStall = 30 * time.Second

// realAPI is the API over the existing HTTP client. It pages with client.Do itself, so the context a caller gives,
// with its deadline, reaches every request.
type realAPI struct {
	c        *client.Client
	stream   func(context.Context, client.Request, time.Duration) (*client.StreamResponse, error)
	maxPiece int64
	limitsMu sync.Mutex
}

// NewAPI is the real API over the existing client.
func NewAPI(c *client.Client) API { return &realAPI{c: c} }

// listPage is the shape of every list answer: the items and the cursor of the next page.
type listPage struct {
	Items      []json.RawMessage `json:"items"`
	NextCursor string            `json:"next_cursor"`
}

// getJSON makes one GET and decodes its answer into v.
func (a *realAPI) getJSON(ctx context.Context, path string, q url.Values, v any) error {
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodGet, Path: path, Query: q, Accept: "application/json"})
	if err != nil {
		return mapAPIError(err)
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return errors.New("the server's answer is not the document expected")
	}
	return nil
}

// list reads every page at path and decodes each item into T.
func list[T any](ctx context.Context, a *realAPI, path string, q url.Values) ([]T, error) {
	var out []T
	cursor := ""
	for {
		query := url.Values{}
		for k, v := range q {
			query[k] = append([]string(nil), v...)
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page listPage
		if err := a.getJSON(ctx, path, query, &page); err != nil {
			return nil, err
		}
		for _, raw := range page.Items {
			var v T
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, errors.New("the server's answer is not the item expected")
			}
			out = append(out, v)
		}
		if page.NextCursor == "" {
			return out, nil
		}
		if page.NextCursor == cursor {
			return nil, errors.New("the server gave the same cursor twice; the listing stopped")
		}
		cursor = page.NextCursor
	}
}

// Folders lists the caller's spaces, every page.
func (a *realAPI) Folders(ctx context.Context) ([]Folder, error) {
	return list[Folder](ctx, a, "/api/v1/folders", nil)
}

// Shared lists the nodes shared with the caller, every page.
func (a *realAPI) Shared(ctx context.Context) ([]Node, error) {
	return list[Node](ctx, a, "/api/v1/shared", nil)
}

// Children lists a directory, every page. A fld_ id names a space's top level; a nod_ id names a directory node.
func (a *realAPI) Children(ctx context.Context, parent string) ([]Node, error) {
	if strings.HasPrefix(parent, "fld_") {
		return list[Node](ctx, a, "/api/v1/folders/"+parent+"/children", nil)
	}
	return list[Node](ctx, a, "/api/v1/nodes/"+parent+"/children", nil)
}

func (a *realAPI) CreateDirectory(ctx context.Context, folder, parent, name string) (Node, error) {
	clean, _, err := names.Clean(name)
	if err != nil || clean != name || !id.Valid("fld", folder) || !id.Valid("nod", parent) {
		return Node{}, errors.New("invalid directory target")
	}
	body, _ := json.Marshal(map[string]string{"parent": parent, "name": name})
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodPost, Path: "/api/v1/folders/" + folder + "/directories", Accept: "application/json", ContentType: "application/json", Body: body})
	if err != nil {
		return Node{}, mapAPIError(err)
	}
	var node Node
	if err := json.Unmarshal(resp.Body, &node); err != nil || !validNodeID(node.ID) || node.Kind != "dir" {
		return Node{}, errors.New("the server's answer is not the directory expected")
	}
	return node, nil
}

func (a *realAPI) MoveNode(ctx context.Context, nodeID, etag string, target MoveTarget) (Node, error) {
	clean, _, err := names.Clean(target.Name)
	if err != nil || clean != target.Name || !validNodeID(nodeID) || !id.Valid("fld", target.Folder) || !id.Valid("nod", target.Parent) || !validETag(etag) || (target.OnConflict != "fail" && target.OnConflict != "replace") {
		return Node{}, errors.New("invalid move target")
	}
	body, _ := json.Marshal(map[string]string{"folder": target.Folder, "parent": target.Parent, "name": target.Name, "on_conflict": target.OnConflict})
	h := http.Header{"If-Match": {etag}}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodPost, Path: "/api/v1/nodes/" + nodeID + "/move", Accept: "application/json", ContentType: "application/json", Header: h, Body: body})
	if err != nil {
		return Node{}, mapAPIError(err)
	}
	var node Node
	if err := json.Unmarshal(resp.Body, &node); err != nil || !validNodeID(node.ID) {
		return Node{}, errors.New("the server's answer is not the moved node expected")
	}
	return node, nil
}

func (a *realAPI) DeleteNode(ctx context.Context, nodeID, etag string) error {
	if !validNodeID(nodeID) || !validETag(etag) {
		return errors.New("invalid delete target")
	}
	_, err := a.c.Do(ctx, client.Request{Method: http.MethodDelete, Path: "/api/v1/nodes/" + nodeID, Header: http.Header{"If-Match": {etag}}})
	if err != nil {
		return mapAPIError(err)
	}
	return nil
}

// ReadRange reads n bytes of a file from off, of the pinned version, whose whole size is size. It sends Range and
// If-Match: the server answers 412 when the file no longer has that version, so a changed file is never read from the
// wrong bytes. It checks the answer as get.go does, but in its own small form.
func (a *realAPI) ReadRange(ctx context.Context, nodeID, etag string, off, n, size int64) ([]byte, error) {
	if n <= 0 {
		return []byte{}, nil
	}
	end := off + n - 1
	h := http.Header{}
	h.Set("Range", "bytes="+strconv.FormatInt(off, 10)+"-"+strconv.FormatInt(end, 10))
	h.Set("If-Match", etag)
	var stream func(context.Context, client.Request, time.Duration) (*client.StreamResponse, error)
	if a.stream != nil {
		stream = a.stream
	} else {
		stream = a.c.Stream
	}
	resp, err := stream(ctx, client.Request{Method: http.MethodGet, Path: "/api/v1/nodes/" + nodeID + "/content",
		Header: h}, readStall)
	if err != nil {
		return nil, mapAPIError(err)
	}
	defer resp.Body.Close()
	switch resp.Status {
	case http.StatusPartialContent:
		if et := resp.Header.Get("ETag"); et != "" && et != etag {
			return nil, ErrChanged
		}
		if !contentRangeIs(resp.Header.Get("Content-Range"), off, end, size) {
			return nil, errors.New("the server sent another range than the one asked for")
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, n+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != n {
			return nil, errors.New("the server sent another amount than the one asked for")
		}
		return data, nil
	case http.StatusOK:
		// The whole file came instead of the range. It is not read: another version is the file changed, and the same
		// version is a range the server ignored, which is an error rather than a wrong answer.
		et := resp.Header.Get("ETag")
		if et != "" && et != etag {
			return nil, ErrChanged
		}
		return nil, errors.New("the server sent the whole file instead of the range asked for")
	default:
		return nil, fmt.Errorf("the server answered %d to a range", resp.Status)
	}
}

// contentRangeIs reports whether h names exactly "bytes start-end/size".
func contentRangeIs(h string, start, end, size int64) bool {
	return h == "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10)
}

// ChangesStart names the cursor a space's feed starts after.
func (a *realAPI) ChangesStart(ctx context.Context, folderID string) (string, error) {
	var doc struct {
		Cursor string `json:"cursor"`
	}
	if err := a.getJSON(ctx, "/api/v1/changes/start", url.Values{"space": {folderID}}, &doc); err != nil {
		return "", err
	}
	return doc.Cursor, nil
}

// Changes reads one page of a space's feed.
func (a *realAPI) Changes(ctx context.Context, folderID, cursor string, wait int) (Feed, error) {
	q := url.Values{"space": {folderID}, "cursor": {cursor}}
	if wait > 0 {
		q.Set("wait", strconv.Itoa(wait))
	}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodGet, Path: "/api/v1/changes", Query: q,
		Accept: "application/json"})
	if err != nil {
		return Feed{}, mapAPIError(err)
	}
	var feed Feed
	if err := json.Unmarshal(resp.Body, &feed); err != nil {
		return Feed{}, errors.New("the server's answer is not a changes feed")
	}
	if h := resp.Header.Get("Retry-After"); h != "" {
		feed.RetryAfter = retryAfter(h)
	}
	return feed, nil
}

// Usage reads the caller's account quota and usage: whoami names the account, then the account usage route reports the
// totals. A credential that reaches no account is refused, and the mount keeps its fixed numbers.
func (a *realAPI) Usage(ctx context.Context) (Usage, error) {
	var who struct {
		Account *struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if err := a.getJSON(ctx, "/api/v1/whoami", nil, &who); err != nil {
		return Usage{}, err
	}
	if who.Account == nil || !id.Valid("acc", who.Account.ID) {
		return Usage{}, fmt.Errorf("%w: the credential reaches no account quota", ErrForbidden)
	}
	var doc struct {
		UsedBytes      int64  `json:"used_bytes"`
		QuotaBytes     *int64 `json:"quota_bytes"`
		AvailableBytes *int64 `json:"available_bytes"`
	}
	if err := a.getJSON(ctx, "/api/v1/accounts/"+who.Account.ID+"/usage", nil, &doc); err != nil {
		return Usage{}, err
	}
	out := Usage{Used: doc.UsedBytes}
	if doc.QuotaBytes != nil && *doc.QuotaBytes > 0 {
		out.Limited = true
		out.Total = *doc.QuotaBytes
		if doc.AvailableBytes != nil {
			out.Free = max(0, *doc.AvailableBytes)
		}
	}
	return out, nil
}

// retryAfter reads Retry-After as delay seconds or an HTTP date, capped at thirty seconds so a hostile or mistaken
// value cannot stall the feed. A value it cannot read is no wait.
func retryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if n, err := strconv.ParseInt(h, 10, 64); err == nil && n > 0 {
		if n > 30 {
			n = 30
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := time.Until(t); d > 0 {
			return min(d, 30*time.Second)
		}
	}
	return 0
}

// mapAPIError turns the client's error into the sentinel the tree tests, keeping the server's message.
func mapAPIError(err error) error {
	var ae *client.APIError
	if !errors.As(err, &ae) {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrTransient, err)
		}
		return err
	}
	if ae.Details["state"] == "awaiting_commit" {
		switch ae.Status {
		case http.StatusPreconditionFailed:
			return fmt.Errorf("%w: %w: %w: %w", ErrAwaitingCommit, ErrPrecondition, ErrChanged, err)
		case http.StatusConflict:
			if ae.Code == "name_taken" || strings.Contains(strings.ToLower(ae.Message), "name already exists here") {
				return fmt.Errorf("%w: %w: %w: %w", ErrAwaitingCommit, ErrNameTaken, ErrConflict, err)
			}
			return fmt.Errorf("%w: %w: %w", ErrAwaitingCommit, ErrConflict, err)
		}
	}
	switch ae.Status {
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrForbidden, ae.Message)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, ae.Message)
	case http.StatusGone:
		return fmt.Errorf("%w: %s", ErrGone, ae.Message)
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %w: %s", ErrPrecondition, ErrChanged, ae.Message)
	case http.StatusConflict:
		if ae.Code == "name_taken" || strings.Contains(strings.ToLower(ae.Message), "name already exists here") {
			return fmt.Errorf("%w: %w: %s", ErrNameTaken, ErrConflict, ae.Message)
		}
		return fmt.Errorf("%w: %s", ErrConflict, ae.Message)
	case http.StatusInsufficientStorage:
		if ae.Code == "quota_exceeded" || ae.Code == "storage_full" {
			return fmt.Errorf("%w: %s", ErrQuota, ae.Message)
		}
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("%w: %s", ErrTransient, ae.Message)
	}
	return err
}

const uploadRoute = "/api/v1/uploads"
const tusVersion = "1.0.0"

func uploadPath(id string) string { return uploadRoute + "/" + id }

// CreateUpload starts a fixed-length tus upload with the destination metadata.
func (a *realAPI) CreateUpload(ctx context.Context, t UploadTarget, size int64) (string, string, string, error) {
	if size < 0 || !id.Valid("fld", t.Folder) || (t.Parent != "" && !id.Valid("nod", t.Parent)) || t.Name == "" {
		return "", "", "", errors.New("invalid upload target")
	}
	clean, _, err := names.Clean(t.Name)
	if err != nil || clean != t.Name {
		return "", "", "", errors.New("invalid upload name")
	}
	if t.OnConflict != "" && t.OnConflict != "fail" && t.OnConflict != "rename" && t.OnConflict != "replace" {
		return "", "", "", errors.New("invalid upload conflict policy")
	}
	if t.IfMatch != "" && !validETag(t.IfMatch) {
		return "", "", "", errors.New("invalid upload ETag")
	}
	meta := map[string]string{"folder": t.Folder, "name": t.Name, "on_conflict": t.OnConflict}
	if t.IfMatch != "" {
		meta["on_conflict"] = "replace"
	} else if t.OnConflict == "" {
		meta["on_conflict"] = "fail"
	}
	if t.Parent != "" {
		meta["parent"] = t.Parent
	}
	if t.IfMatch != "" {
		meta["if_match"] = t.IfMatch
		meta["on_conflict"] = "replace"
	}
	var fields []string
	for _, k := range []string{"folder", "parent", "name", "on_conflict", "if_match"} {
		if v, ok := meta[k]; ok {
			fields = append(fields, k+" "+base64.StdEncoding.EncodeToString([]byte(v)))
		}
	}
	h := http.Header{"Tus-Resumable": {tusVersion}, "Upload-Length": {strconv.FormatInt(size, 10)},
		"Upload-Metadata": {strings.Join(fields, ",")}}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodPost, Path: uploadRoute, Accept: "application/json", Header: h})
	if err != nil {
		return "", "", "", mapUploadError(err)
	}
	if node := resp.Header.Get("Selfcloud-Node-ID"); node != "" {
		if !id.Valid("nod", node) {
			return "", "", "", errors.New("the upload answer names an invalid node")
		}
		return "", node, acceptedETag(resp.Header.Get("Selfcloud-Node-ETag")), nil
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", "", "", errors.New("the upload answer names no upload")
	}
	u, err := url.Parse(loc)
	if err != nil {
		return "", "", "", errors.New("the upload answer has an invalid location")
	}
	upl := strings.TrimPrefix(u.Path, uploadRoute+"/")
	if !id.Valid("upl", upl) {
		return "", "", "", errors.New("the upload answer names no valid upload")
	}
	return upl, "", "", nil
}

func (a *realAPI) UploadOffset(ctx context.Context, uploadID string) (int64, error) {
	if !id.Valid("upl", uploadID) {
		return 0, errors.New("invalid upload id")
	}
	h := http.Header{"Tus-Resumable": {tusVersion}}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodHead, Path: uploadPath(uploadID), Header: h})
	if err != nil {
		return 0, mapUploadError(err)
	}
	n, err := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("the upload answer has an invalid offset")
	}
	return n, nil
}

func (a *realAPI) UploadPiece(ctx context.Context, uploadID string, off int64, b []byte) (int64, string, string, error) {
	n := int64(len(b))
	if !id.Valid("upl", uploadID) || n <= 0 || n > 64<<20 || off < 0 {
		return 0, "", "", errors.New("invalid upload range")
	}
	checksum := sha256.Sum256(b)
	h := http.Header{"Tus-Resumable": {tusVersion}, "Upload-Offset": {strconv.FormatInt(off, 10)},
		"Upload-Checksum": {"sha256 " + base64.StdEncoding.EncodeToString(checksum[:])}}
	stream := a.stream
	if stream == nil {
		stream = a.c.Stream
	}
	resp, err := stream(ctx, client.Request{Method: http.MethodPatch, Path: uploadPath(uploadID), Header: h,
		ContentType: "application/offset+octet-stream", Upload: bytes.NewReader(b), UploadLength: n}, readStall)
	if err != nil {
		return 0, "", "", mapUploadError(err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	next, err := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || next < off || next > off+n {
		return 0, "", "", errors.New("the upload answer has an invalid offset")
	}
	node := resp.Header.Get("Selfcloud-Node-ID")
	if node != "" && !id.Valid("nod", node) {
		return 0, "", "", errors.New("the upload answer names an invalid node")
	}
	return next, node, acceptedETag(resp.Header.Get("Selfcloud-Node-ETag")), nil
}

func (a *realAPI) CommitUpload(ctx context.Context, uploadID, name, onConflict string, ifMatch *string) (string, string, error) {
	if !id.Valid("upl", uploadID) {
		return "", "", errors.New("invalid upload id")
	}
	if name != "" {
		clean, _, err := names.Clean(name)
		if err != nil || clean != name {
			return "", "", errors.New("invalid upload name")
		}
	}
	if onConflict != "" && onConflict != "fail" && onConflict != "rename" && onConflict != "replace" {
		return "", "", errors.New("invalid upload conflict policy")
	}
	if ifMatch != nil && *ifMatch != "" && !validETag(*ifMatch) {
		return "", "", errors.New("invalid upload ETag")
	}
	body := map[string]any{}
	if name != "" {
		body["name"] = name
	}
	if onConflict != "" {
		body["on_conflict"] = onConflict
	}
	if ifMatch != nil {
		body["if_match"] = *ifMatch
	}
	b, _ := json.Marshal(body)
	h := http.Header{"Tus-Resumable": {tusVersion}}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodPost, Path: uploadPath(uploadID) + "/commit", Accept: "application/json", ContentType: "application/json", Header: h, Body: b})
	if err != nil {
		return "", "", mapUploadError(err)
	}
	if node := resp.Header.Get("Selfcloud-Node-ID"); node != "" {
		if !id.Valid("nod", node) {
			return "", "", errors.New("the commit answer names an invalid node")
		}
		return node, acceptedETag(resp.Header.Get("Selfcloud-Node-ETag")), nil
	}
	var doc struct {
		ID   string `json:"id"`
		ETag string `json:"etag"`
	}
	if json.Unmarshal(resp.Body, &doc) == nil && id.Valid("nod", doc.ID) {
		return doc.ID, acceptedETag(doc.ETag), nil
	}
	return "", "", errors.New("the commit answer names no node")
}

func acceptedETag(etag string) string {
	if validETag(etag) {
		return etag
	}
	return ""
}

func (a *realAPI) DeleteUpload(ctx context.Context, uploadID string) error {
	if !id.Valid("upl", uploadID) {
		return errors.New("invalid upload id")
	}
	_, err := a.c.Do(ctx, client.Request{Method: http.MethodDelete, Path: uploadPath(uploadID), Header: http.Header{"Tus-Resumable": {tusVersion}}})
	if err != nil {
		return mapUploadError(err)
	}
	return nil
}

// CheckUpload sends the HEAD that asks for the completed answer. The server answers the state header "completed" with
// the file's ID and ETag for an upload that finished; a live upload answers as a plain HEAD does.
func (a *realAPI) CheckUpload(ctx context.Context, uploadID string) (UploadStatus, error) {
	if !id.Valid("upl", uploadID) {
		return UploadStatus{}, errors.New("invalid upload id")
	}
	h := http.Header{"Tus-Resumable": {tusVersion}, "Selfcloud-Upload-Completed": {"1"}}
	resp, err := a.c.Do(ctx, client.Request{Method: http.MethodHead, Path: uploadPath(uploadID), Header: h})
	if err != nil {
		return UploadStatus{}, mapUploadError(err)
	}
	if resp.Header.Get("Selfcloud-Upload-State") != "completed" {
		return UploadStatus{}, nil
	}
	st := UploadStatus{Completed: true}
	if node := resp.Header.Get("Selfcloud-Node-ID"); id.Valid("nod", node) {
		st.NodeID, st.ETag = node, acceptedETag(resp.Header.Get("Selfcloud-Node-ETag"))
	}
	return st, nil
}

func (a *realAPI) MaxPiece(ctx context.Context) (int64, error) {
	a.limitsMu.Lock()
	defer a.limitsMu.Unlock()
	if a.maxPiece > 0 {
		return a.maxPiece, nil
	}
	var doc struct {
		Limits struct {
			MaxChunkSize int64 `json:"max_chunk_size"`
		} `json:"limits"`
	}
	if err := a.getJSON(ctx, "/api/v1/info", nil, &doc); err != nil {
		return 0, err
	}
	if doc.Limits.MaxChunkSize <= 0 {
		return 0, errors.New("the server gives no upload piece limit")
	}
	a.maxPiece = doc.Limits.MaxChunkSize
	return a.maxPiece, nil
}

func mapUploadError(err error) error {
	mapped := mapAPIError(err)
	if errors.Is(mapped, ErrNotFound) {
		return fmt.Errorf("%w: %v", ErrGone, mapped)
	}
	return mapped
}
