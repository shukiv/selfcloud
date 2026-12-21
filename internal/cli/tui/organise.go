// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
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

// mkdirKey answers the F7 key: it asks for the name of a new folder in the active pane's place, local or drive.
func (m *model) mkdirKey() {
	p := m.panes[m.active]
	switch {
	case p.places || !p.local && p.spaceID == "":
		m.say("Choose a folder first")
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
func (m *model) renameKey() {
	items, why := m.organiseItems("rename", "The TUI does not rename local files")
	if why == "" && len(items) > 1 {
		why = "Rename one item at a time"
	}
	if why == "" {
		why = m.copying(items)
	}
	if why != "" {
		m.say(why)
		return
	}
	item := items[0]
	m.dlg = dialog{kind: inputDialog, options: []string{"OK", "Cancel"}, src: m.active, at: m.panes[m.active].location(),
		field: item.Name, cursor: utf8.RuneCountInString(item.Name), rename: true, target: item}
}

// trashKey answers the F8 key: it asks before moving the marked items, or the item under the cursor, of a drive pane
// to the Trash. Cancel is the default.
func (m *model) trashKey() {
	items, why := m.organiseItems("move to Trash", "The TUI does not delete local files")
	if why == "" {
		why = m.copying(items)
	}
	if why != "" {
		m.say(why)
		return
	}
	m.dlg = dialog{kind: confirmDialog, title: fmt.Sprintf("Move %d items to Trash?", len(items)),
		options: []string{"Move to Trash", "Cancel"}, choice: 1, items: items, src: m.active,
		at: m.panes[m.active].location()}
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

// copying says which of the active drive pane's items a queued or running copy reads or writes: the item itself, an
// item in it, or a folder it is in. Such an item is not renamed or moved to the Trash under the copy.
func (m model) copying(items []Item) string {
	p := m.panes[m.active]
	jobs := m.queue
	if m.busy {
		jobs = append([]job{m.running.job}, jobs...)
	}
	for _, item := range items {
		at := path.Join(p.path, item.Name)
		for _, j := range jobs {
			t := j.transfer
			other := t.Remote
			if t.Upload {
				other = path.Join(t.Remote, filepath.Base(t.Local))
			}
			if t.SpaceID == p.spaceID && (within(at, other) || within(other, at)) {
				return displayName(item.Name, item.Dir, 40) + " is being copied"
			}
		}
	}
	return ""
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
		if d.at.local {
			err = local.Mkdir(filepath.Join(d.at.path, name))
		} else {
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
			if err := drive.Trash(ctx, item.ID); err != nil {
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
