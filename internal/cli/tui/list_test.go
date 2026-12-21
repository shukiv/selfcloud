// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/shukiv/selfcloud/internal/cli/files"
)

// listModel is testModel with the drive pane showing a loaded drive list.
func listModel(t *testing.T, kind string, items ...Item) model {
	t.Helper()
	m := testModel()
	m.active = 1
	d := m.drive.(*fakeDrive)
	if d.listed == nil {
		d.listed = map[string][]Item{}
	}
	d.listed[kind+":"] = items
	m, cmd := update(t, m, key(tea.KeyF2))
	choices := m.placeChoices(m.panes[1])
	for i, choice := range choices {
		if choice.list == kind {
			m.panes[1].placeCursor = i
		}
	}
	m, cmd = update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("opening %s gave no command", kind)
	}
	m = listAgain(t, m, cmd)
	return m
}

func TestPlacesEndWithTheDriveLists(t *testing.T) {
	m := testModel()
	choices := m.placeChoices(m.panes[0])
	if len(choices) != 7 {
		t.Fatalf("Places = %#v", choices)
	}
	want := []struct{ label, list string }{
		{"Shared with me", "shared"}, {"Recent", "recent"}, {"Starred", "starred"},
	}
	for i, w := range want {
		choice := choices[4+i]
		if choice.label != w.label || choice.list != w.list || choice.space.ID != "" || choice.local {
			t.Errorf("place %d = %#v, want %q list %q", 4+i, choice, w.label, w.list)
		}
	}
}

func TestListPlaceShowsTheListsTitleAndRows(t *testing.T) {
	m := listModel(t, "starred", Item{ID: "nod_z", Name: "zeta.txt"}, Item{ID: "nod_a", Name: "Alpha", Dir: true})
	p := m.panes[1]
	if p.local || p.list != "starred" || p.path != "" || p.spaceID != "" || !p.loaded {
		t.Fatalf("pane = %#v", p)
	}
	if got := m.title(p); got != "DRIVE  Starred" {
		t.Fatalf("title = %q", got)
	}
	rows := m.rows(p)
	if len(rows) != 2 || rows[0].parent || rows[0].item.Name != "zeta.txt" || rows[1].item.Name != "Alpha" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestListKeepsTheServerOrder(t *testing.T) {
	m := listModel(t, "recent", Item{Name: "zeta.txt"}, Item{Name: "Alpha"}, Item{Name: "middle.txt"})
	var got []string
	for _, row := range m.rows(m.panes[1]) {
		got = append(got, row.item.Name)
	}
	if strings.Join(got, ",") != "zeta.txt,Alpha,middle.txt" {
		t.Fatalf("rows = %v", got)
	}
}

func TestListBackspaceReturnsToPlaces(t *testing.T) {
	m := listModel(t, "starred", Item{Name: "a.txt"})
	m, cmd := update(t, m, key(tea.KeyBackspace))
	if cmd != nil || !m.panes[1].places {
		t.Fatalf("Backspace in a list: command %v, places %v", cmd != nil, m.panes[1].places)
	}
	choices := m.placeChoices(m.panes[1])
	for i, choice := range choices {
		if choice.list == "recent" {
			m.panes[1].placeCursor = i
		}
	}
	m, cmd = update(t, m, key(tea.KeyEnter))
	if cmd == nil || m.panes[1].list != "recent" || m.panes[1].places {
		t.Fatalf("choosing Recent: command %v, pane %#v", cmd != nil, m.panes[1])
	}
	if m.title(m.panes[1]) != "DRIVE  Recent" {
		t.Fatalf("title = %q", m.title(m.panes[1]))
	}
}

func TestListRefusesMarksMoveAndNewFolder(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.Key
		want string
	}{
		{"mark", tea.Key{Code: tea.KeySpace}, "Marks work in folders, not in lists"},
		{"move", tea.Key{Code: tea.KeyF6}, "Go to its folder first: press Enter"},
		{"new folder", tea.Key{Code: tea.KeyF7}, "Go to its folder first: press Enter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
			m, cmd := update(t, m, tea.KeyPressMsg(tc.key))
			if cmd != nil || len(m.panes[1].marks) != 0 || m.message != tc.want {
				t.Fatalf("command %v, marks %v, message %q, pane %#v", cmd != nil, m.panes[1].marks, m.message, m.panes[1])
			}
		})
	}
}

