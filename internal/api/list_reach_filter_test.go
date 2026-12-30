// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/store"
)

// reachList is one of the three lists whose filters run after the reach check.
type reachList struct{ name, path string }

var reachLists = []reachList{
	{"starred", "/api/v1/starred"},
	{"recent", "/api/v1/recent"},
	{"played", "/api/v1/media/played"},
}

// reachShape is what a page tells a caller besides its items: how many, and whether a next_cursor came with it.
type reachShape struct {
	Items  int
	Cursor bool
}

// reachPage is the part of a list answer the shape tests read; every list's items carry the node's id.
type reachPage struct {
	Items []struct {
		ID string `json:"id"`
	} `json:"items"`
	NextCursor string `json:"next_cursor"`
}

// walk reads a list from its start at limit, following every cursor, and returns each page's shape and the IDs found.
func reachWalk(t *testing.T, fx *sharingFixture, sess testSession, path, query string, limit int) ([]reachShape, []string) {
	t.Helper()
	var shapes []reachShape
	var ids []string
	cursor := ""
	for i := 0; i < 100; i++ {
		u := fmt.Sprintf("%s?limit=%d", path, limit)
		if query != "" {
			u += "&" + query
		}
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		rec := callSession(t, fx.s, sess, "GET", u, nil)
		wantStatus(t, rec, 200)
		pg := decode[reachPage](t, rec)
		shapes = append(shapes, reachShape{len(pg.Items), pg.NextCursor != ""})
		for _, it := range pg.Items {
			ids = append(ids, it.ID)
		}
		if pg.NextCursor == "" {
			return shapes, ids
		}
		cursor = pg.NextCursor
	}
	t.Fatalf("%s?%s: more than 100 pages", path, query)
	return nil, nil
}

// addReachRows stars, views and plays each node as ann, in order, a few milliseconds apart so that each list orders them as
// given (the last is the newest). The nodes must be reachable by ann at the time.
func addReachRows(t *testing.T, fx *sharingFixture, ids ...string) {
	t.Helper()
	for _, id := range ids {
		time.Sleep(3 * time.Millisecond)
		wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", "/api/v1/nodes/"+id+"/star", nil), 204)
		if err := fx.s.store.Write(t.Context(), func(tx *store.Tx) error {
			return tx.RecordEdit(t.Context(), fx.acc.ID, fx.ann.ID, id, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", "/api/v1/nodes/"+id+"/resume",
			resumeIn{PositionSeconds: 10, DurationSeconds: 100}), 204)
	}
}

// reachFixture is ann with three PDFs she reaches and one video X, the newest row of every list. hide then takes X out of
// her reach in one of three ways.
type reachFixture struct {
	*sharingFixture
	x       nodeJSON
	visible []nodeJSON
}

func newReachFixture(t *testing.T, hide string) *reachFixture {
	t.Helper()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	rf := &reachFixture{sharingFixture: fx}
	for i := 1; i <= 3; i++ {
		rf.visible = append(rf.visible, putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/b/v%d.pdf", i), "pdf"))
	}
	rf.x = putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/x.mp4", "video")
	addReachRows(t, fx, rf.visible[0].ID, rf.visible[1].ID, rf.visible[2].ID, rf.x.ID)
	switch hide {
	case "revoked":
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.c.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	case "trashed":
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+rf.x.ID, fx.key, nil), 204)
	case "moved":
		d := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/d")
		wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+rf.x.ID+"/move", fx.key,
			map[string]any{"folder": fx.fld.ID, "parent": d.ID}), 200)
	default:
		t.Fatalf("unknown hide %q", hide)
	}
	return rf
}

