// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

type dialogKind int

const (
	noDialog dialogKind = iota
	conflictDialog
	quitDialog
	// inputDialog asks for a name: a new folder's, or a rename's.
	inputDialog
	// confirmDialog asks before moving items to the Trash.
	confirmDialog
)

const (
	dialogBackground = "#132235"
	fieldBackground  = "#0b1828"
)

// dialog is a choice drawn over the panes: what to do with names a copy would take, or quitting while a job runs.
type dialog struct {
	kind    dialogKind
	title   string
	body    string
	help    string
	options []string
	choice  int
	// The copy or move that waits for the conflict choice: every item, the items whose names are taken, and the
	// source pane.
	items, conflicts []Item
	src              int
	// move marks the choice as a move's: a drive-to-drive move uses the server's move; a download queues move jobs.
	move bool
	// The input dialog: the text as typed, the cursor as a rune index into it, and for a rename the item it renames.
	field  string
	cursor int
	rename bool
	// search makes the input dialog a drive search rather than a name editor.
	search bool
	target Item
	// where locates the item of a rename or Trash started from a list, such as "in My files/sub".
	where string
	// guard is where a list row's copy sits, so the jobs it queues can carry it for the rename and Trash guards.
	guard copyGuard
	// at is the place the dialog's action acts on: the pane src showed when the dialog opened.
	at location
}

// location is the place a pane shows. An action's result moves the pane's cursor only while the pane still shows it.
type location struct {
	local         bool
	list, query   string
	spaceID, path string
	// node is the directory a node place shows, and nodeFolder the drive folder that holds it; both are "" otherwise.
	node, nodeFolder string
}

func (p pane) location() location {
	l := location{local: p.local, list: p.list, query: p.query, spaceID: p.spaceID, path: p.path, node: p.nodeID()}
	if p.isNode() {
		l.nodeFolder = p.nodeSpace
	}
	return l
}

