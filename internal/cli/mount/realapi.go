// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

// readStall bounds a content read that stops moving: a range fetch is small, so a stall this long is a failure.
const readStall = 30 * time.Second

// realAPI is the API over the existing HTTP client. It pages with client.Do itself, so the context a caller gives,
// with its deadline, reaches every request.
type realAPI struct {
	c      *client.Client
	stream func(context.Context, client.Request, time.Duration) (*client.StreamResponse, error)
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
		return err
	}
	switch ae.Status {
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrForbidden, ae.Message)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, ae.Message)
	case http.StatusGone:
		return fmt.Errorf("%w: %s", ErrGone, ae.Message)
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%w: %s", ErrChanged, ae.Message)
	}
	return err
}
