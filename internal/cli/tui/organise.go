// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// organiseDone is the end of a new folder, rename or Trash in the pane at the place at: the message to show, whether
// the pane is listed again, the name its cursor goes to then, and whether its marks are cleared.
type organiseDone struct {
	pane           int
	at             location
	text           string
	reload, unmark bool
	focus          string
	// A move between drive folders lists the destination pane again too, when it still shows the place acted on.
	reloadDest bool
	destPane   int
	destAt     location
}

// locateKind is what asks the drive where an item's folder is: opening it, copying it, or renaming or trashing the item
// there.
type locateKind int

const (
	locateOpen locateKind = iota
	locateRename
	locateTrash
	locateCopy
)

// locateResult is the drive's answer for the item of a list: the drive folder it sits in and its parent directory's
// path, and whether the caller can reach every folder up to the drive's root.
type locateResult struct {
	pane       int
	serial     uint64
	kind       locateKind
	items      []Item
	spaceID    string
	parentPath string
	reachable  bool
	err        error
	// A copy records the destination pane it was started for, so a change to that pane while Locate runs queues
	// nothing rather than building a job from whatever it shows now.
	destPane   int
	destSerial uint64
	destAt     location
}

// locate asks the drive where the first item's folder is.
func (m *model) locate(kind locateKind, items []Item) tea.Cmd {
	ctx, drive, pane, serial := m.ctx, m.drive, m.active, m.panes[m.active].serial
	destPane, destSerial, destAt := 1-pane, m.panes[1-pane].serial, m.panes[1-pane].location()
	return func() tea.Msg {
		spaceID, parentPath, reachable, err := drive.Locate(ctx, items[0].ID)
		msg := locateResult{pane: pane, serial: serial, kind: kind, items: items, spaceID: spaceID,
			parentPath: parentPath, reachable: reachable, err: err}
		if kind == locateCopy {
			msg.destPane, msg.destSerial, msg.destAt = destPane, destSerial, destAt
		}
		return msg
	}
}

// located acts on a locateResult: it opens the item's folder, or asks to rename or trash the item with the location
// in the dialog's title. A folder the caller cannot reach is said so, as no copy can be made there.
func (m *model) located(msg locateResult) tea.Cmd {
	p := &m.panes[msg.pane]
	if p.serial != msg.serial {
		return nil
	}
	if msg.err != nil {
		m.say("Could not find its folder: " + safeError(msg.err))
		return nil
	}
	item := msg.items[0]
	if msg.kind == locateOpen && !msg.reachable {
		if item.Dir {
			return m.openNodePlace(msg.pane, item, msg.spaceID)
		}
		m.say("The folders above it are not shared with you. F5 copies it to this computer.")
		return nil
	}
	if msg.kind == locateOpen {
		name := "a drive folder"
		for _, space := range m.spaces {
			if space.ID == msg.spaceID {
				name = space.Name
				break
			}
		}
		p.places = false
		p.cursor, p.marks = 0, map[string]bool{}
		p.local = false
		p.list, p.query = "", ""
		p.spaceID, p.spaceName = msg.spaceID, name
		p.path = msg.parentPath
		if item.Dir {
			// A folder row opens the folder itself; a file row opens its folder with the cursor on the file.
			p.path = path.Join(msg.parentPath, item.Name)
		}
		cmd := m.requestList(msg.pane)
		if !item.Dir {
			p.focus = item.Name
		}
		return cmd
	}
	if msg.kind == locateCopy {
		return m.locatedCopy(msg)
	}
	for _, it := range msg.items {
		itemPath := ""
		if msg.reachable {
			itemPath = path.Join(msg.parentPath, it.Name)
		}
		if m.copyingAt(msg.spaceID, itemPath, it.ID) {
			m.say(displayName(it.Name, it.Dir, 40) + " is being copied")
			return nil
		}
	}
	where := "in a folder shared with you"
	if msg.reachable {
		name := ""
		for _, space := range m.spaces {
			if space.ID == msg.spaceID {
				name = space.Name
				break
			}
		}
		if name == "" {
			name = "a drive folder"
		}
		where = "in " + progress.Sanitize(name)
		if msg.parentPath != "/" {
			where += progress.Sanitize(msg.parentPath)
		}
	} else if item.OwnerName != "" {
		where = "in a folder shared by " + progress.Sanitize(item.OwnerName)
	}
	if msg.kind == locateRename {
		m.dlg = dialog{kind: inputDialog, options: []string{"OK", "Cancel"}, src: msg.pane,
			at: p.location(), field: item.Name, cursor: utf8.RuneCountInString(item.Name), rename: true,
			target: item, where: where}
	} else {
		m.dlg = dialog{kind: confirmDialog, title: fmt.Sprintf("Move %d items to Trash?", len(msg.items)),
			options: []string{"Move to Trash", "Cancel"}, choice: 1, items: msg.items, src: msg.pane,
			at: p.location(), where: where}
	}
	return nil
}