func TestListShowsTheFirstFiveHundredAndSaysSo(t *testing.T) {
	items := make([]Item, maxListItems+1)
	for i := range items {
		items[i] = Item{Name: "file.txt"}
	}
	m := listModel(t, "recent", items...)
	d := m.drive.(*fakeDrive)
	if got := d.listSizes[len(d.listSizes)-1]; got != maxListItems {
		t.Fatalf("the drive was asked for %d items", got)
	}
	if len(m.panes[1].items) != maxListItems {
		t.Fatalf("the pane shows %d items", len(m.panes[1].items))
	}
	if m.message != "Showing the first 500 items" {
		t.Fatalf("message = %q", m.message)
	}
}

func TestSearchDialogOpensAndValidates(t *testing.T) {
	m := testModel()
	m.active = 1
	m, _ = update(t, m, text("/"))
	if m.dlg.kind != inputDialog || !m.dlg.search || m.dlg.title != "Search the drive" {
		t.Fatalf("dialog = %#v", m.dlg)
	}
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd != nil || m.dlg.kind != inputDialog || m.message != "Type words to search for" {
		t.Fatalf("empty search: command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
	m.dlg.field, m.dlg.cursor = "a\tb", 3
	m, _ = update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != inputDialog || m.message != "A search cannot contain control characters" {
		t.Fatalf("control character: dialog %v, message %q", m.dlg.kind, m.message)
	}
	m.dlg.field, m.dlg.cursor = strings.Repeat("a", 257), 257
	m, _ = update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != inputDialog || m.message != "A search is at most 256 bytes" {
		t.Fatalf("long search: dialog %v, message %q", m.dlg.kind, m.message)
	}
	d := m.drive.(*fakeDrive)
	d.listed = map[string][]Item{"search:a/b c": {{ID: "nod_a", Name: "a.txt"}}}
	m.dlg.field, m.dlg.cursor = "a/b c", 5
	m, cmd = update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != noDialog || m.panes[1].list != "search" || m.panes[1].query != "a/b c" || cmd == nil {
		t.Fatalf("valid search: dialog %v, pane %#v, command %v", m.dlg.kind, m.panes[1], cmd != nil)
	}
	m = listAgain(t, m, cmd)
	if got := m.title(m.panes[1]); got != "DRIVE  Search: a/b c" {
		t.Fatalf("title = %q", got)
	}
	if len(m.panes[1].items) != 1 || m.panes[1].items[0].Name != "a.txt" {
		t.Fatalf("results = %#v", m.panes[1].items)
	}
}

func TestListSearchTitleSanitizesTheQuery(t *testing.T) {
	m := testModel()
	m.active = 1
	m.panes[1].list, m.panes[1].query = "search", "bad\x1b[31m words"
	title := m.title(m.panes[1])
	if strings.ContainsRune(title, '\x1b') || !strings.Contains(title, "bad") || !strings.Contains(title, "words") {
		t.Fatalf("title = %q", title)
	}
}

func TestLocateOpensTheItemsFolder(t *testing.T) {
	m := listModel(t, "starred", Item{ID: "nod_p", Name: "photo.jpg"}, Item{ID: "nod_a", Name: "a.txt"})
	d := m.drive.(*fakeDrive)
	d.locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/sub", reachable: true}}
	d.lists["drive:/sub"] = []Item{{ID: "nod_x", Name: "first.txt"}, {ID: "nod_a", Name: "a.txt"}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd == nil || m.message != "" {
		t.Fatalf("Enter on a list row: command %v, message %q", cmd != nil, m.message)
	}
	msg, ok := cmd().(locateResult)
	if !ok || msg.spaceID != "drive" || msg.parentPath != "/sub" || !msg.reachable {
		t.Fatalf("locate = %#v", msg)
	}
	m, cmd = update(t, m, msg)
	if cmd == nil {
		t.Fatal("the folder was not listed")
	}
	p := m.panes[1]
	if p.list != "" || p.spaceID != "drive" || p.spaceName != "My files" || p.path != "/sub" || p.focus != "a.txt" {
		t.Fatalf("pane = %#v", p)
	}
	m = listAgain(t, m, cmd)
	if got := m.panes[1].cursor; got != 1 {
		t.Fatalf("cursor = %d, want the item's row", got)
	}
}

func TestLocateOpensAFolderRowItself(t *testing.T) {
	m := listModel(t, "starred", Item{ID: "nod_f", Name: "sub", Dir: true}, Item{ID: "nod_x", Name: "x.txt"})
	d := m.drive.(*fakeDrive)
	d.locates = map[string]fakeLocate{"nod_f": {spaceID: "drive", parentPath: "/parent", reachable: true}}
	d.lists["drive:/parent/sub"] = []Item{{ID: "nod_in", Name: "inside.txt"}}
	m = cursorOn(t, m, "sub")
	listsBefore := len(d.listSizes)
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("Enter on a folder row gave no locate; message %q", m.message)
	}
	m, cmd = update(t, m, cmd())
	if cmd == nil {
		t.Fatal("the folder was not listed")
	}
	p := m.panes[1]
	if p.path != "/parent/sub" || p.focus != "" || p.list != "" || p.spaceID != "drive" {
		t.Fatalf("pane = %#v", p)
	}
	m = listAgain(t, m, cmd)
	if got := len(d.listSizes); got != listsBefore {
		t.Fatalf("ListItems was called for a folder: %d calls, want %d", got, listsBefore)
	}
	if len(d.listCalls) != 1 || d.listCalls[0].id != "drive" || d.listCalls[0].dir != "/parent/sub" {
		t.Fatalf("List calls = %#v", d.listCalls)
	}
	if got := m.panes[1].cursor; got != 0 {
		t.Fatalf("cursor = %d, want 0", got)
	}
}

func TestLocateSaysWhenTheItemCannotBeOpened(t *testing.T) {
	for _, tc := range []struct {
		name string
		ans  fakeLocate
		want string
	}{
		{"unreachable", fakeLocate{spaceID: "team", parentPath: "/sub"}, "The folders above it are not shared with you. F5 copies it to this computer."},
		{"error", fakeLocate{err: errors.New("boom")}, "Could not find its folder: boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
			m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": tc.ans}
			m = cursorOn(t, m, "a.txt")
			m, cmd := update(t, m, key(tea.KeyEnter))
			if cmd == nil {
				t.Fatalf("no locate command; message %q", m.message)
			}
			m, cmd = update(t, m, cmd())
			if cmd != nil || m.message != tc.want || m.panes[1].list != "recent" {
				t.Fatalf("command %v, message %q, pane %#v", cmd != nil, m.message, m.panes[1])
			}
		})
	}
}

func TestListRenameLocatesThenAsksWithTheLocation(t *testing.T) {
	m := listModel(t, "shared", Item{ID: "nod_a", OwnerName: "Alice", Name: "a.txt"})
	d := m.drive.(*fakeDrive)
	d.locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/sub", reachable: true}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, text("r"))
	if cmd == nil || m.message != "Finding where it is…" || m.dlg.kind != noDialog {
		t.Fatalf("rename: command %v, message %q, dialog %v", cmd != nil, m.message, m.dlg.kind)
	}
	m, _ = update(t, m, cmd())
	if m.dlg.kind != inputDialog || !m.dlg.rename || m.dlg.where != "in My files/sub" || m.dlg.field != "a.txt" {
		t.Fatalf("dialog = %#v", m.dlg)
	}
	if heading := m.dlg.heading(80); !strings.Contains(heading, "a.txt") || !strings.Contains(heading, "in My files/sub") {
		t.Fatalf("heading = %q", heading)
	}
	m.dlg.field, m.dlg.cursor = "b.txt", 5
	m, cmd = update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("no rename; message %q", m.message)
	}
	m, _ = finish(t, m, cmd)
	if got := strings.Join(d.renames, ","); got != "nod_a:b.txt" {
		t.Fatalf("renames = %q", got)
	}
}

