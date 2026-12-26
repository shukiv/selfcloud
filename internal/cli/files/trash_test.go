// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// trashedNode is a node in the trash, as GET /trash answers it.
func trashedNode(nodeID, name string) map[string]any {
	n := node(nodeID, name, "file")
	n["trashed_at"] = "2026-11-03T08:00:00Z"
	n["trashed_by"] = "usr_TESTUSER"
	n["original_parent_id"] = testDest
	n["purge_at"] = "2026-12-03T08:00:00Z"
	return n
}

func TestRmMovesOneNodeToTheTrash(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	res := f.run(Rm, testNode, "--yes")
	wantCode(t, res, 0)
	f.wantCalls("DELETE " + nodePath(testNode, ""))
	if want := table([]string{"TARGET", "STATUS", "DETAIL"}, []string{testNode, "done", ""}); res.stdout != want {
		t.Fatalf("stdout %q, want %q", res.stdout, want)
	}
}

func TestRmWithoutYesAndNotATerminalRefuses(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	wantCode(t, f.run(Rm, testNode), 2)
	f.wantNoCalls()
}

// TestRmAtATerminalTypesTheID: a terminal asks for the node's ID typed back, since a name would cost a read first.
func TestRmAtATerminalTypesTheName(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", nodePath(testNode, ""), ok(node(testNode, "report.pdf", "file")))
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	typeAtTerminal("\n")
	wantCode(t, f.run(Rm, testNode), 2)
	typeAtTerminal(testNode + "\n") // the id is not the name
	wantCode(t, f.run(Rm, testNode), 2)
	typeAtTerminal("report.pdf\n")
	wantCode(t, f.run(Rm, testNode), 0)
	calls := f.requests()
	if len(calls) < 2 || calls[len(calls)-1] != "DELETE "+nodePath(testNode, "") {
		t.Fatalf("calls %v: the last one must be the delete", calls)
	}
	for _, c := range calls[:len(calls)-1] {
		if strings.HasPrefix(c, "DELETE") {
			t.Fatalf("calls %v: a refused answer deleted something", calls)
		}
	}
}

// TestRmNameReadFailureDeletesNothing: at a terminal the name is read before the question; if the node is not there, the
// command stops with its own code and sends no delete.
func TestRmNameReadFailureDeletesNothing(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	typeAtTerminal("report.pdf\n")
	wantCode(t, f.run(Rm, testNode), 4)
	for _, c := range f.requests() {
		if strings.HasPrefix(c, "DELETE") {
			t.Fatalf("calls %v: the node was not found, so nothing may be deleted", f.requests())
		}
	}
}

func TestRmSeveralTargetsReportsEachAndExits7WhenSomeFail(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	f.on("DELETE", nodePath(testOther, ""), apiErr(http.StatusNotFound, "not_found", "no such node"))
	res := f.run(Rm, testNode, testOther, "--yes")
	wantCode(t, res, 7)
	f.wantCalls("DELETE "+nodePath(testNode, ""), "DELETE "+nodePath(testOther, ""))
	if !hasRow(res.stdout, testNode, "done") || !hasRow(res.stdout, testOther, "failed") ||
		!strings.Contains(res.stdout, "no such node") {
		t.Fatalf("stdout %q: want a row for each target", res.stdout)
	}
}

func TestRmSeveralTargetsExit1WhenAllFail(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), apiErr(http.StatusNotFound, "not_found", "no such node"))
	f.on("DELETE", nodePath(testOther, ""), apiErr(http.StatusForbidden, "forbidden", "no access"))
	wantCode(t, f.run(Rm, testNode, testOther, "--yes"), 1)
}

// TestRmValidatesEveryTargetBeforeAnyCall: one bad target stops the whole command, so nothing is deleted.
func TestRmValidatesEveryTargetBeforeAnyCall(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	wantCode(t, f.run(Rm, testNode, "/docs/a.txt", "--yes"), 2)
	wantCode(t, f.run(Rm, testNode, "nod_short", "--yes"), 2)
	wantCode(t, f.run(Rm, testFolder, "--yes"), 2)
	f.wantNoCalls()
}

