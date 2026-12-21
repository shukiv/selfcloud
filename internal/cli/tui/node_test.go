// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

// nodePlaceModel is a model whose drive pane shows the shared folder Root opened by its node id. Root holds sub and
// file.txt; sub holds inner.txt and deeper; deeper holds deep.txt.
func nodePlaceModel(t *testing.T) model {
	t.Helper()
	m := listModel(t, "shared", Item{ID: "nod_root", Name: "Root", Dir: true})
	d := m.drive.(*fakeDrive)
	d.nodes = map[string][]Item{
		"nod_root": {{ID: "nod_sub", Name: "sub", Dir: true}, {ID: "nod_f", Name: "file.txt", Size: 5}},
		"nod_sub":  {{ID: "nod_in", Name: "inner.txt", Size: 7}, {ID: "nod_g", Name: "deeper", Dir: true}},
		"nod_g":    {{ID: "nod_deep", Name: "deep.txt"}},
	}
	d.locates = map[string]fakeLocate{"nod_root": {spaceID: "team", parentPath: "/parent"}}
	m = cursorOn(t, m, "Root")
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("Enter on the shared folder gave no locate; message %q", m.message)
	}
	m, cmd = update(t, m, cmd())
	if cmd == nil {
		t.Fatalf("the node place was not listed; message %q", m.message)
	}
	return listAgain(t, m, cmd)
}

func TestNodePlaceOpensAnUnreachableSharedFolder(t *testing.T) {
	m := nodePlaceModel(t)
	p := m.panes[1]
	if !p.isNode() || len(p.node) != 1 || p.node[0].id != "nod_root" || p.list != "" || p.spaceID != "" || p.path != "" || p.nodeSpace != "team" {
		t.Fatalf("pane = %#v", p)
	}
	if got := m.title(p); got != "DRIVE  Shared: Root" {
		t.Fatalf("title = %q", got)
	}
	rows := m.rows(p)
	if len(rows) != 3 || !rows[0].parent || rows[0].item.Name != ".." || rows[1].item.Name != "sub" ||
		rows[2].item.Name != "file.txt" {
		t.Fatalf("rows = %#v", rows)
	}
	d := m.drive.(*fakeDrive)
	if len(d.nodeLists) != 1 || d.nodeLists[0] != "nod_root" {
		t.Fatalf("node lists = %v", d.nodeLists)
	}
}

func TestNodePlaceKeepsTheMessageForAFile(t *testing.T) {
	m := listModel(t, "shared", Item{ID: "nod_a", Name: "a.txt"})
	m.drive.(*fakeDrive).locates = map[string]fakeLocate{"nod_a": {spaceID: "team", parentPath: "/sub"}}
	m = cursorOn(t, m, "a.txt")
	m, cmd := update(t, m, key(tea.KeyEnter))
	m, cmd = update(t, m, cmd())
	want := "The folders above it are not shared with you. F5 copies it to this computer."
	if cmd != nil || m.message != want || m.panes[1].isNode() {
		t.Fatalf("command %v, message %q, node %v", cmd != nil, m.message, m.panes[1].isNode())
	}
}

func TestNodePlacePushesPopsAndReturnsToTheList(t *testing.T) {
	m := nodePlaceModel(t)
	m = cursorOn(t, m, "sub")
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("Enter on sub gave no listing; message %q", m.message)
	}
	m = listAgain(t, m, cmd)
	if got := m.title(m.panes[1]); got != "DRIVE  Shared: Root/sub" {
		t.Fatalf("title = %q", got)
	}
	if len(m.panes[1].node) != 2 || m.panes[1].node[1].id != "nod_sub" {
		t.Fatalf("node = %#v", m.panes[1].node)
	}

	m, cmd = update(t, m, key(tea.KeyBackspace))
	m = listAgain(t, m, cmd)
	if got := m.title(m.panes[1]); got != "DRIVE  Shared: Root" {
		t.Fatalf("title after pop = %q", got)
	}
	if row, ok := m.currentRow(); !ok || row.item.Name != "sub" {
		t.Fatalf("the cursor after the pop is on %+v", row)
	}

	m, cmd = update(t, m, key(tea.KeyBackspace))
	if cmd == nil {
		t.Fatal("Backspace at the opened folder did not return to the list")
	}
	m = listAgain(t, m, cmd)
	p := m.panes[1]
	if p.isNode() || p.list != "shared" || m.title(p) != "DRIVE  Shared with me" {
		t.Fatalf("pane = %#v, title %q", p, m.title(p))
	}
	if row, ok := m.currentRow(); !ok || row.item.Name != "Root" {
		t.Fatalf("the cursor is on %+v", row)
	}
}

