// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// The two lists here, Shared with me and Trash, apply their type and modified filters after the reach check, as
// Starred, Recent and Played do (list_reach_filter_test.go). Shared with me is read in both orders.
var sharedOrders = []string{"", "order=recent"}

// joinQuery joins two query strings.
func joinQuery(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "&" + b
}

// shareAs gives ann a viewer permission on each node, in order, a few milliseconds apart so that the recent order lists
// the last one first.
func shareAs(t *testing.T, fx *sharingFixture, ids ...string) {
	t.Helper()
	for _, id := range ids {
		time.Sleep(3 * time.Millisecond)
		fx.setPerm(t, id, fx.ann.ID, "viewer")
	}
}

// trashAt trashes a node as the user (or key) by, at the given Unix milliseconds.
func trashAt(t *testing.T, fx *sharingFixture, id, by string, ms int64) {
	t.Helper()
	err := fx.s.store.Write(t.Context(), func(tx *store.Tx) error {
		return tx.TrashNode(t.Context(), fx.acc.ID, id, by, time.UnixMilli(ms))
	})
	if err != nil {
		t.Fatal(err)
	}
}

// otherKeyID is the ID of the account key, a trasher that is not ann.
func otherKeyID(t *testing.T, fx *sharingFixture) string {
	t.Helper()
	k, err := fx.s.store.APIKeyByHash(t.Context(), auth.HashKey(fx.key))
	if err != nil {
		t.Fatal(err)
	}
	return k.ID
}

// sharedReach is ann with three PDFs shared with her and three videos (hidden), the newest shares, which she cannot reach
// because they are in the trash (a share row outlives its node's trashing). There are more hidden rows than the page
// limit the tests read at, which is what the old SQL filter showed through: a filter the hidden rows match filled the
// page with them and carried a cursor.
type sharedReach struct {
	*sharingFixture
	hidden  []nodeJSON
	visible []nodeJSON
}

func newSharedReach(t *testing.T) *sharedReach {
	t.Helper()
	fx := newSharingFixture(t)
	sr := &sharedReach{sharingFixture: fx}
	for i := 1; i <= 3; i++ {
		sr.visible = append(sr.visible, putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/v%d.pdf", i), "pdf"))
		shareAs(t, fx, sr.visible[i-1].ID)
	}
	for i := 1; i <= 3; i++ {
		x := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/x%d.mp4", i), "video")
		sr.hidden = append(sr.hidden, x)
		shareAs(t, fx, x.ID)
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+x.ID, fx.key, nil), 204)
	}
	return sr
}

// TestSharedFiltersDoNotRevealHiddenRows: three shared videos are in the trash, so ann cannot reach them, and her PDFs
// match neither filter below. A filter the hidden rows match and one they do not match give the same page shape, first
// page to last, in both orders and at limits below and above the hidden count; so do a modified range that covers the
// hidden rows' time and one past it. The old SQL filter filled a page with the hidden rows and carried a cursor for the
// one they matched only.
func TestSharedFiltersDoNotRevealHiddenRows(t *testing.T) {
	t.Parallel()
	sr := newSharedReach(t)
	mod := sr.hidden[0].ModifiedAt.UnixMilli()
	for _, order := range sharedOrders {
		for _, limit := range []int{1, 2, 3} {
			matched, _ := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared", joinQuery(order, "type=video"), limit)
			other, _ := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared", joinQuery(order, "type=audio"), limit)
			if !reflect.DeepEqual(matched, other) {
				t.Errorf("shared %q limit %d: the filter the hidden rows match pages as %v, the one they do not as %v",
					order, limit, matched, other)
			}
			in, _ := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared",
				joinQuery(order, fmt.Sprintf("modified_after=%d&type=video", mod-1000)), limit)
			out, _ := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared",
				joinQuery(order, fmt.Sprintf("modified_after=%d&type=video", mod+1000000)), limit)
			if !reflect.DeepEqual(in, out) {
				t.Errorf("shared %q limit %d: a range over the hidden rows pages as %v, a range past them as %v", order, limit, in, out)
			}
		}
	}
}