// mkdirKey answers the F7 key: it asks for the name of a new folder in the active pane's place, local or drive.
func (m *model) mkdirKey() {
	p := m.panes[m.active]
	switch {
	case p.places || !p.local && !p.isNode() && p.spaceID == "" && p.list == "":
		m.say("Choose a folder first")
		return
	case p.list != "":
		m.say("Go to its folder first: press Enter")
		return
	case !p.loaded:
		m.say("Wait for this pane to load")
		return
	}
	m.dlg = dialog{kind: inputDialog, title: "New folder", options: []string{"OK", "Cancel"}, src: m.active,
		at: p.location()}
}

// renameKey answers the Shift-F6 key: it asks for a new name for the marked item, or the item under the cursor, of a
// drive pane.
func (m *model) renameKey() tea.Cmd {
	items, why := m.organiseItems("rename", "The TUI does not rename local files")
	if why == "" && len(items) > 1 {
		why = "Rename one item at a time"
	}
	if why == "" {
		why = m.copying(items)
	}
	if why != "" {
		m.say(why)
		return nil
	}
	if m.panes[m.active].list != "" {
		m.say("Finding where it is…")
		return m.locate(locateRename, items)
	}
	item := items[0]
	m.dlg = dialog{kind: inputDialog, options: []string{"OK", "Cancel"}, src: m.active, at: m.panes[m.active].location(),
		field: item.Name, cursor: utf8.RuneCountInString(item.Name), rename: true, target: item}
	return nil
}

// trashKey answers the F8 key: it asks before moving the marked items, or the item under the cursor, of a drive pane
// to the Trash. Cancel is the default.
func (m *model) trashKey() tea.Cmd {
	items, why := m.organiseItems("move to Trash", "The TUI does not delete local files")
	if why == "" {
		why = m.copying(items)
	}
	if why != "" {
		m.say(why)
		return nil
	}
	if m.panes[m.active].list != "" {
		m.say("Finding where it is…")
		return m.locate(locateTrash, items)
	}
	m.dlg = dialog{kind: confirmDialog, title: fmt.Sprintf("Move %d items to Trash?", len(items)),
		options: []string{"Move to Trash", "Cancel"}, choice: 1, items: items, src: m.active,
		at: m.panes[m.active].location()}
	return nil
}

// organiseItems is what a rename or Trash acts on, as F5 chooses it, or why it cannot act: refusal is the answer for a
// local pane, and verb ends "Choose a file or folder to".
func (m model) organiseItems(verb, refusal string) ([]Item, string) {
	p := m.panes[m.active]
	switch {
	case p.places:
		return nil, "Choose a folder first"
	case p.local:
		return nil, refusal
	case !p.loaded:
		return nil, "Wait for this pane to load"
	}
	items := m.selection(m.active)
	if len(items) == 0 {
		return nil, "Choose a file or folder to " + verb
	}
	return items, ""
}

// locatedCopy queues the copy of a list row now that its folder is known. A reachable row's job carries the folder, so
// a rename or Trash of the item, or of a folder above it, is refused while the copy runs; an unreachable row copies by
// its node id and is guarded by that id alone.
func (m *model) locatedCopy(msg locateResult) tea.Cmd {
	d := &m.panes[msg.destPane]
	if !d.local || !d.loaded || d.serial != msg.destSerial || d.location() != msg.destAt {
		m.say("The other pane changed: press F5 again")
		return nil
	}
	guard := copyGuard{}
	if msg.reachable {
		guard = copyGuard{spaceID: msg.spaceID, parentPath: msg.parentPath}
	}
	for _, item := range msg.items {
		itemPath := ""
		if msg.reachable {
			itemPath = path.Join(msg.parentPath, item.Name)
		}
		if m.copyingAt(msg.spaceID, itemPath, item.ID) {
			m.say(displayName(item.Name, item.Dir, 40) + " is being copied")
			return nil
		}
	}
	items := m.notQueued(msg.items, msg.pane, false)
	if len(items) == 0 {
		return nil
	}
	conflicts := m.conflicts(items, msg.pane)
	if len(conflicts) == 0 {
		return m.queueCopy(items, msg.pane, nil, false, false, false, guard)
	}
	m.dlg = m.conflictDialog(items, conflicts, msg.pane, false, guard)
	return nil
}