func TestListRenameOfAnUnreachableItemNamesItsOwner(t *testing.T) {
	m := listModel(t, "shared", Item{ID: "nod_a", OwnerName: "Alice", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "team", parentPath: "/sub"}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, text("r"))
	m, _ = update(t, m, cmd())
	if m.dlg.kind != inputDialog || m.dlg.where != "in a folder shared by Alice" {
		t.Fatalf("dialog = %#v", m.dlg)
	}
}

func TestListTrashLocatesThenAsksWithCancelFirst(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
	d := m.drive.(*fakeDrive)
	d.locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/", reachable: true}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyF8))
	if cmd == nil || m.message != "Finding where it is…" {
		t.Fatalf("trash: command %v, message %q", cmd != nil, m.message)
	}
	m, _ = update(t, m, cmd())
	if m.dlg.kind != confirmDialog || m.dlg.choice != 1 || m.dlg.where != "in My files" {
		t.Fatalf("dialog = %#v", m.dlg)
	}
	m, cmd = update(t, m, key(tea.KeyEnter))
	if cmd != nil || len(d.trashed) != 0 {
		t.Fatalf("Cancel trashed: command %v, trashed %v", cmd != nil, d.trashed)
	}
	m, cmd = update(t, m, text("d"))
	m, _ = update(t, m, cmd())
	m.dlg.choice = 0
	m, cmd = update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("no Trash; message %q", m.message)
	}
	m, _ = finish(t, m, cmd)
	if got := strings.Join(d.trashed, ","); got != "nod_a" {
		t.Fatalf("trashed = %q", got)
	}
	if m.message != "Moved 1 item to Trash" {
		t.Fatalf("message = %q", m.message)
	}
}