func TestNodePlaceReturnClampsTheCursorWhenTheItemIsGone(t *testing.T) {
	m := nodePlaceModel(t)
	m.drive.(*fakeDrive).listed["shared:"] = nil
	m, cmd := update(t, m, key(tea.KeyBackspace))
	m = listAgain(t, m, cmd)
	if m.panes[1].isNode() || m.panes[1].cursor != 0 {
		t.Fatalf("pane = %#v", m.panes[1])
	}
}

func TestNodePlaceReloadsByItsNodeID(t *testing.T) {
	m := nodePlaceModel(t)
	d := m.drive.(*fakeDrive)
	d.nodes["nod_root"] = []Item{{ID: "nod_new", Name: "new.txt"}}
	m, cmd := update(t, m, tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	m = listAgain(t, m, cmd)
	if len(d.nodeLists) != 2 || d.nodeLists[1] != "nod_root" {
		t.Fatalf("node lists = %v", d.nodeLists)
	}
	if len(m.panes[1].items) != 1 || m.panes[1].items[0].Name != "new.txt" {
		t.Fatalf("items = %#v", m.panes[1].items)
	}
	if got := d.pathCalls(); len(got) != 0 {
		t.Fatalf("path calls = %v", got)
	}
}

func TestNodePlaceAccessLostGoesBackToTheList(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		msg  string
	}{
		{"not found", exitcode.NotFound, "the share is gone"},
		{"forbidden", exitcode.Refused, "the share was removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := listModel(t, "shared", Item{ID: "nod_root", Name: "Root", Dir: true})
			d := m.drive.(*fakeDrive)
			d.locates = map[string]fakeLocate{"nod_root": {spaceID: "team", parentPath: "/parent"}}
			d.nodeErr = &exitcode.Error{Exit: tc.code, Name: "refused", Message: tc.msg}
			m = cursorOn(t, m, "Root")
			m, cmd := update(t, m, key(tea.KeyEnter))
			m, cmd = update(t, m, cmd())
			if cmd == nil {
				t.Fatal("the failed opening did not return to the list")
			}
			m = listAgain(t, m, cmd)
			p := m.panes[1]
			if p.isNode() || p.list != "shared" || m.message != tc.msg {
				t.Fatalf("pane = %#v, message %q", p, m.message)
			}
		})
	}
}

func TestNodePlaceF5CopiesByIDWithItsChain(t *testing.T) {
	m := nodePlaceModel(t)
	m = cursorOn(t, m, "file.txt")
	m.panes[1].marks["sub"] = true
	m.panes[1].marks["file.txt"] = true
	m, cmd := update(t, m, key(tea.KeyF5))
	if cmd == nil || !m.busy {
		t.Fatalf("F5 gave command %v, busy %v, message %q", cmd != nil, m.busy, m.message)
	}
	if got := queued(m); strings.Join(got, ",") != "sub,file.txt" {
		t.Fatalf("queued = %v", got)
	}
	running := m.running.transfer
	if running.ID != "nod_sub" || running.GuardID != "nod_sub" || running.SpaceID != "" || running.Remote != "" ||
		!running.Dir || strings.Join(m.running.guardChain, ",") != "nod_root,nod_sub" {
		t.Fatalf("running transfer = %#v, chain %v", running, m.running.guardChain)
	}
	queuedTransfer := m.queue[0].transfer
	if queuedTransfer.ID != "nod_f" || queuedTransfer.GuardID != "nod_f" || queuedTransfer.SpaceID != "" ||
		queuedTransfer.Remote != "" || strings.Join(m.queue[0].guardChain, ",") != "nod_root,nod_f" {
		t.Fatalf("queued transfer = %#v, chain %v", queuedTransfer, m.queue[0].guardChain)
	}
}