// TestListFiltersDoNotRevealHiddenRows: ann lost X (a file that was her newest row). A filter that X matches and a filter
// that it does not match give the same page shape, from the first page to the last, in every list and for every way X
// went. Before, the filter ran in SQL on every row ann owns, so a filter X matched gave an empty page that still carried a
// cursor, and one it did not match gave none: ann could read the type and modified time of what she can no longer reach.
func TestListFiltersDoNotRevealHiddenRows(t *testing.T) {
	t.Parallel()
	for _, hide := range []string{"revoked", "trashed", "moved"} {
		t.Run(hide, func(t *testing.T) {
			t.Parallel()
			rf := newReachFixture(t, hide)
			mod := rf.x.ModifiedAt.UnixMilli()
			for _, l := range reachLists {
				// X is a video, so type=video matches it and type=audio does not; no visible row is either.
				matched, _ := reachWalk(t, rf.sharingFixture, rf.annSess, l.path, "type=video", 1)
				other, _ := reachWalk(t, rf.sharingFixture, rf.annSess, l.path, "type=audio", 1)
				if !reflect.DeepEqual(matched, other) {
					t.Errorf("%s: the filter X matches pages as %v, the one it does not as %v", l.name, matched, other)
				}
				if l.name == "played" {
					continue
				}
				// The modified time is the same: a range around X's time, and one past it.
				in, _ := reachWalk(t, rf.sharingFixture, rf.annSess, l.path,
					fmt.Sprintf("modified_after=%d&modified_before=%d&type=video", mod-1, mod+1), 1)
				out, _ := reachWalk(t, rf.sharingFixture, rf.annSess, l.path,
					fmt.Sprintf("modified_after=%d&type=video", mod+1000000), 1)
				if !reflect.DeepEqual(in, out) {
					t.Errorf("%s: a range around X's time pages as %v, a range past it as %v", l.name, in, out)
				}
			}
		})
	}
}

// TestListFiltersKeepVisibleMatches: a visible row that matches shows, one that does not match does not, and the hidden X
// is never listed, with and without a filter.
func TestListFiltersKeepVisibleMatches(t *testing.T) {
	t.Parallel()
	rf := newReachFixture(t, "revoked")
	want := []string{rf.visible[2].ID, rf.visible[1].ID, rf.visible[0].ID}
	for _, l := range reachLists {
		for _, q := range []string{"", "type=pdf"} {
			if l.name == "played" && q != "" {
				continue // the played list takes video or audio only
			}
			for _, limit := range []int{1, 2, 50} {
				if _, ids := reachWalk(t, rf.sharingFixture, rf.annSess, l.path, q, limit); !reflect.DeepEqual(ids, want) {
					t.Errorf("%s?%s limit %d: %v, want %v", l.name, q, limit, ids, want)
				}
			}
		}
		for _, q := range []string{"type=video", "type=audio"} {
			if _, ids := reachWalk(t, rf.sharingFixture, rf.annSess, l.path, q, 50); len(ids) != 0 {
				t.Errorf("%s?%s lists %v; want nothing: the video is out of reach and the PDFs are not audio", l.name, q, ids)
			}
		}
	}
}

// TestListScanCap: with more hidden rows ahead of the first visible match than one page scans (10 for a limit of 1), the
// first page is empty and carries a cursor, and following the cursor reaches the match.
func TestListScanCap(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	match := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/match.mp4", "video")
	addReachRows(t, fx, match.ID)
	const hidden = 12
	for i := 0; i < hidden; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/c/h%d.mp4", i), "video")
		addReachRows(t, fx, n.ID)
	}
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+fx.c.ID+"/permissions/"+fx.ann.ID, fx.key, nil), 204)
	for _, l := range reachLists {
		for _, q := range []string{"", "type=video"} {
			shapes, ids := reachWalk(t, fx, fx.annSess, l.path, q, 1)
			if len(shapes) < 2 || shapes[0] != (reachShape{0, true}) {
				t.Errorf("%s?%s: pages %v; want an empty first page with a cursor", l.name, q, shapes)
			}
			if !reflect.DeepEqual(ids, []string{match.ID}) {
				t.Errorf("%s?%s: the cursor did not reach the match: %v", l.name, q, ids)
			}
		}
	}
}

