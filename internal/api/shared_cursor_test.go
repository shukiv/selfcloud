// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// cursorHolds reports whether id is in the cursor as plain text or as the base64 text of the plain cursor.
func cursorHolds(cursor, id string) bool {
	if strings.Contains(cursor, id) {
		return true
	}
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(strings.TrimRight(cursor, "=")); err == nil && strings.Contains(string(b), id) {
			return true
		}
	}
	return false
}

func sharedIDs(l listResponse[sharedItem]) []string {
	ids := make([]string, len(l.Items))
	for i, it := range l.Items {
		ids[i] = it.ID
	}
	slices.Sort(ids)
	return ids
}

// TestSharedCursorIsSealed: the next_cursor of the shared list holds no node ID, and following it gives the rest.
func TestSharedCursorIsSealed(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	all := decode[listResponse[sharedItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/shared", nil))
	want := sharedIDs(all)
	if len(want) != 2 {
		t.Fatalf("shared list = %v, want 2 items", want)
	}
	first := decode[listResponse[sharedItem]](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/shared?limit=1", nil))
	if first.NextCursor == "" || len(first.Items) != 1 {
		t.Fatalf("first page = %+v", first)
	}
	if strings.Contains(first.NextCursor, "nod_") {
		t.Fatalf("next_cursor %q holds a node ID", first.NextCursor)
	}
	if !strings.HasPrefix(first.NextCursor, "l1_") {
		t.Fatalf("next_cursor = %q, want a sealed l1_ cursor", first.NextCursor)
	}
	second := decode[listResponse[sharedItem]](t, callSession(t, fx.s, fx.annSess, "GET",
		"/api/v1/shared?limit=1&cursor="+url.QueryEscape(first.NextCursor), nil))
	got := append(sharedIDs(first), sharedIDs(second)...)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("pages hold %v, want %v", got, want)
	}
}

// TestSharedCursorRefusesOtherCursors: a cursor of another list or another user, or a plain one, is the same
// invalid_request the recent list gives.
func TestSharedCursorRefusesOtherCursors(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	get := func(t *testing.T, sess testSession, cursor string) {
		t.Helper()
		wantError(t, callSession(t, fx.s, sess, "GET", "/api/v1/shared?limit=1&cursor="+url.QueryEscape(cursor), nil),
			400, apierr.InvalidRequest)
	}
	for name, list := range map[string]string{"recent": "recent", "starred": "starred"} {
		tok, err := fx.s.sealListCursor(list, fx.ann.ID, fx.b.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(name, func(t *testing.T) { get(t, fx.annSess, tok) })
	}
	other, err := fx.s.sealListCursor("shared", fx.bob.ID, fx.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("another user", func(t *testing.T) { get(t, fx.annSess, other) })
	t.Run("plain", func(t *testing.T) { get(t, fx.annSess, fx.b.ID) })
}

// TestSharedCursorHidesOutsideItemsFromAScopedToken: a token confined to one folder never receives a cursor that
// carries the ID of an item shared with its user in another folder, and its pages hold only reached items.
func TestSharedCursorHidesOutsideItemsFromAScopedToken(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	x := mkdirs(t, fx.s, fx.key, other.ID, "/x")
	y := mkdirs(t, fx.s, fx.key, other.ID, "/y")
	outside := []string{fx.b.ID, fx.c.ID}
	inside := []string{x.ID, y.ID}
	for _, id := range append(slices.Clone(outside), inside...) {
		fx.setPerm(t, id, fx.ann.ID, "viewer")
	}
	tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"folders": []string{other.ID}, "user": fx.ann.ID})
	var seen []string
	cursor := ""
	for range 10 {
		path := "/api/v1/shared?limit=1"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page := decode[listResponse[sharedItem]](t, call(t, fx.s, "GET", path, tok, nil))
		seen = append(seen, sharedIDs(page)...)
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
		for _, id := range outside {
			if cursorHolds(cursor, id) {
				t.Fatalf("cursor %q carries the ID of %s, outside the token's folders", cursor, id)
			}
		}
	}
	if cursor != "" {
		t.Fatal("the shared list did not end")
	}
	slices.Sort(seen)
	if want := slices.Sorted(slices.Values(inside)); !slices.Equal(seen, want) {
		t.Fatalf("token saw %v, want %v", seen, want)
	}
}