func TestNodePlaceTrashOfTheParentRefusedWhileAChildCopies(t *testing.T) {
	m := nodePlaceModel(t)
	// Enter sub, then copy inner.txt from it.
	m = cursorOn(t, m, "sub")
	m, cmd := update(t, m, key(tea.KeyEnter))
	if cmd == nil {
		t.Fatalf("Enter on sub gave no listing; message %q", m.message)
	}
	m = listAgain(t, m, cmd)
	m = cursorOn(t, m, "inner.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	if !m.busy || strings.Join(m.running.guardChain, ",") != "nod_root,nod_sub,nod_in" {
		t.Fatalf("running = %#v", m.running.transfer)
	}
	m, cmd = update(t, m, key(tea.KeyBackspace))
	m = listAgain(t, m, cmd)
	m = cursorOn(t, m, "sub")
	m, cmd = update(t, m, key(tea.KeyF8))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "sub/ is being copied" {
		t.Fatalf("command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
	if len(m.drive.(*fakeDrive).trashed) != 0 {
		t.Fatalf("trashed = %v", m.drive.(*fakeDrive).trashed)
	}
}

func TestNodePlaceRenameOfAChildRefusedWhileItsFolderCopies(t *testing.T) {
	m := nodePlaceModel(t)
	m = cursorOn(t, m, "sub")
	m, _ = update(t, m, key(tea.KeyF5))
	if !m.busy || m.running.transfer.ID != "nod_sub" {
		t.Fatalf("running = %#v", m.running.transfer)
	}
	m = cursorOn(t, m, "sub")
	m, cmd := update(t, m, key(tea.KeyEnter))
	m = listAgain(t, m, cmd)
	m = cursorOn(t, m, "inner.txt")
	m, cmd = update(t, m, text("r"))
	if cmd != nil || m.dlg.kind != noDialog || m.message != "inner.txt is being copied" {
		t.Fatalf("command %v, dialog %v, message %q", cmd != nil, m.dlg.kind, m.message)
	}
}

func TestNodePlaceRenameAndTrashCallTheDriveByID(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		m := nodePlaceModel(t)
		d := m.drive.(*fakeDrive)
		m = cursorOn(t, m, "file.txt")
		m, _ = update(t, m, text("r"))
		if m.dlg.kind != inputDialog || m.dlg.field != "file.txt" {
			t.Fatalf("dialog = %#v", m.dlg)
		}
		m.dlg.field, m.dlg.cursor = "renamed.txt", 11
		m, cmd := update(t, m, key(tea.KeyEnter))
		m, _ = finish(t, m, cmd)
		if got := strings.Join(d.renames, ","); got != "nod_f:renamed.txt" {
			t.Fatalf("renames = %q", got)
		}
		if got := d.pathCalls(); len(got) != 0 {
			t.Fatalf("path calls = %v", got)
		}
	})
	t.Run("trash", func(t *testing.T) {
		m := nodePlaceModel(t)
		d := m.drive.(*fakeDrive)
		m = cursorOn(t, m, "file.txt")
		m, _ = update(t, m, key(tea.KeyF8))
		if m.dlg.kind != confirmDialog {
			t.Fatalf("dialog = %#v", m.dlg)
		}
		m.dlg.choice = 0
		m, cmd := update(t, m, key(tea.KeyEnter))
		m, _ = finish(t, m, cmd)
		if got := strings.Join(d.trashed, ","); got != "nod_f" {
			t.Fatalf("trashed = %q", got)
		}
		if got := d.pathCalls(); len(got) != 0 {
			t.Fatalf("path calls = %v", got)
		}
	})
}