// copying says which of the active drive pane's items a queued or running copy reads or writes: the item itself, an
// item in it, or a folder it is in. Such an item is not renamed or moved to the Trash under the copy.
func (m model) copying(items []Item) string {
	p := m.panes[m.active]
	for _, item := range items {
		busy := false
		if p.isNode() {
			busy = m.copyingNode(p.nodeChain(item.ID), item.ID)
		} else {
			busy = m.copyingAt(p.spaceID, path.Join(p.path, item.Name), item.ID)
		}
		if busy {
			return displayName(item.Name, item.Dir, 40) + " is being copied"
		}
	}
	return ""
}

// copyingNode reports whether a queued or running copy reads a node-place item, given its chain of ids from the opened
// folder down to and including the item. The item is refused when it holds the copied thing (its id is in the job's
// GuardChain), or when it lies inside the copied thing (the job's id is in the item's chain).
func (m model) copyingNode(chain []string, id string) bool {
	jobs := m.queue
	if m.busy {
		jobs = append([]job{m.running.job}, jobs...)
	}
	for _, j := range jobs {
		t := j.transfer
		if id != "" {
			for _, held := range j.guardChain {
				if held == id {
					return true
				}
			}
		}
		for _, c := range chain {
			if c != "" && (c == t.ID || c == t.GuardID) {
				return true
			}
		}
	}
	return false
}

// copyingAt reports whether a queued or running copy reads or writes the drive item with node id at spaceID:itemPath.
// An empty itemPath checks only the id, for an item whose folder cannot be reached. A by-id job's path is its
// GuardPath in GuardSpaceID when it has no Remote.
func (m model) copyingAt(spaceID, itemPath, id string) bool {
	jobs := m.queue
	if m.busy {
		jobs = append([]job{m.running.job}, jobs...)
	}
	for _, j := range jobs {
		t := j.transfer
		if id != "" {
			if id == t.ID || id == t.GuardID {
				return true
			}
			for _, held := range j.guardChain {
				if held == id {
					return true
				}
			}
		}
		if itemPath == "" {
			continue
		}
		jobSpace, other := t.SpaceID, t.Remote
		if t.Upload {
			other = path.Join(t.Remote, filepath.Base(t.Local))
		}
		if t.Remote == "" && t.GuardPath != "" {
			jobSpace, other = t.GuardSpaceID, t.GuardPath
		}
		if jobSpace == spaceID && (within(itemPath, other) || within(other, itemPath)) {
			return true
		}
	}
	return false
}

// within reports whether the drive path p is dir or inside it.
func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// inputKey edits the input dialog's name. Enter takes the chosen button, OK at first; Esc cancels; Tab moves between
// the buttons.
func (m *model) inputKey(key tea.Key) (tea.Model, tea.Cmd) {
	d := &m.dlg
	n := utf8.RuneCountInString(d.field)
	switch key.Code {
	case tea.KeyEscape:
		m.dlg = dialog{}
	case tea.KeyEnter:
		if d.choice != 0 {
			m.dlg = dialog{}
			return *m, nil
		}
		return m.submitName()
	case tea.KeyTab:
		d.choice = 1 - d.choice
	case tea.KeyLeft:
		d.cursor = max(0, d.cursor-1)
	case tea.KeyRight:
		d.cursor = min(n, d.cursor+1)
	case tea.KeyHome:
		d.cursor = 0
	case tea.KeyEnd:
		d.cursor = n
	case tea.KeyBackspace:
		if d.cursor > 0 {
			d.field = d.field[:runeOffset(d.field, d.cursor-1)] + d.field[runeOffset(d.field, d.cursor):]
			d.cursor--
		}
	case tea.KeyDelete:
		if d.cursor < n {
			d.field = d.field[:runeOffset(d.field, d.cursor)] + d.field[runeOffset(d.field, d.cursor+1):]
		}
	default:
		if key.Text != "" && key.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
			m.insert(key.Text)
		}
	}
	return *m, nil
}