// TestSharedFiltersKeepVisibleMatches: a visible row that matches shows, one that does not match does not, and the hidden X
// is never listed, in both orders and at every page size.
func TestSharedFiltersKeepVisibleMatches(t *testing.T) {
	t.Parallel()
	sr := newSharedReach(t)
	want := map[string]bool{}
	for _, v := range sr.visible {
		want[v.ID] = true
	}
	for _, order := range sharedOrders {
		for _, q := range []string{"", "type=pdf"} {
			for _, limit := range []int{1, 2, 50} {
				_, ids := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared", joinQuery(order, q), limit)
				got := map[string]bool{}
				for _, id := range ids {
					got[id] = true
				}
				if len(ids) != 3 || !reflect.DeepEqual(got, want) {
					t.Errorf("shared %q?%s limit %d: %v, want the three PDFs", order, q, limit, ids)
				}
			}
		}
		for _, q := range []string{"type=video", "type=audio"} {
			if _, ids := reachWalk(t, sr.sharingFixture, sr.annSess, "/api/v1/shared", joinQuery(order, q), 50); len(ids) != 0 {
				t.Errorf("shared %q?%s lists %v; want nothing", order, q, ids)
			}
		}
	}
}

// TestSharedScanCap: more hidden rows than one page scans (10 for a limit of 1) are shared with ann, and her one PDF is the
// oldest share. The first page is empty and carries a cursor whichever filter is asked for, one the hidden rows match or
// not, and the walks of the two filters have the same shape; without a filter the cursor reaches the PDF.
func TestSharedScanCap(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	match := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/match.pdf", "pdf")
	shareAs(t, fx, match.ID)
	for i := 0; i < 12; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/h%d.mp4", i), "video")
		shareAs(t, fx, n.ID)
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID, fx.key, nil), 204)
	}
	video, _ := reachWalk(t, fx, fx.annSess, "/api/v1/shared", "order=recent&type=video", 1)
	audio, _ := reachWalk(t, fx, fx.annSess, "/api/v1/shared", "order=recent&type=audio", 1)
	if !reflect.DeepEqual(video, audio) {
		t.Errorf("shared: the filter the hidden rows match pages as %v, the one they do not as %v", video, audio)
	}
	if len(video) < 2 || video[0] != (reachShape{0, true}) {
		t.Errorf("shared?type=video: pages %v; want an empty first page with a cursor", video)
	}
	shapes, ids := reachWalk(t, fx, fx.annSess, "/api/v1/shared", "order=recent", 1)
	if len(shapes) < 2 || shapes[0] != (reachShape{0, true}) {
		t.Errorf("shared: pages %v; want an empty first page with a cursor", shapes)
	}
	if !reflect.DeepEqual(ids, []string{match.ID}) {
		t.Errorf("shared: the cursor did not reach the match: %v", ids)
	}
}

// TestSharedFiltersOfATokenDoNotReachOutside: a delegated token confined to /a/b lists the same pages, filter or none,
// whether or not its user has a matching shared item in another folder.
func TestSharedFiltersOfATokenDoNotReachOutside(t *testing.T) {
	t.Parallel()
	shapes := func(withOutside bool) map[string][]reachShape {
		fx := newSharingFixture(t)
		in := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/in.pdf", "pdf")
		shareAs(t, fx, in.ID)
		if withOutside {
			other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
			out := putNode(t, fx.s, fx.key, other.ID, "/out.mp4", "video")
			shareAs(t, fx, out.ID)
		}
		tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.ann.ID, "folders": []string{fx.fld.ID},
			"node": fx.b.ID, "permissions": "write"})
		got := map[string][]reachShape{}
		for _, q := range []string{"type=video", "type=pdf", "modified_after=1", ""} {
			var pages []reachShape
			cursor := ""
			for i := 0; i < 20; i++ {
				u := "/api/v1/shared?limit=1&order=recent&" + q + "&cursor=" + url.QueryEscape(cursor)
				rec := getWith(t, fx.s, tok, u)
				wantStatus(t, rec, 200)
				pg := decode[reachPage](t, rec)
				pages = append(pages, reachShape{len(pg.Items), pg.NextCursor != ""})
				if pg.NextCursor == "" {
					break
				}
				cursor = pg.NextCursor
			}
			got[q] = pages
		}
		return got
	}
	without, with := shapes(false), shapes(true)
	if !reflect.DeepEqual(without, with) {
		t.Errorf("a matching shared item outside the token's folder changes what it sees:\nwithout: %v\nwith:    %v", without, with)
	}
}

