// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/url"
	"strconv"
	"testing"
	"time"
)

// emptyAs posts /trash/empty with the given query as ann's session and returns the reply fields.
func emptyAs(t *testing.T, fx *sharingFixture, q url.Values) map[string]any {
	t.Helper()
	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/trash/empty?"+q.Encode(), nil)
	wantStatus(t, rec, 200)
	return decode[map[string]any](t, rec)
}

// trashNode puts a file in folder and moves it to the trash as the account key, then waits a moment so the
// next trashed root sorts strictly before it.
func trashNode(t *testing.T, fx *sharingFixture, fld, name string) string {
	t.Helper()
	n := putNode(t, fx.s, fx.key, fld, "/"+name, name)
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID, fx.key, nil), 204)
	time.Sleep(3 * time.Millisecond)
	return n.ID
}

// TestEmptyTrashGoesPastRootsTheCallerCannotPurge: ann is an editor of a team space whose trash holds more
// roots than the scan limit, all newer than her own older items. Following next_cursor reaches every item she
// can purge; the team's stay; the loop ends.
func TestEmptyTrashGoesPastRootsTheCallerCannotPurge(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.trashScanLimit = 2
	fx.grant(t, fx.rootOf(t, fx.fld.ID), fx.ann.ID, "editor")
	mine := fx.personalFolder(t, fx.annSess)
	var own, team []string
	for i := 0; i < 3; i++ {
		own = append(own, trashNode(t, fx, mine, "own"+strconv.Itoa(i)))
	}
	for i := 0; i < 5; i++ {
		team = append(team, trashNode(t, fx, fx.fld.ID, "team"+strconv.Itoa(i)))
	}

	q := url.Values{}
	purged, calls := 0, 0
	for {
		calls++
		if calls > 20 {
			t.Fatalf("the empty did not end after %d calls", calls-1)
		}
		out := emptyAs(t, fx, q)
		purged += int(out["purged"].(float64))
		if out["more"] != true {
			break
		}
		q = follow(t, out)
	}
	if purged != len(own) {
		t.Errorf("purged %d, want %d", purged, len(own))
	}
	fx.s.trashScanLimit = trashScanMax // the listing below must see the whole trash
	left := trashItems(t, fx, fx.key)
	for _, id := range own {
		if hasID(left, id) {
			t.Errorf("own item %s is still in the trash", id)
		}
	}
	for _, id := range team {
		if !hasID(left, id) {
			t.Errorf("team item %s was purged by an editor", id)
		}
	}
}

// follow is the query that goes on from a reply: its cursor and the cutoff it used.
func follow(t *testing.T, out map[string]any) url.Values {
	t.Helper()
	next, _ := out["next_cursor"].(string)
	cut, ok := out["trashed_before"].(float64)
	if next == "" || !ok {
		t.Fatalf("reply has no next_cursor or trashed_before: %v", out)
	}
	return url.Values{"cursor": {next}, "trashed_before": {strconv.FormatInt(int64(cut), 10)}}
}

// TestEmptyTrashRefusesACursorFromElsewhere: a cursor of another folder, another cutoff, another caller or a
// garbled one is invalid_request, and the call purges nothing.
func TestEmptyTrashRefusesACursorFromElsewhere(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.trashScanLimit = 1
	other := newFolder(t, fx.s, fx.key, fx.acc.ID, "Other")
	for i := 0; i < 3; i++ {
		trashNode(t, fx, fx.fld.ID, "f"+strconv.Itoa(i))
	}
	rec := call(t, fx.s, "POST", "/api/v1/trash/empty?folder="+fx.fld.ID, fx.key, nil)
	wantStatus(t, rec, 200)
	first := decode[map[string]any](t, rec)
	good := follow(t, first)
	before := trashItems(t, fx, fx.key)

	cutPlus := strconv.FormatInt(int64(first["trashed_before"].(float64))+1, 10)
	bad := map[string]string{
		"folder":  "folder=" + other.ID + "&cursor=" + good.Get("cursor") + "&trashed_before=" + good.Get("trashed_before"),
		"cutoff":  "folder=" + fx.fld.ID + "&cursor=" + good.Get("cursor") + "&trashed_before=" + cutPlus,
		"garbled": "folder=" + fx.fld.ID + "&cursor=l1_garbage&trashed_before=" + good.Get("trashed_before"),
		"plain":   "folder=" + fx.fld.ID + "&cursor=nonsense&trashed_before=" + good.Get("trashed_before"),
		"none":    "cursor=" + good.Get("cursor") + "&trashed_before=" + good.Get("trashed_before"),
	}
	for _, qs := range bad {
		wantStatus(t, call(t, fx.s, "POST", "/api/v1/trash/empty?"+qs, fx.key, nil), 400)
	}
	// With no folder the cursor is bound to the caller: the key's is not valid for a user.
	rec = call(t, fx.s, "POST", "/api/v1/trash/empty", fx.key, nil)
	wantStatus(t, rec, 200)
	all := decode[map[string]any](t, rec)
	before = trashItems(t, fx, fx.key)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", "/api/v1/trash/empty?"+follow(t, all).Encode(), nil), 400)
	if after := trashItems(t, fx, fx.key); len(after) != len(before) {
		t.Errorf("trash went from %d to %d roots through refused calls", len(before), len(after))
	}
}