// insert puts typed or pasted text at the input dialog's cursor, without its line breaks.
func (m *model) insert(text string) {
	text = strings.NewReplacer("\r", "", "\n", "").Replace(text)
	d := &m.dlg
	at := runeOffset(d.field, d.cursor)
	d.field = d.field[:at] + text + d.field[at:]
	d.cursor += utf8.RuneCountInString(text)
}

// runeOffset is the byte offset of rune n of s, counting an invalid byte as one rune, as the cursor does. Edits cut at
// these offsets, so a byte that is not valid UTF-8 stays as it is and nameProblem still refuses the name.
func runeOffset(s string, n int) int {
	at := 0
	for ; n > 0 && at < len(s); n-- {
		_, size := utf8.DecodeRuneInString(s[at:])
		at += size
	}
	return at
}

// submitName takes the input dialog's name. A name nameProblem refuses keeps the dialog open and says why; a rename to
// the same name closes it and does nothing.
func (m *model) submitName() (tea.Model, tea.Cmd) {
	d := m.dlg
	if d.search {
		query := strings.TrimSpace(d.field)
		if why := searchProblem(query); why != "" {
			m.say(why)
			return *m, nil
		}
		m.dlg = dialog{}
		return *m, m.enterList(d.src, "search", query)
	}
	name := d.field
	if why := nameProblem(name); why != "" {
		m.say(why)
		return *m, nil
	}
	m.dlg = dialog{}
	if d.rename && name == d.target.Name {
		return *m, nil
	}
	ctx, drive, local := m.ctx, m.drive, m.local
	done := organiseDone{pane: d.src, at: d.at, focus: name}
	if d.rename {
		item := d.target
		return *m, func() tea.Msg {
			if err := drive.Rename(ctx, item.ID, name); err != nil {
				done.text = fmt.Sprintf("Could not rename %s: %s", displayName(item.Name, item.Dir, 40), safeError(err))
				return done
			}
			done.reload = true
			return done
		}
	}
	return *m, func() tea.Msg {
		var err error
		switch {
		case d.at.local:
			err = local.Mkdir(filepath.Join(d.at.path, name))
		case d.at.node != "":
			err = drive.MkdirIn(ctx, d.at.nodeFolder, d.at.node, name)
		default:
			err = drive.Mkdir(ctx, d.at.spaceID, d.at.path, name)
		}
		if err != nil {
			done.text = fmt.Sprintf("Could not make the folder %s: %s", displayName(name, true, 40), safeError(err))
			return done
		}
		done.reload = true
		return done
	}
}

// trash moves the confirm dialog's items to the Trash one after another, and stops at the first that fails. The pane
// is listed again when any went; its marks are cleared when all went.
func (m *model) trash(d dialog) tea.Cmd {
	ctx, drive := m.ctx, m.drive
	return func() tea.Msg {
		done := organiseDone{pane: d.src, at: d.at}
		for i, item := range d.items {
			if err := drive.Trash(ctx, item.ID, ""); err != nil {
				done.text = fmt.Sprintf("Moved %d of %d to Trash: %s", i, len(d.items), safeError(err))
				done.reload = i > 0
				return done
			}
		}
		done.text = "Moved " + countText(len(d.items), "item") + " to Trash"
		done.reload, done.unmark = true, true
		return done
	}
}

// organised shows an action's result, and lists its pane again when the pane still shows the place it acted on. A move
// between drive folders lists the destination pane too.
func (m *model) organised(msg organiseDone) tea.Cmd {
	m.say(msg.text)
	var cmds []tea.Cmd
	p := &m.panes[msg.pane]
	if msg.reload && !p.places && p.location() == msg.at {
		if msg.unmark {
			p.marks = map[string]bool{}
		}
		cmds = append(cmds, m.requestList(msg.pane))
		p.focus = msg.focus
	}
	if msg.reloadDest {
		d := &m.panes[msg.destPane]
		if !d.places && d.location() == msg.destAt {
			cmds = append(cmds, m.requestList(msg.destPane))
		}
	}
	switch len(cmds) {
	case 0:
		return nil
	case 1:
		return cmds[0]
	}
	return tea.Batch(cmds...)
}