func TestRmForbiddenIsExit3(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), apiErr(http.StatusForbidden, "forbidden", "a viewer may not remove this"))
	res := f.run(Rm, testNode, "--yes")
	wantCode(t, res, 3)
	if !strings.Contains(res.stderr, "a viewer may not remove this") {
		t.Fatalf("stderr %q", res.stderr)
	}
}

func TestRmJSONListsEachTarget(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	res := f.run(Rm, testNode, "--yes", "--json")
	wantCode(t, res, 0)
	if !strings.Contains(res.stdout, `"target": "`+testNode+`"`) || !strings.Contains(res.stdout, `"status": "done"`) {
		t.Fatalf("--json stdout %q", res.stdout)
	}
}

func TestRmDeviceTokenIsAllowed(t *testing.T) {
	isolate(t, testDeviceTok)
	f := newFake(t)
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
	wantCode(t, f.run(Rm, testNode, "--yes"), 0)
}

func TestTrashLsListsTheTrash(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", "/api/v1/trash", page("", trashedNode(testNode, "old.txt")))
	res := f.run(TrashLs)
	wantCode(t, res, 0)
	f.wantCalls("GET /api/v1/trash")
	want := table([]string{"ID", "KIND", "TRASHED", "NAME"},
		[]string{testNode, "file", "2026-11-03T08:00:00Z", "old.txt"})
	if res.stdout != want {
		t.Fatalf("stdout %q, want %q", res.stdout, want)
	}
}

func TestTrashLsFolderFilterAndCursor(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", "/api/v1/trash", page("c1", trashedNode(testNode, "a")), page("", trashedNode(testOther, "b")))
	res := f.run(TrashLs, "--folder", testFolder, "--all")
	wantCode(t, res, 0)
	q := url.Values{"folder": {testFolder}}
	f.wantCalls("GET /api/v1/trash?"+q.Encode(), "GET /api/v1/trash?"+url.Values{"folder": {testFolder}, "cursor": {"c1"}}.Encode())
	if !strings.Contains(res.stdout, testNode) || !strings.Contains(res.stdout, testOther) {
		t.Fatalf("--all printed %q, want both pages", res.stdout)
	}
}

func TestTrashLsRefusesABadFolder(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	wantCode(t, f.run(TrashLs, "--folder", "fld_x"), 2)
	f.wantNoCalls()
}

func TestTrashRestoreRestoresEachTarget(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/restore"), ok(node(testNode, "old.txt", "file")))
	f.on("POST", nodePath(testOther, "/restore"), apiErr(http.StatusConflict, "name_taken", "a node has this name"))
	res := f.run(TrashRestore, testNode, testOther)
	wantCode(t, res, 7)
	f.wantCalls("POST "+nodePath(testNode, "/restore"), "POST "+nodePath(testOther, "/restore"))
	if !hasRow(res.stdout, testNode, "done") || !strings.Contains(res.stdout, "a node has this name") {
		t.Fatalf("stdout %q", res.stdout)
	}
}

func TestTrashRestoreOneTargetDoneIsExit0(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/restore"), ok(node(testNode, "old.txt", "file")))
	wantCode(t, f.run(TrashRestore, testNode), 0)
}

func TestTrashRestoreRefusesAPathBeforeAnyCall(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	wantCode(t, f.run(TrashRestore, testNode, "/x"), 2)
	f.wantNoCalls()
}

func TestTrashEmptyLoopsUntilNoMore(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", "/api/v1/trash/empty",
		reply{status: http.StatusOK, body: `{"purged":2,"more":true}`},
		reply{status: http.StatusOK, body: `{"purged":1,"more":false}`})
	typeAtTerminal("empty\n")
	res := f.run(TrashEmpty)
	wantCode(t, res, 0)
	f.wantCalls("POST /api/v1/trash/empty", "POST /api/v1/trash/empty")
	if !strings.Contains(res.stdout, "purged=3") {
		t.Fatalf("stdout %q, want purged=3", res.stdout)
	}
}