func TestF5CopiesAListRowByItsNodeID(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt", Size: 12})
	d := m.drive.(*fakeDrive)
	d.locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/", reachable: true}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyF5))
	if cmd == nil || m.message != "Finding where it is…" {
		t.Fatalf("F5 gave command %v, message %q", cmd != nil, m.message)
	}
	m, cmd = update(t, m, cmd())
	if cmd == nil || !m.busy {
		t.Fatalf("queue: command %v, busy %v, message %q", cmd != nil, m.busy, m.message)
	}
	tf := m.running.transfer
	if tf.ID != "nod_a" || tf.GuardID != "nod_a" || tf.GuardSpaceID != "drive" || tf.GuardPath != "/a.txt" ||
		tf.Remote != "" || tf.SpaceID != "" || tf.Local != m.panes[0].path || tf.Dir || tf.Size != 12 || tf.Upload {
		t.Fatalf("transfer = %#v", tf)
	}
	done := runJob(t, m, cmd)
	m, _ = update(t, m, done)
	if len(d.copies) != 1 || d.copies[0].ID != "nod_a" || d.copies[0].Remote != "" {
		t.Fatalf("copies = %#v", d.copies)
	}
}

// TestListRenameAndTrashRefusedWhileTheRowCopies is binding B: F5 from a list keeps the node id in the job, so a rename
// or Trash of that same row is refused with the copy message rather than started under the copy.
func TestListRenameAndTrashRefusedWhileTheRowCopies(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  tea.Key
	}{
		{"rename", tea.Key{Code: 'r', Text: "r"}},
		{"trash", tea.Key{Code: tea.KeyF8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
			m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/", reachable: true}}
			m = cursorOn(t, m, "a.txt")
			m, cmd := update(t, m, key(tea.KeyF5))
			m, _ = update(t, m, cmd())
			if !m.busy || m.running.transfer.ID != "nod_a" {
				t.Fatalf("F5 did not queue the row: busy %v, transfer %#v", m.busy, m.running.transfer)
			}
			m, cmd = update(t, m, tea.KeyPressMsg(tc.key))
			if cmd != nil || m.dlg.kind != noDialog || m.message != "a.txt is being copied" {
				t.Fatalf("command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
			}
		})
	}
}