func TestNodePlaceMkdirUsesTheShownDirectory(t *testing.T) {
	m := nodePlaceModel(t)
	d := m.drive.(*fakeDrive)
	m = cursorOn(t, m, "sub")
	m, cmd := update(t, m, key(tea.KeyEnter))
	m = listAgain(t, m, cmd)
	m, _ = update(t, m, text("n"))
	m.dlg.field, m.dlg.cursor = "New", 3
	m, cmd = update(t, m, key(tea.KeyEnter))
	m, _ = finish(t, m, cmd)
	if got := strings.Join(d.nodeMkdirs, ","); got != "team:nod_sub:New" {
		t.Fatalf("node mkdirs = %q", got)
	}
	if len(d.mkdirs) != 0 {
		t.Fatalf("path mkdirs = %v", d.mkdirs)
	}
	if got := d.pathCalls(); len(got) != 0 {
		t.Fatalf("path calls = %v", got)
	}
}

func TestNodePlaceServerRefusalsShowTheirText(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		m := nodePlaceModel(t)
		m.drive.(*fakeDrive).renameErr = errors.New("the server said no")
		m = cursorOn(t, m, "file.txt")
		m, _ = update(t, m, text("r"))
		m.dlg.field, m.dlg.cursor = "new.txt", 7
		m, cmd := update(t, m, key(tea.KeyEnter))
		m, _ = finish(t, m, cmd)
		if !strings.Contains(m.message, "the server said no") {
			t.Fatalf("message = %q", m.message)
		}
	})
	t.Run("trash", func(t *testing.T) {
		m := nodePlaceModel(t)
		m.drive.(*fakeDrive).trashErr = map[string]error{"nod_f": errors.New("the server said no")}
		m = cursorOn(t, m, "file.txt")
		m, _ = update(t, m, key(tea.KeyF8))
		m.dlg.choice = 0
		m, cmd := update(t, m, key(tea.KeyEnter))
		m, _ = finish(t, m, cmd)
		if !strings.Contains(m.message, "the server said no") {
			t.Fatalf("message = %q", m.message)
		}
	})
	t.Run("new folder", func(t *testing.T) {
		m := nodePlaceModel(t)
		m.drive.(*fakeDrive).mkdirInErr = errors.New("the server said no")
		m, _ = update(t, m, text("n"))
		m.dlg.field, m.dlg.cursor = "New", 3
		m, cmd := update(t, m, key(tea.KeyEnter))
		m, _ = finish(t, m, cmd)
		if !strings.Contains(m.message, "the server said no") {
			t.Fatalf("message = %q", m.message)
		}
	})
}

func TestNodePlaceCopyAndMoveRefusals(t *testing.T) {
	pathDrive := func(m *model) {
		m.panes[0] = pane{spaceID: "drive", spaceName: "My files", path: "/", loaded: true, marks: map[string]bool{}}
	}
	listPane := func(m *model) {
		m.panes[0] = pane{list: "shared", loaded: true, items: []Item{{ID: "nod_x", Name: "x.txt"}},
			marks: map[string]bool{}}
	}
	for _, tc := range []struct {
		name  string
		key   tea.Key
		setup func(*model)
		want  string
	}{
		{"copy into a node place", tea.Key{Code: tea.KeyF5}, func(m *model) { m.active = 0 }, "Copying into a shared folder opened by itself is not available yet"},
		{"copy from a node place to the drive", tea.Key{Code: tea.KeyF5}, func(m *model) { pathDrive(m); m.active = 1 }, "Copying into a shared folder opened by itself is not available yet"},
		{"copy a list into a node place", tea.Key{Code: tea.KeyF5}, func(m *model) { listPane(m); m.active = 0 }, "Copying into a shared folder opened by itself is not available yet"},
		{"move from a node place", tea.Key{Code: tea.KeyF6}, func(m *model) { m.active = 1 }, "Moving with a shared folder opened by itself is not available yet"},
		{"move into a node place", tea.Key{Code: tea.KeyF6}, func(m *model) { m.active = 0 }, "Moving with a shared folder opened by itself is not available yet"},
		{"move a path place into a node place", tea.Key{Code: tea.KeyF6}, func(m *model) { pathDrive(m); m.active = 0 }, "Moving with a shared folder opened by itself is not available yet"},
		{"move a list into a node place", tea.Key{Code: tea.KeyF6}, func(m *model) { listPane(m); m.active = 0 }, "Moving with a shared folder opened by itself is not available yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := nodePlaceModel(t)
			tc.setup(&m)
			m, cmd := update(t, m, tea.KeyPressMsg(tc.key))
			d := m.drive.(*fakeDrive)
			if cmd != nil || m.message != tc.want || len(d.copies) != 0 || len(d.moves) != 0 || len(d.fetches) != 0 {
				t.Fatalf("command %v, message %q, copies %v, moves %v, fetches %v", cmd != nil, m.message,
					d.copies, d.moves, d.fetches)
			}
		})
	}
}