// nameProblem is why a typed name cannot be a file or folder name, or "" when it can. Spaces at the ends are kept.
func nameProblem(name string) string {
	switch {
	case name == "":
		return "Type a name"
	case !utf8.ValidString(name):
		return "A name must be valid UTF-8"
	case name == "." || name == "..":
		return "A name cannot be . or .."
	case strings.ContainsAny(name, `/\`):
		return `A name cannot contain / or \`
	case len(name) > 255:
		return "A name can be at most 255 bytes"
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return "A name cannot contain control characters"
		}
	}
	return ""
}

// searchProblem is why typed words cannot be a drive search, or "" when they can. A slash is allowed, unlike in a name.
func searchProblem(query string) string {
	switch {
	case query == "":
		return "Type words to search for"
	case !utf8.ValidString(query):
		return "A search must be valid UTF-8"
	case len(query) > 256:
		return "A search is at most 256 bytes"
	}
	for _, r := range query {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return "A search cannot contain control characters"
		}
	}
	return ""
}

// conflictDialog asks once what to do with the items whose names are taken at the destination. A drive-to-drive move
// takes the upload's options, because the server can rename a moved item; a downloaded move takes the download's.
func (m model) conflictDialog(items, conflicts []Item, src int, move bool, guard copyGuard) dialog {
	upload := m.panes[src].local
	serverMove := move && !m.panes[src].local && !m.panes[1-src].local
	dest := displayName(placeLabel(m.panes[1-src]), false, 30)
	unit, anyDir := conflictUnit(conflicts)
	n := len(conflicts)
	title := fmt.Sprintf("%d %ss already exist in %s", n, unit, dest)
	if n == 1 {
		title = fmt.Sprintf("1 %s already exists in %s", unit, dest)
	}
	shown := make([]string, 0, n)
	for _, item := range conflicts {
		shown = append(shown, displayName(item.Name, item.Dir, 40))
	}
	applies := "Your choice applies to " + scopeText(n, unit) + "."
	if anyDir {
		it := "them"
		if n == 1 {
			it = "it"
		}
		applies = "Your choice applies to " + scopeText(n, unit) + " and every file in " + it + "."
	}
	d := dialog{kind: conflictDialog, title: title, body: strings.Join(shown, "   "), choice: 1, items: items,
		conflicts: conflicts, src: src, move: move, guard: guard}
	switch {
	case serverMove:
		d.help = "Replace replaces the item there. Keep both lets the server rename the moved items. " + applies
		d.options = []string{"Replace", "Keep both", "Skip", "Cancel"}
	case upload:
		d.help = "Replace saves a new version. Keep both lets the server rename the copies. " + applies
		d.options = []string{"Replace", "Keep both", "Skip", "Cancel"}
	default:
		d.help = "Replace overwrites the local copies. " + applies
		d.options = []string{"Replace", "Skip", "Cancel"}
	}
	return d
}

// conflictUnit is "item" when a folder is among the conflicts, else "file".
func conflictUnit(conflicts []Item) (string, bool) {
	for _, item := range conflicts {
		if item.Dir {
			return "item", true
		}
	}
	return "file", false
}

func scopeText(n int, unit string) string {
	switch n {
	case 1:
		return "the " + unit
	case 2:
		return "both " + unit + "s"
	}
	return fmt.Sprintf("all %d %ss", n, unit)
}

// quitDialog asks before quitting with a job running.
func (m model) quitDialog() dialog {
	r := m.running
	verb := "download"
	if r.transfer.Upload {
		verb = "upload"
	}
	name := displayName(r.name, r.transfer.Dir, 40)
	state := name + " is not complete."
	if pct, ok := percent(r.progress); ok {
		state = fmt.Sprintf("%s is %d%% complete.", name, pct)
	}
	return dialog{kind: quitDialog, title: "Stop the " + verb + " and quit?",
		body: state + " Copy it again to resume. Nothing runs after you quit.", options: []string{"Stop and quit",
			"Keep working"}, choice: 1}
}

// dialogKey moves the choice with the arrow keys, takes it with Enter, and cancels with Esc (the last button).
func (m *model) dialogKey(key tea.Key) (tea.Model, tea.Cmd) {
	if m.dlg.kind == inputDialog {
		return m.inputKey(key)
	}
	n := len(m.dlg.options)
	switch key.Code {
	case tea.KeyLeft, tea.KeyUp:
		m.dlg.choice = (m.dlg.choice + n - 1) % n
	case tea.KeyRight, tea.KeyDown, tea.KeyTab:
		m.dlg.choice = (m.dlg.choice + 1) % n
	case tea.KeyEscape:
		return m.dialogChoose(n - 1)
	case tea.KeyEnter:
		return m.dialogChoose(m.dlg.choice)
	}
	return *m, nil
}

func (m *model) dialogChoose(i int) (tea.Model, tea.Cmd) {
	d := m.dlg
	option := d.options[i]
	m.dlg = dialog{}
	if d.kind == quitDialog {
		if option == "Stop and quit" {
			return m.stopAndQuit()
		}
		m.ctrlC = false
		return *m, nil
	}
	if d.kind == confirmDialog {
		if option == "Move to Trash" {
			return *m, m.trash(d)
		}
		return *m, nil
	}
	upload := m.panes[d.src].local
	serverMove := d.move && !m.panes[d.src].local && !m.panes[1-d.src].local
	n := len(d.conflicts)
	unit, _ := conflictUnit(d.conflicts)
	canceled := "Copy canceled"
	if d.move {
		canceled = "Move canceled"
	}
	switch option {
	case "Replace":
		switch {
		case serverMove && n == 1:
			m.say("Replace · Replace the item there")
		case serverMove:
			m.say("Replace · Replace the items there")
		case upload && n == 1:
			m.say("Replace · Save a new version")
		case upload:
			m.say("Replace · Save new versions")
		case n == 1:
			m.say("Replace · Overwrite the local copy")
		default:
			m.say("Replace · Overwrite the local copies")
		}
		if serverMove {
			return *m, m.moveDrive(d.items, d.src, conflictNames(d), files.ConflictReplace)
		}
		return *m, m.queueCopy(d.items, d.src, conflictNames(d), true, false, d.move, d.guard)
	case "Keep both":
		if n == 1 {
			m.say("Keep both · Assign a new name")
		} else {
			m.say("Keep both · Assign new names")
		}
		if serverMove {
			return *m, m.moveDrive(d.items, d.src, conflictNames(d), files.ConflictRename)
		}
		return *m, m.queueCopy(d.items, d.src, conflictNames(d), false, true, d.move, d.guard)
	case "Skip":
		m.say("Skip " + scopeText(n, unit))
		taken := conflictNames(d)
		var rest []Item
		for _, item := range d.items {
			if !taken[item.Name] {
				rest = append(rest, item)
			}
		}
		if len(rest) == 0 {
			return *m, nil
		}
		if serverMove {
			return *m, m.moveDrive(rest, d.src, nil, files.ConflictFail)
		}
		return *m, m.queueCopy(rest, d.src, nil, false, false, d.move, d.guard)
	}
	m.say(canceled)
	return *m, nil
}

// conflictNames are the names the dialog listed, the only items its choice applies to.
func conflictNames(d dialog) map[string]bool {
	out := map[string]bool{}
	for _, item := range d.conflicts {
		out[item.Name] = true
	}
	return out
}

// render draws the dialog's box for a screen of width by height cells. A box taller than the screen drops the help
// first, then the line of names (the title keeps their count), then the blank lines; the buttons always show.
func (d dialog) render(width, height int) string {
	boxWidth := max(20, min(60, width-2))
	inner := boxWidth - 4
	edge := func(s string) string { return colorStyle(s, "#75d9d0", dialogBackground, false) }
	pad := colorStyle(" ", "", dialogBackground, false)
	row := func(content string) string { return edge("│") + pad + content + pad + edge("│") }
	text := func(s, color string, bold bool) string {
		return row(colorStyle(fit(s, inner), color, dialogBackground, bold))
	}
	var body []string
	switch {
	case d.kind == inputDialog:
		body = []string{row(d.fieldLine(inner))}
	case d.body == "":
	case d.kind == conflictDialog:
		body = []string{text(d.body, "#e5edf7", false)}
	default:
		for _, line := range wrapWords(d.body, inner) {
			body = append(body, text(line, "#e5edf7", false))
		}
	}
	var help []string
	for _, line := range wrapWords(d.help, inner) {
		help = append(help, text(line, "#97aabe", false))
	}
	var buttons []string
	for _, line := range d.buttons(inner) {
		buttons = append(buttons, row(line))
	}
	blank := text("", "", false)
	build := func(withHelp, withNames, withBlanks bool) []string {
		lines := []string{edge("┌" + strings.Repeat("─", boxWidth-2) + "┐"), text(d.heading(inner), "#ffcd70", true)}
		section := func(part []string) {
			if len(part) == 0 {
				return
			}
			if withBlanks {
				lines = append(lines, blank)
			}
			lines = append(lines, part...)
		}
		if withNames || d.kind != conflictDialog {
			section(body)
		}
		if withHelp {
			section(help)
		}
		section(buttons)
		return append(lines, edge("└"+strings.Repeat("─", boxWidth-2)+"┘"))
	}
	lines := build(true, true, true)
	for _, step := range [][3]bool{{false, true, true}, {false, false, true}, {false, false, false}} {
		if len(lines) <= height {
			break
		}
		lines = build(step[0], step[1], step[2])
	}
	return strings.Join(lines, "\n")
}

// heading is the dialog's title for a box inner cells wide: a name in it is sanitized and shortened to fit, keeping its
// extension.
func (d dialog) heading(inner int) string {
	switch {
	case d.kind == inputDialog && d.rename:
		prefix := "Rename "
		suffix := ""
		if d.where != "" {
			suffix = " " + d.where
		}
		return prefix + displayName(d.target.Name, d.target.Dir, inner-lipgloss.Width(prefix)-lipgloss.Width(suffix)) + suffix
	case d.kind == confirmDialog && len(d.items) == 1:
		item := d.items[0]
		suffix := ""
		if d.where != "" {
			suffix = " " + d.where
		}
		tail := " to Trash?"
		return "Move " + displayName(item.Name, item.Dir, inner-lipgloss.Width("Move ")-lipgloss.Width(suffix)-
			lipgloss.Width(tail)) + suffix + tail
	}
	return d.title
}

// fieldLine draws the input dialog's text in width cells, each rune sanitized and measured as drawn, scrolled so that
// the cursor shows; the cursor is a reversed cell.
func (d dialog) fieldLine(width int) string {
	runes := []rune(d.field)
	cells := make([]string, len(runes)+1)
	for i, r := range runes {
		cells[i] = progress.Sanitize(string(r))
	}
	cells[len(runes)] = " " // The cell past the end, where the cursor stands to add text.
	cursor := clamp(d.cursor, len(cells))
	start, used := cursor, lipgloss.Width(cells[cursor])
	for start > 0 && used+lipgloss.Width(cells[start-1]) <= width {
		start--
		used += lipgloss.Width(cells[start])
	}
	var before, after strings.Builder
	shown := used
	before.WriteString(strings.Join(cells[start:cursor], ""))
	for _, cell := range cells[cursor+1:] {
		if shown+lipgloss.Width(cell) > width {
			break
		}
		after.WriteString(cell)
		shown += lipgloss.Width(cell)
	}
	field := func(s string) string { return colorStyle(s, "#e5edf7", fieldBackground, false) }
	at := colorStyle(cells[cursor], "#091e21", "#69efbb", false)
	if os.Getenv("NO_COLOR") != "" {
		at = lipgloss.NewStyle().Reverse(true).Render(cells[cursor])
	}
	return field(before.String()) + at + field(after.String()+strings.Repeat(" ", max(0, width-shown)))
}

// buttons draws the options in rows of at most width cells; the chosen one is mint, or reversed without colour.
func (d dialog) buttons(width int) []string {
	var rows []string
	var b strings.Builder
	used := 0
	flush := func() {
		rows = append(rows, b.String()+colorStyle(strings.Repeat(" ", max(0, width-used)), "", dialogBackground, false))
		b.Reset()
		used = 0
	}
	for i, option := range d.options {
		label := truncateCells("["+option+"]", width)
		if used > 0 && used+1+lipgloss.Width(label) > width {
			flush()
		}
		if used > 0 {
			b.WriteString(colorStyle(" ", "", dialogBackground, false))
			used++
		}
		used += lipgloss.Width(label)
		switch {
		case i != d.choice:
			b.WriteString(colorStyle(label, "#e5edf7", dialogBackground, false))
		case os.Getenv("NO_COLOR") != "":
			b.WriteString(lipgloss.NewStyle().Reverse(true).Render(label))
		default:
			b.WriteString(colorStyle(label, "#091e21", "#69efbb", true))
		}
	}
	flush()
	return rows
}

// wrapWords breaks text into lines of at most width cells, at spaces.
func wrapWords(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case lipgloss.Width(line+" "+word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// overlay draws box over the middle of a screen of width by height cells and keeps every line width cells wide.
func overlay(screen, box string, width, height int) string {
	x := max(0, (width-lipgloss.Width(box))/2)
	y := max(0, (height-lipgloss.Height(box))/2)
	canvas := lipgloss.NewCanvas(width, height)
	canvas.Compose(lipgloss.NewCompositor(lipgloss.NewLayer(screen), lipgloss.NewLayer(box).X(x).Y(y).Z(1)))
	lines := strings.Split(canvas.Render(), "\n")
	for len(lines) < height {
		lines = append(lines, "")
	}
	lines = lines[:height]
	for i, line := range lines {
		lines[i] = line + strings.Repeat(" ", max(0, width-lipgloss.Width(line)))
	}
	return strings.Join(lines, "\n")
}