// TestTrashEmptyGoesOnFromTheReplyPosition: the first call sends no cutoff; each later call sends the first reply's
// trashed_before and the previous reply's next_cursor. A step that purged nothing but gave a position is not a failure.
func TestTrashEmptyGoesOnFromTheReplyPosition(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", "/api/v1/trash/empty",
		reply{status: http.StatusOK, body: `{"purged":0,"more":true,"next_cursor":"c1","trashed_before":1700000000000}`},
		reply{status: http.StatusOK, body: `{"purged":2,"more":true,"next_cursor":"c2","trashed_before":1700000000000}`},
		reply{status: http.StatusOK, body: `{"purged":1,"more":false,"trashed_before":1700000000000}`})
	res := f.run(TrashEmpty, "--yes")
	wantCode(t, res, 0)
	next := func(c, b string) string {
		return "POST /api/v1/trash/empty?" + url.Values{"cursor": {c}, "trashed_before": {b}}.Encode()
	}
	f.wantCalls("POST /api/v1/trash/empty", next("c1", "1700000000000"), next("c2", "1700000000000"))
	if !strings.Contains(res.stdout, "purged=3") {
		t.Fatalf("stdout %q, want purged=3", res.stdout)
	}
}

// TestTrashEmptyFailsWhenAStepPurgesNothingAndHasNoPosition: more with nothing purged and no next_cursor is a failure.
func TestTrashEmptyFailsWhenAStepPurgesNothingAndHasNoPosition(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", "/api/v1/trash/empty", reply{status: http.StatusOK, body: `{"purged":0,"more":true,"trashed_before":1}`})
	if res := f.run(TrashEmpty, "--yes"); res.code == 0 {
		t.Fatalf("exit 0, want a failure; stderr %q", res.stderr)
	}
	f.wantCalls("POST /api/v1/trash/empty")
}

// TestTrashEmptyJSONIsOneDocument: --json prints one JSON document with the total, not the key=value line.
func TestTrashEmptyJSONIsOneDocument(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", "/api/v1/trash/empty",
		reply{status: http.StatusOK, body: `{"purged":2,"more":true}`},
		reply{status: http.StatusOK, body: `{"purged":1,"more":false}`})
	res := f.run(TrashEmpty, "--yes", "--json")
	wantCode(t, res, 0)
	if !strings.Contains(res.stdout, `"purged": 3`) || strings.Contains(res.stdout, "purged=") {
		t.Fatalf("--json stdout %q: want one JSON document with purged 3", res.stdout)
	}
}

func TestTrashEmptyNeedsTheConfirmation(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", "/api/v1/trash/empty", reply{status: http.StatusOK, body: `{"purged":0,"more":false}`})
	wantCode(t, f.run(TrashEmpty), 2)
	typeAtTerminal("yes\n")
	wantCode(t, f.run(TrashEmpty), 2)
	f.wantNoCalls()
	wantCode(t, f.run(TrashEmpty, "--yes", "--folder", testFolder), 0)
	f.wantCalls("POST /api/v1/trash/empty?" + url.Values{"folder": {testFolder}}.Encode())
}

func TestTrashRmPurgesOneNodeAfterItsName(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", "/api/v1/trash", page("", trashedNode(testNode, "old.txt")))
	f.on("DELETE", "/api/v1/trash/"+testNode, done(http.StatusNoContent))
	wantCode(t, f.run(TrashRm, testNode), 2) // not a terminal
	f.wantNoCalls()
	typeAtTerminal(testNode + "\n") // the id is not the name
	wantCode(t, f.run(TrashRm, testNode), 2)
	typeAtTerminal("old.txt\n")
	wantCode(t, f.run(TrashRm, testNode), 0)
	calls := f.requests()
	if calls[len(calls)-1] != "DELETE /api/v1/trash/"+testNode {
		t.Fatalf("calls %v: the last one must be the purge", calls)
	}
}

// TestTrashRmNameNotInTheTrashDeletesNothing: the name comes from the trash listing; a node that is not in it stops the
// command with exit 4 and no purge.
func TestTrashRmNameNotInTheTrashDeletesNothing(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", "/api/v1/trash", page(""))
	f.on("DELETE", "/api/v1/trash/"+testNode, done(http.StatusNoContent))
	typeAtTerminal("old.txt\n")
	wantCode(t, f.run(TrashRm, testNode), 4)
	for _, c := range f.requests() {
		if strings.HasPrefix(c, "DELETE") {
			t.Fatalf("calls %v: nothing may be purged", f.requests())
		}
	}
}