// TestListFiltersOfATokenDoNotReachOutside: a delegated token confined to /a/b lists the same pages, filter or none,
// whether or not its user has a matching row outside the folder.
func TestListFiltersOfATokenDoNotReachOutside(t *testing.T) {
	t.Parallel()
	shapes := func(withOutside bool) map[string][]reachShape {
		fx := newSharingFixture(t)
		fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
		fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
		in := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/in.pdf", "pdf")
		addReachRows(t, fx, in.ID)
		if withOutside {
			out := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/c/out.mp4", "video")
			addReachRows(t, fx, out.ID)
		}
		tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.ann.ID, "folders": []string{fx.fld.ID},
			"node": fx.b.ID, "permissions": "write"})
		got := map[string][]reachShape{}
		for _, path := range []string{"/api/v1/starred", "/api/v1/recent"} {
			for _, q := range []string{"type=video", "type=pdf", "modified_after=1", ""} {
				var pages []reachShape
				cursor := ""
				for i := 0; i < 20; i++ {
					u := path + "?limit=1&" + q + "&cursor=" + url.QueryEscape(cursor)
					rec := getWith(t, fx.s, tok, u)
					wantStatus(t, rec, 200)
					pg := decode[reachPage](t, rec)
					pages = append(pages, reachShape{len(pg.Items), pg.NextCursor != ""})
					if pg.NextCursor == "" {
						break
					}
					cursor = pg.NextCursor
				}
				got[path+"?"+q] = pages
			}
		}
		return got
	}
	without, with := shapes(false), shapes(true)
	if !reflect.DeepEqual(without, with) {
		t.Errorf("a matching row outside the token's folder changes what it sees:\nwithout: %v\nwith:    %v", without, with)
	}
}