// trashReach is ann, an editor of /a/b, with three PDFs she trashed and three videos, the newest roots, that someone else
// trashed: she reaches them but may not restore them, so the trash does not list them. There are more hidden roots than
// the page limit the tests read at.
type trashReach struct {
	*sharingFixture
	hidden  []nodeJSON
	visible []nodeJSON
}

func newTrashReach(t *testing.T) *trashReach {
	t.Helper()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "editor")
	tr := &trashReach{sharingFixture: fx}
	for i := 1; i <= 3; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/v%d.pdf", i), "pdf")
		tr.visible = append(tr.visible, n)
		trashAt(t, fx, n.ID, fx.ann.ID, int64(100*i))
	}
	keyID := otherKeyID(t, fx)
	for i := 1; i <= 3; i++ {
		x := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/x%d.mp4", i), "video")
		tr.hidden = append(tr.hidden, x)
		trashAt(t, fx, x.ID, keyID, int64(1000+i))
	}
	return tr
}

// TestTrashFiltersDoNotRevealHiddenRows: a filter the roots ann may not see match and one they do not match give the same
// page shape, first page to last, at limits below and above the hidden count.
func TestTrashFiltersDoNotRevealHiddenRows(t *testing.T) {
	t.Parallel()
	tr := newTrashReach(t)
	// A scan limit below the hidden count: the old loop counted only the roots the filter kept, so the filter they matched
	// reached it and carried a cursor, and the one they did not match never did.
	tr.s.trashScanLimit = 2
	mod := tr.hidden[0].ModifiedAt.UnixMilli()
	for _, limit := range []int{1, 2, 3} {
		matched, _ := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash", "type=video", limit)
		other, _ := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash", "type=audio", limit)
		if !reflect.DeepEqual(matched, other) {
			t.Errorf("trash limit %d: the filter the hidden roots match pages as %v, the one they do not as %v", limit, matched, other)
		}
		in, _ := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash",
			fmt.Sprintf("modified_after=%d&type=video", mod-1000), limit)
		out, _ := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash",
			fmt.Sprintf("modified_after=%d&type=video", mod+1000000), limit)
		if !reflect.DeepEqual(in, out) {
			t.Errorf("trash limit %d: a range over the hidden roots pages as %v, a range past them as %v", limit, in, out)
		}
	}
}

// TestTrashFiltersKeepVisibleMatches: a visible root that matches shows, one that does not match does not, and the hidden
// root is never listed, with and without a filter.
func TestTrashFiltersKeepVisibleMatches(t *testing.T) {
	t.Parallel()
	tr := newTrashReach(t)
	want := []string{tr.visible[2].ID, tr.visible[1].ID, tr.visible[0].ID}
	for _, q := range []string{"", "type=pdf"} {
		for _, limit := range []int{1, 2, 50} {
			if _, ids := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash", q, limit); !reflect.DeepEqual(ids, want) {
				t.Errorf("trash?%s limit %d: %v, want %v", q, limit, ids, want)
			}
		}
	}
	for _, q := range []string{"type=video", "type=audio"} {
		if _, ids := reachWalk(t, tr.sharingFixture, tr.annSess, "/api/v1/trash", q, 50); len(ids) != 0 {
			t.Errorf("trash?%s lists %v; want nothing", q, ids)
		}
	}
}