// TestTrashRmNameOnALaterPage: the node may sit on a later page of the trash listing, and its name is still read.
func TestTrashRmNameOnALaterPage(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", "/api/v1/trash", page("c1", trashedNode(testOther, "first.txt")), page("", trashedNode(testNode, "later.txt")))
	f.on("DELETE", "/api/v1/trash/"+testNode, done(http.StatusNoContent))
	typeAtTerminal("later.txt\n")
	wantCode(t, f.run(TrashRm, testNode), 0)
	calls := f.requests()
	if len(calls) != 3 || calls[0] != "GET /api/v1/trash" || calls[1] != "GET /api/v1/trash?cursor=c1" {
		t.Fatalf("calls %v: want the listing read on both pages, then the purge", calls)
	}
}

// unsafeNames are server names that must never reach the terminal in a question: a control character, an escape
// sequence, a line separator, an invisible character, a path separator, a space at an end, and no name at all.
var unsafeNames = []string{"a\x1b[31mred", "two\nlines", "tab\there", "line\u2028sep", "zero\u200bwidth", "a/b", " lead", "trail ", ""}

// TestRmRefusesAnUnsafeNameInTheQuestion: a name that names.Clean refuses is not shown. The command stops with exit 2,
// says to give --yes, and sends no delete.
func TestRmRefusesAnUnsafeNameInTheQuestion(t *testing.T) {
	for _, name := range unsafeNames {
		isolate(t, testAccountKey)
		f := newFake(t)
		f.on("GET", nodePath(testNode, ""), ok(node(testNode, name, "file")))
		f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))
		typeAtTerminal(name + "\n")
		res := f.run(Rm, testNode)
		wantCode(t, res, 2)
		wantUnsafeRefusal(t, res, name)
		for _, c := range f.requests() {
			if strings.HasPrefix(c, "DELETE") {
				t.Fatalf("name %q: calls %v: nothing may be deleted", name, f.requests())
			}
		}
	}
}

// TestRmTypesTheNameWithoutItsMarks: the question shows the name with the four marks stripped, so it can be typed, and
// an answer that still holds a mark matches too.
func TestRmTypesTheNameWithoutItsMarks(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("GET", nodePath(testNode, ""), ok(node(testNode, "a\u200fb", "file")))
	f.on("DELETE", nodePath(testNode, ""), done(http.StatusNoContent))

	typeAtTerminal("ab\n")
	res := f.run(Rm, testNode)
	wantCode(t, res, 0)
	if !strings.Contains(res.stderr, "Type ab and press Enter") || strings.ContainsRune(res.stderr, '\u200f') {
		t.Fatalf("stderr %q: want the phrase ab and no mark", res.stderr)
	}

	typeAtTerminal("a\u200fb\n")
	wantCode(t, f.run(Rm, testNode), 0)

	typeAtTerminal("b\n")
	wantCode(t, f.run(Rm, testNode), 2)
}

// TestTrashRmRefusesAnUnsafeNameInTheQuestion is TestRmRefusesAnUnsafeNameInTheQuestion for a trashed node.
func TestTrashRmRefusesAnUnsafeNameInTheQuestion(t *testing.T) {
	for _, name := range unsafeNames {
		isolate(t, testAccountKey)
		f := newFake(t)
		f.on("GET", "/api/v1/trash", page("", trashedNode(testNode, name)))
		f.on("DELETE", "/api/v1/trash/"+testNode, done(http.StatusNoContent))
		typeAtTerminal(name + "\n")
		res := f.run(TrashRm, testNode)
		wantCode(t, res, 2)
		wantUnsafeRefusal(t, res, name)
		for _, c := range f.requests() {
			if strings.HasPrefix(c, "DELETE") {
				t.Fatalf("name %q: calls %v: nothing may be purged", name, f.requests())
			}
		}
	}
}