// addUnreadNotices writes one unread share for ann on each of n distinct children, newest last.
func addUnreadNotices(t *testing.T, fx *sharingFixture, parent string, n int, start time.Time) {
	t.Helper()
	if err := fx.s.store.Write(t.Context(), func(tx *store.Tx) error {
		rows := make([]store.NewShareNotification, n)
		for i := range rows {
			name := fmt.Sprintf("item_%d_%04d", start.Unix(), i)
			at := start.Add(time.Duration(i) * time.Second)
			node := &store.Node{ID: "nod_" + name, AccountID: fx.acc.ID, FolderID: fx.fld.ID, ParentID: parent,
				Name: name, NameKey: name, Kind: store.KindFile, CreatedAt: at, ModifiedAt: at}
			if err := tx.InsertNode(t.Context(), node); err != nil {
				return err
			}
			rows[i] = store.NewShareNotification{ID: "ntf_" + name, AccountID: fx.acc.ID, UserID: fx.ann.ID,
				Kind: store.NotifyShare, NodeID: node.ID, ActorID: fx.bob.ID, At: at}
		}
		return tx.InsertShareNotifications(t.Context(), rows)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUnreadCountIgnoresHiddenNotices: a hidden unread notice (for an item ann lost) changes neither Count nor More, also
// at the edge of the count: 99 visible and one hidden used to read as a full scan and say More.
func TestUnreadCountIgnoresHiddenNotices(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		visible   int
		wantCount int
		wantMore  bool
	}{
		{"few", 3, 3, false},
		{"one under the count", notifyUnreadScan - 1, notifyUnreadScan - 1, false},
		{"exactly the count", notifyUnreadScan, notifyUnreadScan, false},
		{"one over the count", notifyUnreadScan + 1, notifyUnreadScan, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fx := newSharingFixture(t)
			fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
			d := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/d")
			base := time.Now().Add(-time.Hour)
			addUnreadNotices(t, fx, fx.b.ID, c.visible, base)
			before := decode[unreadJSON](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/notifications/unread", nil))
			if before.Count != c.wantCount || before.More != c.wantMore {
				t.Fatalf("without a hidden notice: %+v, want count %d more %v", before, c.wantCount, c.wantMore)
			}
			// The newest notice is for a file in a folder ann never reached.
			addUnreadNotices(t, fx, d.ID, 1, base.Add(time.Hour))
			after := decode[unreadJSON](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/notifications/unread", nil))
			if after != before {
				t.Errorf("a hidden notice changed the bell: %+v, was %+v", after, before)
			}
		})
	}
}

// TestUnreadCountReadsPastHiddenNotices: hidden notices at the front of the unread rows do not hide the visible ones
// behind them, and a user with nothing visible gets a count of 0 whatever the hidden rows are. (A user holds at most
// store.NotifyPerUser notices, so the raw read cap of 1,000 rows cannot be reached; it stays as a bound.)
func TestUnreadCountReadsPastHiddenNotices(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	d := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/d")
	base := time.Now().Add(-time.Hour)
	addUnreadNotices(t, fx, fx.b.ID, 5, base)
	addUnreadNotices(t, fx, d.ID, 250, base.Add(time.Minute))
	if u := decode[unreadJSON](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/notifications/unread", nil)); u.Count != 5 || u.More {
		t.Errorf("250 hidden over 5 visible: %+v, want count 5 and no more", u)
	}
	// 450 more hidden rows push the five visible ones out of the per-user cap: only hidden rows remain.
	addUnreadNotices(t, fx, d.ID, 450, base.Add(2*time.Minute))
	if u := decode[unreadJSON](t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/notifications/unread", nil)); u.Count != 0 || u.More {
		t.Errorf("only hidden rows: %+v, want count 0 and no more", u)
	}
}

var auditNumberRE = regexp.MustCompile(`^[0-9]+$`)

// TestAuditListCursorAndIdsAreOpaque: the next cursor is a sealed string, a raw number as a cursor is refused, and an
// entry's id is not the audit sequence number but is the same on every read.
func TestAuditListCursorAndIdsAreOpaque(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	path := "/api/v1/accounts/" + fx.acc.ID + "/audit"
	rec := call(t, fx.s, "GET", path+"?limit=1", fx.key, nil)
	wantStatus(t, rec, 200)
	first := decode[struct {
		Items      []auditJSON `json:"items"`
		NextCursor string      `json:"next_cursor"`
	}](t, rec)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("first page %+v; want one entry and a cursor", first)
	}
	if !strings.HasPrefix(first.NextCursor, "l1_") || auditNumberRE.MatchString(first.NextCursor) {
		t.Errorf("next_cursor %q is not a sealed cursor", first.NextCursor)
	}
	if auditNumberRE.MatchString(first.Items[0].ID) {
		t.Errorf("entry id %q is a bare number", first.Items[0].ID)
	}
	again := decode[struct {
		Items []auditJSON `json:"items"`
	}](t, call(t, fx.s, "GET", path+"?limit=1", fx.key, nil))
	if again.Items[0].ID != first.Items[0].ID {
		t.Errorf("the id changed between reads: %q then %q", first.Items[0].ID, again.Items[0].ID)
	}
	// A raw number, of any size, is not a cursor.
	for _, c := range []string{"1", "2", strconv.Itoa(1 << 30)} {
		wantError(t, call(t, fx.s, "GET", path+"?limit=1&cursor="+c, fx.key, nil), 400, apierr.InvalidRequest)
	}
	// The sealed cursor opens and moves on to an older entry; another list's or another caller's does not open.
	next := decode[struct {
		Items []auditJSON `json:"items"`
	}](t, call(t, fx.s, "GET", path+"?limit=1&cursor="+url.QueryEscape(first.NextCursor), fx.key, nil))
	if len(next.Items) != 1 || next.Items[0].ID == first.Items[0].ID {
		t.Errorf("the cursor did not move to an older entry: %+v", next.Items)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", "/api/v1/starred?cursor="+url.QueryEscape(first.NextCursor), nil),
		400, apierr.InvalidRequest)
}