// TestListRenameRefusedWhileAFolderPaneCopyUsesTheFile: a copy queued from a folder pane carries the file's id, so a
// rename of the same file from a list is refused before it even finds the row's folder.
func TestListRenameRefusedWhileAFolderPaneCopyUsesTheFile(t *testing.T) {
	m := transferModel()
	m.active = 1
	m.panes[1] = pane{spaceID: "drive", spaceName: "My files", path: "/Work", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "report.pdf")
	m, _ = update(t, m, key(tea.KeyF5))
	if !m.busy || m.running.transfer.GuardID != "nod_r" {
		t.Fatalf("F5 left busy %v, transfer %#v", m.busy, m.running.transfer)
	}
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_r": {spaceID: "drive", parentPath: "/Work", reachable: true}}
	m.panes[1] = pane{list: "recent", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "report.pdf")
	m, cmd := update(t, m, text("r"))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "report.pdf is being copied" {
		t.Fatalf("command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

// TestListTrashRefusedWhileAFolderPaneCopyUsesTheFolder: the copy of the folder Work has no file's id, so the located
// path guard refuses Trash of a file inside it.
func TestListTrashRefusedWhileAFolderPaneCopyUsesTheFolder(t *testing.T) {
	m := transferModel()
	m.active = 1
	m.panes[1] = pane{spaceID: "drive", spaceName: "My files", path: "/", loaded: true,
		items: sortedItems([]Item{{ID: "nod_w", Name: "Work", Dir: true}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "Work")
	m, _ = update(t, m, key(tea.KeyF5))
	if !m.busy || m.running.transfer.Remote != "/Work" {
		t.Fatalf("F5 left busy %v, transfer %#v", m.busy, m.running.transfer)
	}
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_r": {spaceID: "drive", parentPath: "/Work", reachable: true}}
	m.panes[1] = pane{list: "search", query: "report", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "report.pdf")
	m, cmd := update(t, m, key(tea.KeyF8))
	if cmd == nil || m.message != "Finding where it is…" {
		t.Fatalf("F8 gave command %v, message %q", cmd != nil, m.message)
	}
	m, cmd = update(t, m, cmd())
	if cmd != nil || m.dlg.kind != noDialog || m.message != "report.pdf is being copied" {
		t.Fatalf("located: command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

// TestFolderPaneRenameRefusedWhileAListCopyUsesTheFolder: a list copy of Work has no Remote, but the folder it found
// when queueing guards a rename of a file inside it from a folder pane.
func TestFolderPaneRenameRefusedWhileAListCopyUsesTheFolder(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_w", Name: "Work", Dir: true})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_w": {spaceID: "drive", parentPath: "/", reachable: true}}
	m = cursorOn(t, m, "Work")
	m, cmd := update(t, m, key(tea.KeyF5))
	m, cmd = update(t, m, cmd())
	if !m.busy || m.running.transfer.GuardPath != "/Work" {
		t.Fatalf("F5 left busy %v, transfer %#v", m.busy, m.running.transfer)
	}
	m.panes[1] = pane{spaceID: "drive", spaceName: "My files", path: "/Work", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m.active = 1
	m = cursorOn(t, m, "report.pdf")
	m, cmd = update(t, m, text("r"))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "report.pdf is being copied" {
		t.Fatalf("rename: command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

// TestUnreachableListCopyIsGuardedByItsIDOnly: a row whose folder cannot be reached queues a by-id job with no guard
// path, and a rename of the same row is still refused by its id.
func TestUnreachableListCopyIsGuardedByItsIDOnly(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "team", parentPath: "/sub"}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyF5))
	m, cmd = update(t, m, cmd())
	if !m.busy || m.running.transfer.ID != "nod_a" || m.running.transfer.GuardSpaceID != "" ||
		m.running.transfer.GuardPath != "" {
		t.Fatalf("F5 left busy %v, transfer %#v", m.busy, m.running.transfer)
	}
	m, cmd = update(t, m, text("r"))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "a.txt is being copied" {
		t.Fatalf("rename: command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

// TestListF5LocateErrorQueuesNothing: a Locate error on F5 from a list says so and queues no job.
func TestListF5LocateErrorQueuesNothing(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {err: errors.New("boom")}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyF5))
	if cmd == nil || m.message != "Finding where it is…" {
		t.Fatalf("F5 gave command %v, message %q", cmd != nil, m.message)
	}
	m, cmd = update(t, m, cmd())
	if cmd != nil || m.busy || len(m.queue) != 0 || m.message != "Could not find its folder: boom" {
		t.Fatalf("command %v, busy %v, queue %v, message %q", cmd != nil, m.busy, m.queue, m.message)
	}
}

// TestListRenameRefusedByIDWhenTheFolderIsUnreachable: a folder-pane copy carries the file's id, so a rename from a
// list is refused by it even when Locate cannot reach the file's folder.
func TestListRenameRefusedByIDWhenTheFolderIsUnreachable(t *testing.T) {
	m := transferModel()
	m.active = 1
	m.panes[1] = pane{spaceID: "drive", spaceName: "My files", path: "/Work", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "report.pdf")
	m, _ = update(t, m, key(tea.KeyF5))
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_r": {spaceID: "team", parentPath: "/sub"}}
	m.panes[1] = pane{list: "recent", loaded: true,
		items: sortedItems([]Item{{ID: "nod_r", Name: "report.pdf"}}), marks: map[string]bool{}}
	m = cursorOn(t, m, "report.pdf")
	m, cmd := update(t, m, text("r"))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "report.pdf is being copied" {
		t.Fatalf("command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

// TestListF5RefusedWhenTheOtherPaneChanged: changing the destination while Locate runs queues nothing, rather than
// building a download from a destination that is now something else.
func TestListF5RefusedWhenTheOtherPaneChanged(t *testing.T) {
	m := listModel(t, "recent", Item{ID: "nod_a", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/", reachable: true}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyF5))
	if cmd == nil {
		t.Fatalf("F5 gave no locate; message %q", m.message)
	}
	ans := cmd()
	m.panes[0] = pane{spaceID: "drive", spaceName: "My files", path: "/", loaded: true, marks: map[string]bool{}}
	m, cmd = update(t, m, ans)
	if cmd != nil || m.busy || len(m.queue) != 0 || m.message != "The other pane changed: press F5 again" {
		t.Fatalf("command %v, busy %v, queue %v, message %q", cmd != nil, m.busy, m.queue, m.message)
	}
}

func TestDoubleClickAListRowLocates(t *testing.T) {
	m := listModel(t, "starred", Item{ID: "nod_a", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "drive", parentPath: "/", reachable: true}}
	next, _ := m.Update(tea.MouseClickMsg{X: 55, Y: 4, Button: tea.MouseLeft})
	m = next.(model)
	next, cmd := m.Update(tea.MouseClickMsg{X: 55, Y: 4, Button: tea.MouseLeft})
	if cmd == nil {
		t.Fatalf("a double click did not locate; message %q", next.(model).message)
	}
}

func TestListItemReadsTheOwnerAndFolder(t *testing.T) {
	item := listItem(files.Node{ID: "nod_a", FolderID: "fold_1", Name: "a.txt", Kind: "file", Size: 3,
		Modified: "2026-12-20T10:00:00Z", Raw: json.RawMessage(`{"owner_name":"Alice"}`)})
	if item.SpaceID != "fold_1" || item.OwnerName != "Alice" || item.Dir || item.Size != 3 {
		t.Fatalf("item = %#v", item)
	}
	if !item.Modified.Equal(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("modified = %v", item.Modified)
	}
}

func TestListGolden(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	m := listModel(t, "recent", Item{ID: "nod_a", OwnerName: "Alice", Name: "a.txt", Size: 12,
		Modified: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}, Item{ID: "nod_p", Name: "photos", Dir: true})
	m.width, m.height = 100, 30
	got := trimTrailingSpaces(stripANSI(m.View().Content)) + "\n"
	path := filepath.Join("testdata", "list-100x30.golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("golden mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}