// TestNodePlaceKeysMakeNoPathCalls presses each key that reads the pane's place, runs the commands those keys return,
// and asserts that none of them calls the drive by a folder path or a space: a node place works by node id or refuses.
func TestNodePlaceKeysMakeNoPathCalls(t *testing.T) {
	intoSub := func(t *testing.T, m model) model {
		t.Helper()
		m = cursorOn(t, m, "sub")
		m, cmd := update(t, m, key(tea.KeyEnter))
		if cmd == nil {
			t.Fatalf("Enter on sub gave no listing; message %q", m.message)
		}
		return drain(t, m, cmd)
	}
	keys := []struct {
		name   string
		key    tea.KeyPressMsg
		before func(*testing.T, model) model
		after  func(*testing.T, model, tea.Cmd) (model, tea.Cmd)
		check  func(*testing.T, *fakeDrive)
	}{
		{
			name: "reload",
			key:  tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}),
			check: func(t *testing.T, d *fakeDrive) {
				if len(d.nodeLists) != 2 || d.nodeLists[1] != "nod_root" {
					t.Fatalf("node lists = %v", d.nodeLists)
				}
			},
		},
		{
			name:   "copy",
			key:    key(tea.KeyF5),
			before: func(t *testing.T, m model) model { return cursorOn(t, m, "file.txt") },
			check: func(t *testing.T, d *fakeDrive) {
				if len(d.copies) != 1 {
					t.Fatalf("copies = %#v", d.copies)
				}
				tr := d.copies[0]
				if tr.ID != "nod_f" || tr.SpaceID != "" || tr.Remote != "" {
					t.Fatalf("copy transfer = %#v", tr)
				}
			},
		},
		{
			name: "move",
			key:  key(tea.KeyF6),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if cmd != nil || m.dlg.kind != noDialog {
					t.Fatalf("move gave command %v and dialog %v", cmd != nil, m.dlg.kind)
				}
				if m.message != "Moving with a shared folder opened by itself is not available yet" {
					t.Fatalf("message = %q", m.message)
				}
				return m, cmd
			},
		},
		{
			name: "mkdir",
			key:  key(tea.KeyF7),
			after: func(t *testing.T, m model, _ tea.Cmd) (model, tea.Cmd) {
				if m.dlg.kind != inputDialog {
					t.Fatalf("F7 opened %v; message %q", m.dlg.kind, m.message)
				}
				m = typeText(t, m, "New")
				return update(t, m, key(tea.KeyEnter))
			},
			check: func(t *testing.T, d *fakeDrive) {
				if got := strings.Join(d.nodeMkdirs, ","); got != "team:nod_root:New" {
					t.Fatalf("node mkdirs = %q", got)
				}
			},
		},
		{
			name:   "rename",
			key:    text("r"),
			before: func(t *testing.T, m model) model { return cursorOn(t, m, "file.txt") },
			after: func(t *testing.T, m model, _ tea.Cmd) (model, tea.Cmd) {
				if m.dlg.kind != inputDialog || m.dlg.field != "file.txt" {
					t.Fatalf("rename dialog = %#v", m.dlg)
				}
				m.dlg.field, m.dlg.cursor = "renamed.txt", len("renamed.txt")
				return update(t, m, key(tea.KeyEnter))
			},
			check: func(t *testing.T, d *fakeDrive) {
				if got := strings.Join(d.renames, ","); got != "nod_f:renamed.txt" {
					t.Fatalf("renames = %q", got)
				}
			},
		},
		{
			name:   "trash",
			key:    key(tea.KeyF8),
			before: func(t *testing.T, m model) model { return cursorOn(t, m, "file.txt") },
			after: func(t *testing.T, m model, _ tea.Cmd) (model, tea.Cmd) {
				if m.dlg.kind != confirmDialog {
					t.Fatalf("trash dialog = %#v", m.dlg)
				}
				m.dlg.choice = 0
				return update(t, m, key(tea.KeyEnter))
			},
			check: func(t *testing.T, d *fakeDrive) {
				if got := strings.Join(d.trashed, ","); got != "nod_f" {
					t.Fatalf("trashed = %q", got)
				}
			},
		},
		{
			name: "search",
			key:  text("/"),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if m.dlg.kind != inputDialog || !m.dlg.search {
					t.Fatalf("search dialog = %#v", m.dlg)
				}
				return m, cmd
			},
		},
		{
			name: "places",
			key:  key(tea.KeyF2),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if !m.panes[1].places {
					t.Fatal("F2 opened no Places")
				}
				return m, cmd
			},
		},
		{
			name: "view",
			key:  key(tea.KeyF3),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if cmd != nil || m.message != "View is not available yet" {
					t.Fatalf("command %v, message %q", cmd != nil, m.message)
				}
				return m, cmd
			},
		},
		{
			name: "edit",
			key:  key(tea.KeyF4),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if cmd != nil || m.message != "Edit is not available yet" {
					t.Fatalf("command %v, message %q", cmd != nil, m.message)
				}
				return m, cmd
			},
		},
		{
			name: "menu",
			key:  key(tea.KeyF9),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if cmd != nil || m.message != "Menu is not available yet" {
					t.Fatalf("command %v, message %q", cmd != nil, m.message)
				}
				return m, cmd
			},
		},
		{
			name: "mark",
			key:  key(tea.KeySpace),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if len(m.panes[1].marks) != 0 {
					t.Fatalf("marks = %v", m.panes[1].marks)
				}
				return m, cmd
			},
		},
		{
			name:   "open parent",
			key:    key(tea.KeyEnter),
			before: intoSub,
			check: func(t *testing.T, d *fakeDrive) {
				if len(d.nodeLists) != 3 || d.nodeLists[2] != "nod_root" {
					t.Fatalf("node lists = %v", d.nodeLists)
				}
			},
		},
		{
			name:   "back",
			key:    key(tea.KeyBackspace),
			before: intoSub,
			check: func(t *testing.T, d *fakeDrive) {
				if len(d.nodeLists) != 3 || d.nodeLists[2] != "nod_root" {
					t.Fatalf("node lists = %v", d.nodeLists)
				}
			},
		},
		{
			name: "stop",
			key:  text("x"),
			after: func(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
				if cmd != nil || m.message != "No copy is running" {
					t.Fatalf("command %v, message %q", cmd != nil, m.message)
				}
				return m, cmd
			},
		},
	}
	for _, tc := range keys {
		t.Run(tc.name, func(t *testing.T) {
			m := nodePlaceModel(t)
			d := m.drive.(*fakeDrive)
			if tc.before != nil {
				m = tc.before(t, m)
			}
			m, cmd := update(t, m, tc.key)
			if tc.after != nil {
				m, cmd = tc.after(t, m, cmd)
			}
			m = drain(t, m, cmd)
			if got := d.pathCalls(); len(got) != 0 {
				t.Fatalf("path calls = %v", got)
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

func TestNodePlaceGolden(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	m := nodePlaceModel(t)
	m.width, m.height = 100, 30
	got := trimTrailingSpaces(stripANSI(m.View().Content)) + "\n"
	path := filepath.Join("testdata", "node-100x30.golden")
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