// TestTrashScanCap: more hidden roots than the scan limit (5) are newer than ann's one PDF. The scan counts raw roots, so
// the first page is empty with a cursor whichever filter is asked for, one the hidden roots match or not, and the two
// walks have the same shape; without a filter the cursor reaches the PDF. The old loop counted only the roots the filter
// kept, so a filter the hidden roots matched stopped at the cap and one they did not match never did.
func TestTrashScanCap(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "editor")
	fx.s.trashScanLimit = 5
	match := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/match.pdf", "pdf")
	trashAt(t, fx, match.ID, fx.ann.ID, 100)
	keyID := otherKeyID(t, fx)
	for i := 0; i < 12; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/h%d.mp4", i), "video")
		trashAt(t, fx, n.ID, keyID, int64(1000+i))
	}
	video, _ := reachWalk(t, fx, fx.annSess, "/api/v1/trash", "type=video", 1)
	audio, _ := reachWalk(t, fx, fx.annSess, "/api/v1/trash", "type=audio", 1)
	if !reflect.DeepEqual(video, audio) {
		t.Errorf("trash: the filter the hidden roots match pages as %v, the one they do not as %v", video, audio)
	}
	if len(video) < 2 || video[0] != (reachShape{0, true}) {
		t.Errorf("trash?type=video: pages %v; want an empty first page with a cursor", video)
	}
	shapes, ids := reachWalk(t, fx, fx.annSess, "/api/v1/trash", "", 1)
	if len(shapes) < 2 || shapes[0] != (reachShape{0, true}) {
		t.Errorf("trash: pages %v; want an empty first page with a cursor", shapes)
	}
	if !reflect.DeepEqual(ids, []string{match.ID}) {
		t.Errorf("trash: the cursor did not reach the match: %v", ids)
	}
}

// TestTrashFiltersOfATokenDoNotReachOutside: a delegated token confined to /a/b lists the same pages, filter or none,
// whether or not its user has a matching trashed root in another folder.
func TestTrashFiltersOfATokenDoNotReachOutside(t *testing.T) {
	t.Parallel()
	shapes := func(withOutside bool) map[string][]reachShape {
		fx := newSharingFixture(t)
		fx.setPerm(t, fx.b.ID, fx.ann.ID, "editor")
		in := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/in.pdf", "pdf")
		if withOutside {
			other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
			fx.setPerm(t, fx.rootOf(t, other.ID), fx.ann.ID, "editor")
			out := putNode(t, fx.s, fx.key, other.ID, "/out.mp4", "video")
			trashAt(t, fx, out.ID, fx.ann.ID, 2000)
		}
		trashAt(t, fx, in.ID, fx.ann.ID, 1000)
		tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.ann.ID, "folders": []string{fx.fld.ID},
			"node": fx.b.ID, "permissions": "write"})
		got := map[string][]reachShape{}
		for _, q := range []string{"type=video", "type=pdf", "modified_after=1", ""} {
			var pages []reachShape
			cursor := ""
			for i := 0; i < 20; i++ {
				u := "/api/v1/trash?limit=1&" + q + "&cursor=" + url.QueryEscape(cursor)
				rec := getWith(t, fx.s, tok, u)
				wantStatus(t, rec, 200)
				pg := decode[reachPage](t, rec)
				pages = append(pages, reachShape{len(pg.Items), pg.NextCursor != ""})
				if pg.NextCursor == "" {
					break
				}
				cursor = pg.NextCursor
			}
			got[q] = pages
		}
		return got
	}
	without, with := shapes(false), shapes(true)
	if !reflect.DeepEqual(without, with) {
		t.Errorf("a matching trashed root outside the token's folder changes what it sees:\nwithout: %v\nwith:    %v", without, with)
	}
}
