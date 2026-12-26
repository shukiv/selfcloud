// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

func assertPrivateListCursor(t *testing.T, cursor, hiddenID, hiddenName string) {
	t.Helper()
	if !strings.HasPrefix(cursor, "l1_") {
		t.Fatalf("cursor = %q, want l1_", cursor)
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(cursor, "l1_"))
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if bytes.Contains(b, []byte(hiddenID)) || bytes.Contains(b, []byte(hiddenName)) {
		t.Fatalf("cursor exposes hidden row: %q", b)
	}
}

// TestRecentCursorHidesItsLastRawRow checks the real route with a revoked grant at the end of the raw page.
func TestRecentCursorHidesItsLastRawRow(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	visible := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/recent-visible.txt", "v")
	hidden := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/recent-hidden-name.txt", "h")
	next := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/recent-next.txt", "n")
	for i, n := range []nodeJSON{visible, hidden, next} {
		err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
			return tx.RecordEdit(context.Background(), fx.acc.ID, fx.ann.ID, n.ID, time.UnixMilli(int64(300-i*100)))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.c.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	// A page is filled from the rows behind a hidden one, so two items come back and nothing follows.
	both := decode[listResponse[recentItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/recent?limit=2", nil))
	if len(both.Items) != 2 || both.Items[0].ID != visible.ID || both.Items[1].ID != next.ID || both.NextCursor != "" {
		t.Fatalf("limit 2 page = %+v, want the visible and the next item and no cursor", both)
	}
	first := decode[listResponse[recentItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/recent?limit=1", nil))
	if len(first.Items) != 1 || first.Items[0].ID != visible.ID {
		t.Fatalf("first page = %+v", first)
	}
	assertPrivateListCursor(t, first.NextCursor, hidden.ID, hidden.Name)
	wantError(t, callSession(t, fx.s, fx.bobSess, "GET", "/api/v1/recent?limit=1&cursor="+url.QueryEscape(first.NextCursor), nil), 400, apierr.InvalidRequest)
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/starred?limit=1&cursor="+url.QueryEscape(first.NextCursor), nil), 400, apierr.InvalidRequest)
	second := decode[listResponse[recentItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/recent?limit=1&cursor="+url.QueryEscape(first.NextCursor), nil))
	if len(second.Items) != 1 || second.Items[0].ID != next.ID {
		t.Fatalf("second page = %+v, want %s", second, next.ID)
	}
}

// TestStarredCursorHidesItsLastRawRow checks paging after a revoked share in a starred page.
func TestStarredCursorHidesItsLastRawRow(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	visible := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/star-visible.txt", "v")
	hidden := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/star-hidden-name.txt", "h")
	next := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/star-next.txt", "n")
	for i, n := range []nodeJSON{visible, hidden, next} {
		err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
			return tx.InsertStar(context.Background(), fx.acc.ID, fx.ann.ID, n.ID, time.UnixMilli(int64(300-i*100)))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.c.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	both := decode[listResponse[starredItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/starred?limit=2", nil))
	if len(both.Items) != 2 || both.Items[0].ID != visible.ID || both.Items[1].ID != next.ID || both.NextCursor != "" {
		t.Fatalf("limit 2 page = %+v, want the visible and the next item and no cursor", both)
	}
	first := decode[listResponse[starredItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/starred?limit=1", nil))
	if len(first.Items) != 1 || first.Items[0].ID != visible.ID {
		t.Fatalf("first page = %+v", first)
	}
	assertPrivateListCursor(t, first.NextCursor, hidden.ID, hidden.Name)
	second := decode[listResponse[starredItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/starred?limit=1&cursor="+url.QueryEscape(first.NextCursor), nil))
	if len(second.Items) != 1 || second.Items[0].ID != next.ID {
		t.Fatalf("second page = %+v, want %s", second, next.ID)
	}
}

// TestPlayedCursorHidesItsLastRawRow checks that a revoked resume item is sealed while paging continues.
func TestPlayedCursorHidesItsLastRawRow(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	p := &playedFixture{sharingFixture: fx}
	p.v1 = putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/played-visible.mp4", "v")
	p.v2 = putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/played-next.mp4", "n")
	p.setPerm(t, p.c.ID, p.ann.ID, "viewer")
	hidden := putNode(t, p.s, p.key, p.fld.ID, "/a/c/played-hidden-name.mp4", "h")
	for i, n := range []nodeJSON{p.v1, hidden, p.v2} {
		err := p.s.store.Write(context.Background(), func(tx *store.Tx) error {
			return tx.SetMediaResume(context.Background(), p.acc.ID, p.ann.ID, n.ID,
				store.MediaResume{PositionMS: 1000, DurationMS: 60000}, time.UnixMilli(int64(300-i*100)))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	wantStatus(t, call(t, p.s, "DELETE", "/api/v1/nodes/"+p.c.ID+"/permissions/"+p.ann.ID, p.key, nil), 204)
	both := playedList(t, p, p.annSess, "limit=2")
	if ids := playedIDsOf(both); len(ids) != 2 || ids[0] != p.v1.ID || ids[1] != p.v2.ID || both.NextCursor != "" {
		t.Fatalf("limit 2 page IDs = %v, cursor %q; want both visible items and no cursor", ids, both.NextCursor)
	}
	first := playedList(t, p, p.annSess, "limit=1")
	if ids := playedIDsOf(first); len(ids) != 1 || ids[0] != p.v1.ID {
		t.Fatalf("first page IDs = %v", ids)
	}
	assertPrivateListCursor(t, first.NextCursor, hidden.ID, "played-hidden-name.mp4")
	second := playedList(t, p, p.annSess, "limit=1&cursor="+url.QueryEscape(first.NextCursor))
	if ids := playedIDsOf(second); len(ids) != 1 || ids[0] != p.v2.ID {
		t.Fatalf("second page IDs = %v", ids)
	}
}

// TestTrashCursorHidesItsLastRawRow checks paging over a root the caller cannot restore.
func TestTrashCursorHidesItsLastRawRow(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "editor")
	fx.s.trashScanLimit = 2
	visible := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/trash-visible.txt", "v")
	hidden := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/trash-hidden-name.txt", "h")
	next := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/trash-next.txt", "n")
	key, err := fx.s.store.APIKeyByHash(context.Background(), auth.HashKey(fx.key))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		n  nodeJSON
		by string
		at int64
	}{{visible, fx.ann.ID, 300}, {hidden, key.ID, 200}, {next, fx.ann.ID, 100}} {
		err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
			return tx.TrashNode(context.Background(), fx.acc.ID, x.n.ID, x.by, time.UnixMilli(x.at))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	firstRec := callSession(t, fx.s, fx.annSess, "GET", "/api/v1/trash?limit=2", nil)
	first := decode[listResponse[trashItemJSON]](t, firstRec)
	if len(first.Items) != 1 || first.Items[0].ID != visible.ID {
		t.Fatalf("first page = %+v", first)
	}
	assertPrivateListCursor(t, first.NextCursor, hidden.ID, hidden.Name)
	second := decode[listResponse[trashItemJSON]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/trash?limit=2&cursor="+url.QueryEscape(first.NextCursor), nil))
	if len(second.Items) != 1 || second.Items[0].ID != next.ID {
		t.Fatalf("second page = %+v, want %s", second, next.ID)
	}
}

// TestChildrenCursorHidesAnOutsiderShortcut checks that a hidden shortcut at the raw page boundary is sealed.
func TestChildrenCursorHidesAnOutsiderShortcut(t *testing.T) {
	t.Parallel()
	fx := newAnyoneFixture(t)
	visible := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/a-visible.txt", "v")
	target := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/shortcut-target.txt", "t")
	hiddenRec := call(t, fx.s, "POST", "/api/v1/nodes/"+fx.c.ID+"/shortcuts", fx.key,
		map[string]any{"target": target.ID, "name": "b-hidden-name"})
	wantStatus(t, hiddenRec, 201)
	hidden := decodeMap(t, hiddenRec)
	hiddenID, hiddenName := hidden["id"].(string), hidden["name"].(string)
	next := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/z-next.txt", "n")
	_, secret := fx.makeAnyone(t, fx.c.ID, nil)
	tok := fx.visitAnyone(t, secret, "")
	base := "/api/v1/nodes/" + fx.c.ID + "/children"
	first := decode[listResponse[nodeJSON]](t, call(t, fx.s, "GET", base+"?limit=2", tok, nil))
	if len(first.Items) != 1 || first.Items[0].ID != visible.ID {
		t.Fatalf("first page = %+v", first)
	}
	assertPrivateListCursor(t, first.NextCursor, hiddenID, hiddenName)
	second := decode[listResponse[nodeJSON]](t, call(t, fx.s, "GET", base+"?limit=2&cursor="+url.QueryEscape(first.NextCursor), tok, nil))
	if len(second.Items) != 2 || second.Items[0].ID != fx.sib.ID || second.Items[1].ID != next.ID {
		t.Fatalf("second page = %+v, want %s then %s", second, fx.sib.ID, next.ID)
	}
}