// TestEmptyTrashPurgeCapSkipsNothing: with a purge cap below the purgeable count and roots the caller cannot
// purge between them, following next_cursor purges every purgeable root once.
func TestEmptyTrashPurgeCapSkipsNothing(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.emptyTrashLimit = 2
	fx.grant(t, fx.rootOf(t, fx.fld.ID), fx.ann.ID, "editor")
	mine := fx.personalFolder(t, fx.annSess)
	var own, team []string
	for i := 0; i < 4; i++ {
		own = append(own, trashNode(t, fx, mine, "own"+strconv.Itoa(i)))
		if i < 3 {
			team = append(team, trashNode(t, fx, fx.fld.ID, "team"+strconv.Itoa(i)))
		}
	}
	q := url.Values{}
	purged := 0
	for calls := 0; ; calls++ {
		if calls > 20 {
			t.Fatal("the empty did not end")
		}
		out := emptyAs(t, fx, q)
		purged += int(out["purged"].(float64))
		if out["more"] != true {
			break
		}
		q = follow(t, out)
	}
	if purged != len(own) {
		t.Errorf("purged %d in all, want %d, each once", purged, len(own))
	}
	left := trashItems(t, fx, fx.key)
	if len(left) != len(team) {
		t.Errorf("trash holds %v, want only the %d team roots", left, len(team))
	}
}

// TestEmptyTrashEchoesItsCutoff: a call with no trashed_before uses and returns the server's now, and a later
// call that sends it back leaves alone what reached the trash after the first reply.
func TestEmptyTrashEchoesItsCutoff(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.emptyTrashLimit = 1
	trashNode(t, fx, fx.fld.ID, "old0")
	trashNode(t, fx, fx.fld.ID, "old1")

	t0 := time.Now().UnixMilli()
	rec := call(t, fx.s, "POST", "/api/v1/trash/empty", fx.key, nil)
	wantStatus(t, rec, 200)
	first := decode[map[string]any](t, rec)
	t1 := time.Now().UnixMilli()
	cut, ok := first["trashed_before"].(float64)
	if !ok || int64(cut) < t0 || int64(cut) > t1 {
		t.Fatalf("trashed_before = %v, want within [%d, %d]", first["trashed_before"], t0, t1)
	}
	if first["purged"] != float64(1) || first["more"] != true {
		t.Fatalf("first = %v, want one purged and more", first)
	}
	time.Sleep(5 * time.Millisecond)
	late := trashNode(t, fx, fx.fld.ID, "late")

	rec = call(t, fx.s, "POST", "/api/v1/trash/empty?"+follow(t, first).Encode(), fx.key, nil)
	wantStatus(t, rec, 200)
	second := decode[map[string]any](t, rec)
	if second["purged"] != float64(1) || second["more"] != false || second["trashed_before"] != first["trashed_before"] {
		t.Errorf("second = %v, want one purged, no more, the same cutoff", second)
	}
	if _, has := second["next_cursor"]; has {
		t.Errorf("second has next_cursor %v with more false", second["next_cursor"])
	}
	if left := trashItems(t, fx, fx.key); len(left) != 1 || left[0] != late {
		t.Errorf("trash holds %v, want only the late item %s", left, late)
	}
}

// TestEmptyTrashWithoutCursorOrCutoffStillWorks: an old client sends neither and empties a small trash at once.
func TestEmptyTrashWithoutCursorOrCutoffStillWorks(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	trashNode(t, fx, fx.fld.ID, "x-a")
	trashNode(t, fx, fx.fld.ID, "x-b")
	out := decode[map[string]any](t, call(t, fx.s, "POST", "/api/v1/trash/empty", fx.key, nil))
	if out["purged"] != float64(2) || out["more"] != false {
		t.Errorf("empty = %v, want 2 purged and nothing more", out)
	}
	if left := trashItems(t, fx, fx.key); len(left) != 0 {
		t.Errorf("trash still holds %v", left)
	}
}