// wantUnsafeRefusal checks the refusal names --yes, shows no question, and does not repeat the name.
func wantUnsafeRefusal(t *testing.T, res result, name string) {
	t.Helper()
	if !strings.Contains(res.stderr, "--yes") {
		t.Fatalf("name %q: stderr %q does not say to give --yes", name, res.stderr)
	}
	if strings.Contains(res.stderr, "Type ") || strings.ContainsAny(res.stderr, "\x1b\u2028\u200b") {
		t.Fatalf("name %q: stderr %q shows the question or the name", name, res.stderr)
	}
	if name != "" && strings.Contains(res.stderr, name) {
		t.Fatalf("name %q: stderr %q repeats the name", name, res.stderr)
	}
}

func TestShortcutAddMakesAShortcutInADirectory(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testDest, "/shortcuts"), created(node(testOther, "link", "shortcut")))
	res := f.run(ShortcutAdd, testDest, testNode, "--name", "link")
	wantCode(t, res, 0)
	f.wantCalls("POST " + nodePath(testDest, "/shortcuts"))
	body := f.wantBody(0)
	if body["target"] != testNode || body["name"] != "link" {
		t.Fatalf("body %v", body)
	}
	if !strings.Contains(res.stdout, "id="+testOther+"\n") {
		t.Fatalf("stdout %q", res.stdout)
	}
}

func TestShortcutAddWithoutNameKeepsTheTargetsName(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testDest, "/shortcuts"), created(node(testOther, "a.txt", "shortcut")))
	wantCode(t, f.run(ShortcutAdd, testDest, testNode), 0)
	if body := f.wantBody(0); body["name"] != nil {
		t.Fatalf("body %v: a name was sent with none given", body)
	}
}

func TestShortcutAddRefusesPathsAndBadNames(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	wantCode(t, f.run(ShortcutAdd, "/docs", testNode), 2)
	wantCode(t, f.run(ShortcutAdd, testDest, "/a.txt"), 2)
	wantCode(t, f.run(ShortcutAdd, testDest, testNode, "--name", "a/b"), 2)
	wantCode(t, f.run(ShortcutAdd, testDest), 2)
	f.wantNoCalls()
}

func TestUnlockBreaksALock(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/unlock"), done(http.StatusNoContent))
	res := f.run(Unlock, testNode)
	wantCode(t, res, 0)
	f.wantCalls("POST " + nodePath(testNode, "/unlock"))
	if !hasRow(res.stdout, testNode, "done") {
		t.Fatalf("stdout %q", res.stdout)
	}
}

// TestUnlockRefusesADeviceWithTheBrowserHint: the API refuses a device token on lock break with a message and no reason,
// so the CLI adds the one fact a terminal needs: it cannot do this, the browser can.
func TestUnlockRefusesADeviceWithTheBrowserHint(t *testing.T) {
	isolate(t, testDeviceTok)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/unlock"), apiErr(http.StatusForbidden, "forbidden", "only a user or the account key may break a lock"))
	res := f.run(Unlock, testNode)
	wantCode(t, res, 3)
	if !strings.Contains(res.stderr, "only a user or the account key may break a lock") || !strings.Contains(res.stderr, "browser") {
		t.Fatalf("stderr %q: want the API's message and the browser hint", res.stderr)
	}
}

// TestUnlockDeviceRefusedWithAReasonKeepsTheAnswer: a refusal that names its reason is the API's own answer, so the
// browser hint, which is for the reason-less lock refusal only, is not added.
func TestUnlockDeviceRefusedWithAReasonKeepsTheAnswer(t *testing.T) {
	isolate(t, testDeviceTok)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/unlock"), reply{status: http.StatusForbidden,
		body: `{"error":{"code":"forbidden","message":"change your password first",` +
			`"details":{"reason":"password_change_required"}}}`})
	res := f.run(Unlock, testNode)
	wantCode(t, res, 3)
	if strings.Contains(res.stderr, "browser") || !strings.Contains(res.stderr, "change your password first") {
		t.Fatalf("stderr %q: want the API's own message and no browser hint", res.stderr)
	}
}

func TestUnlockAccountKeyGetsNoHint(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on("POST", nodePath(testNode, "/unlock"), apiErr(http.StatusForbidden, "forbidden", "only a user or the account key may break a lock"))
	res := f.run(Unlock, testNode)
	wantCode(t, res, 3)
	if strings.Contains(res.stderr, "browser") {
		t.Fatalf("stderr %q: an account key gets no browser hint", res.stderr)
	}
}
