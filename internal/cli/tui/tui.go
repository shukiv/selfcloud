// SPDX-License-Identifier: AGPL-3.0-or-later

// Package tui implements the two-pane terminal file manager: local and drive browsing, and copies between them.
package tui

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"golang.org/x/term"
)

type Item struct {
	// ID is the drive node's id; a local item has none.
	ID string
	// SpaceID is the drive folder a list item is in; it is empty for folder listings and local items.
	SpaceID string
	// OwnerName is the display name of the list item's owner, when the server gave one.
	OwnerName string
	Name      string
	Dir       bool
	Size      int64
	Modified  time.Time
}
type Space struct{ ID, Name, Kind, Role string }

// nodeEntry is one folder of a node place: the id the server gave it and its name.
type nodeEntry struct{ id, name string }

type Drive interface {
	Home(ctx context.Context) (spaceID string, err error)
	Spaces(ctx context.Context) ([]Space, error)
	List(ctx context.Context, spaceID, dir string) ([]Item, error)
	// ListNode lists every page of the children of the directory node id.
	ListNode(ctx context.Context, id string) ([]Item, error)
	// MkdirIn makes the folder name in the directory node parentID, in the drive folder folderID.
	MkdirIn(ctx context.Context, folderID, parentID, name string) error
	// Copy runs one transfer and reports its progress to report, which never blocks.
	Copy(ctx context.Context, t Transfer, report func(Progress)) (Progress, error)
	// Fetch downloads one move's item as Copy does, verifies it, and returns nil only when every file verified.
	Fetch(ctx context.Context, t Transfer, report func(Progress)) (Progress, error)
	// Move moves the node id into the directory dir of the drive folder spaceID, with the name-conflict policy on.
	Move(ctx context.Context, id, spaceID, dir string, on files.Conflict) error
	// Mkdir makes the folder name in the directory dir of the drive folder spaceID.
	Mkdir(ctx context.Context, spaceID, dir, name string) error
	Rename(ctx context.Context, id, name string) error
	// Trash checks the node's version when etag is nonempty.
	Trash(ctx context.Context, id, etag string) error
	// ListItems returns up to max items of a drive list: kind is "starred", "recent", "shared" or "search" (query is
	// the search's words, used only for "search"). more reports that the server had more.
	ListItems(ctx context.Context, kind, query string, max int) (items []Item, more bool, err error)
	// Locate says where node id sits: its drive folder and the path of its parent directory ("/" at the root).
	// reachable is false when the caller cannot reach every directory up to the folder's root.
	Locate(ctx context.Context, id string) (spaceID, parentPath string, reachable bool, err error)
}
type Local interface {
	List(dir string) ([]Item, error)
	// Exists reports whether a name is taken, without following a symbolic link.
	Exists(path string) (bool, error)
	// Mkdir makes one folder; a name that is taken is an error, and nothing is replaced.
	Mkdir(path string) error
}

type pane struct {
	local                    bool
	path, spaceID, spaceName string
	// list is "" for a folder place, else the kind of drive list the pane shows: "starred", "recent", "shared" or
	// "search". query holds a search's words.
	list, query string
	items       []Item
	cursor      int
	marks       map[string]bool
	places      bool
	placeCursor int
	// node is a folder opened by node id and the folders pushed below it, from the opened folder to the directory
	// shown, and nodeSpace is the drive folder that holds it. A node place has no list or path.
	node      []nodeEntry
	nodeSpace string
	// back is the list a node place returns to when its opened folder is left: the list's kind and query, and the
	// item's name the cursor goes to. A node place opened from no list goes to Places instead.
	backList, backQuery, backFocus string
	loaded                         bool
	serial                         uint64
	// focus is the name the cursor goes to when the listing last asked for comes: a new folder's, or a rename's.
	focus string
}
type model struct {
	drive          Drive
	local          Local
	panes          [2]pane
	active         int
	width, height  int
	startDir, home string
	spaces         []Space
	message        string
	help           bool
	quit           bool
	ctx            context.Context
	cancel         context.CancelFunc
	lastClick      time.Time
	lastClickPane  int
	lastClickRow   int
	// listError is the message of the last failed listing, cleared by the next listing that works.
	listError    string
	messageUntil time.Time
	now          func() time.Time
	// The copies: the queue, the running job, and the channel its progress comes on.
	queue     []job
	busy      bool
	running   runningJob
	jobSerial int
	events    chan tea.Msg
	listening bool
	dlg       dialog
	quitting  bool
	ctrlC     bool
}

func newModel(d Drive, l Local, startDir string, width, height int) model {
	startDir = cleanLocalStart(startDir)
	ctx, cancel := context.WithCancel(context.Background())
	m := model{drive: d, local: l, width: width, height: height, startDir: startDir, ctx: ctx, cancel: cancel,
		now: time.Now, events: make(chan tea.Msg, 1)}
	m.panes[0] = pane{local: true, path: startDir, marks: map[string]bool{}}
	m.panes[1] = pane{path: "/", marks: map[string]bool{}}
	return m
}

type listResult struct {
	pane   int
	serial uint64
	items  []Item
	// more says a drive list had more items than the pane shows.
	more bool
	err  error
}

// maxListItems is the most items one drive list shows.
const maxListItems = 500

type homeResult struct {
	id  string
	err error
}
type spacesResult struct {
	spaces []Space
	err    error
}

func loadLocal(l Local, dir string, index int, serial uint64) tea.Cmd {
	return func() tea.Msg {
		items, err := l.List(dir)
		return listResult{pane: index, serial: serial, items: items, err: err}
	}
}
func loadDrive(d Drive, ctx context.Context, id, dir string, index int, serial uint64) tea.Cmd {
	return func() tea.Msg {
		items, err := d.List(ctx, id, dir)
		return listResult{pane: index, serial: serial, items: items, err: err}
	}
}
func loadNode(d Drive, ctx context.Context, id string, index int, serial uint64) tea.Cmd {
	return func() tea.Msg {
		items, err := d.ListNode(ctx, id)
		return listResult{pane: index, serial: serial, items: items, err: err}
	}
}
func loadItems(d Drive, ctx context.Context, kind, query string, max int, index int, serial uint64) tea.Cmd {
	return func() tea.Msg {
		items, more, err := d.ListItems(ctx, kind, query, max)
		if len(items) > max {
			items, more = items[:max], true
		}
		return listResult{pane: index, serial: serial, items: items, more: more, err: err}
	}
}
func (m model) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { id, err := m.drive.Home(m.ctx); return homeResult{id: id, err: err} }, loadLocal(m.local, m.startDir, 0, 0))
}
func (m *model) requestList(index int) tea.Cmd {
	p := &m.panes[index]
	p.serial++
	p.loaded = false
	p.focus = ""
	if p.local {
		return loadLocal(m.local, p.path, index, p.serial)
	}
	if p.isNode() {
		return loadNode(m.drive, m.ctx, p.nodeID(), index, p.serial)
	}
	if p.list != "" {
		return loadItems(m.drive, m.ctx, p.list, p.query, maxListItems, index, p.serial)
	}
	return loadDrive(m.drive, m.ctx, p.spaceID, p.path, index, p.serial)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case homeResult:
		if msg.err != nil {
			m.message = safeError(msg.err)
			m.panes[1].places = true
			return m, nil
		}
		m.home = msg.id
		if msg.id == "" {
			m.panes[1].places = true
			return m, func() tea.Msg { spaces, err := m.drive.Spaces(m.ctx); return spacesResult{spaces, err} }
		}
		return m, tea.Batch(func() tea.Msg { spaces, err := m.drive.Spaces(m.ctx); return spacesResult{spaces, err} },
			m.enterSpace(1, Space{ID: msg.id}))
	case spacesResult:
		if msg.err != nil {
			m.message = safeError(msg.err)
		} else {
			m.spaces = msg.spaces
			for _, space := range msg.spaces {
				if space.ID == m.panes[1].spaceID {
					m.panes[1].spaceName = space.Name
					break
				}
			}
		}
	case listResult:
		p := &m.panes[msg.pane]
		if msg.serial != p.serial {
			return m, nil
		}
		p.loaded = true
		if msg.err != nil {
			if p.isNode() && accessLost(msg.err) {
				m.say(safeError(msg.err))
				return m, m.leaveNode(msg.pane)
			}
			m.message = safeError(msg.err)
			m.listError = m.message
			p.items = nil
			p.marks = map[string]bool{}
			p.focus = ""
			return m, nil
		}
		if p.list != "" {
			// A drive list keeps the server's order.
			p.items = msg.items
		} else {
			p.items = sortedItems(msg.items)
		}
		p.cursor = clamp(p.cursor, len(m.rows(*p)))
		if p.focus != "" {
			// The drive compares names as the server does, which may have changed the name.
			for i, r := range m.rows(*p) {
				if !r.parent && (r.item.Name == p.focus || !p.local && nameKey(r.item.Name) == nameKey(p.focus)) {
					p.cursor = i
					break
				}
			}
			p.focus = ""
		}
		// Marks are by name: a reload keeps only the names still listed.
		marks := map[string]bool{}
		for _, item := range p.items {
			if p.marks[item.Name] {
				marks[item.Name] = true
			}
		}
		p.marks = marks
		if m.message != "" && m.message == m.listError {
			m.message = ""
		}
		m.listError = ""
		if msg.more {
			m.say(fmt.Sprintf("Showing the first %d items", maxListItems))
		}
	case locateResult:
		return m, m.located(msg)
	case organiseDone:
		return m, m.organised(msg)
	case tea.PasteMsg:
		if m.dlg.kind == inputDialog && !m.quitting {
			m.insert(msg.Content)
		}
	case jobProgressMsg:
		return m, m.jobProgress(msg)
	case jobDoneMsg:
		return m.jobDone(msg)
	case quitTimeoutMsg:
		if m.quitting {
			return m.exit()
		}
	case tea.KeyPressMsg:
		key := msg.Key()
		text := key.Text
		if key.Mod&tea.ModCtrl != 0 && (key.Code == 'c' || text == "c") {
			// Ctrl-C with a job running asks first; a second Ctrl-C stops the job and quits.
			switch {
			case m.quitting || !m.busy:
				return m.exit()
			case m.ctrlC:
				return m.stopAndQuit()
			}
			m.ctrlC, m.help = true, false
			m.dlg = m.quitDialog()
			return m, nil
		}
		if m.quitting {
			return m, nil
		}
		if m.dlg.kind != noDialog {
			return m.dialogKey(key)
		}
		if m.help {
			if key.Code == tea.KeyEscape || text == "?" || key.Code == tea.KeyF1 {
				m.help = false
			}
			return m, nil
		}
		if key.Mod&tea.ModCtrl != 0 && (key.Code == 'r' || text == "r") {
			return m, m.requestList(m.active)
		}
		p := &m.panes[m.active]
		switch {
		case key.Code == tea.KeyF10 || text == "q":
			if m.busy {
				m.dlg = m.quitDialog()
				return m, nil
			}
			return m.exit()
		case key.Code == tea.KeyF5 || text == "c":
			return m, m.copyKey()
		case key.Code == tea.KeyF6 && key.Mod&tea.ModShift == 0 || text == "m":
			return m, m.moveKey()
		case key.Code == tea.KeyF7 || text == "n":
			m.mkdirKey()
		case key.Code == tea.KeyF6 && key.Mod&tea.ModShift != 0 || text == "r":
			return m, m.renameKey()
		case key.Code == tea.KeyF8 || key.Code == tea.KeyDelete || text == "d":
			return m, m.trashKey()
		case unbuiltLabel(key.Code) != "":
			// Shift-F6 is rename, above; a key not built yet only says so.
			m.say(unbuiltLabel(key.Code) + " is not available yet")
		case text == "x":
			m.stopKey()
		case key.Code == tea.KeyF1 || text == "?":
			m.help = true
		case key.Code == tea.KeyTab:
			m.active = 1 - m.active
		case text == "/":
			m.dlg = dialog{kind: inputDialog, title: "Search the drive", options: []string{"OK", "Cancel"},
				src: m.active, at: p.location(), search: true}
			return m, nil
		case key.Code == tea.KeyF2 || text == "g":
			return m, m.openPlaces()
		case key.Code == tea.KeyUp:
			if p.places {
				p.placeCursor = clamp(p.placeCursor-1, len(m.placeChoices(*p)))
			} else {
				m.moveCursor(-1)
			}
		case key.Code == tea.KeyDown:
			if p.places {
				p.placeCursor = clamp(p.placeCursor+1, len(m.placeChoices(*p)))
			} else {
				m.moveCursor(1)
			}
		case key.Code == tea.KeyPgUp:
			m.moveCursor(-m.pageSize())
		case key.Code == tea.KeyPgDown:
			m.moveCursor(m.pageSize())
		case key.Code == tea.KeyHome:
			if p.places {
				p.placeCursor = 0
			} else {
				p.cursor = 0
			}
		case key.Code == tea.KeyEnd:
			if p.places {
				p.placeCursor = max(0, len(m.placeChoices(*p))-1)
			} else {
				p.cursor = max(0, len(m.rows(*p))-1)
			}
		case key.Code == tea.KeySpace || text == " " || key.Code == tea.KeyInsert:
			if p.list != "" {
				m.say("Marks work in folders, not in lists")
			} else if !p.places {
				if row, ok := m.currentRow(); ok && !row.parent {
					p.marks[row.item.Name] = !p.marks[row.item.Name]
				}
			}
		case key.Code == tea.KeyEnter || key.Code == tea.KeyRight:
			if p.places {
				return m, m.openPlace()
			}
			if p.isNode() {
				if row, ok := m.currentRow(); ok {
					if row.parent {
						return m, m.nodePop()
					}
					if row.item.Dir {
						return m, m.nodePush(row.item)
					}
				}
				return m, nil
			}
			if p.list != "" {
				if row, ok := m.currentRow(); ok && !row.parent {
					return m, m.locate(locateOpen, []Item{row.item})
				}
				return m, nil
			}
			if row, ok := m.currentRow(); ok && row.item.Dir {
				if row.parent {
					return m, m.parent()
				}
				return m, m.openFolder(row.item.Name)
			}
		case key.Code == tea.KeyBackspace || key.Code == tea.KeyLeft:
			switch {
			case p.places:
				p.places = false
			case p.isNode():
				return m, m.nodePop()
			case p.list != "":
				return m, m.openPlaces()
			default:
				return m, m.parent()
			}
		}
	case tea.MouseWheelMsg:
		if m.dlg.kind != noDialog || m.quitting {
			break
		}
		if msg.Button == tea.MouseWheelUp {
			m.moveCursor(-3)
		} else if msg.Button == tea.MouseWheelDown {
			m.moveCursor(3)
		}
	case tea.MouseClickMsg:
		if m.dlg.kind != noDialog || m.quitting {
			break
		}
		mouse := msg.Mouse()
		paneIndex := 0
		if m.width >= 80 {
			if mouse.X >= (m.width+1)/2 {
				paneIndex = 1
			} else {
				paneIndex = 0
			}
		}
		m.active = paneIndex
		p := &m.panes[paneIndex]
		visible := visibleFileRows(m.height - screenRowsOutsidePane)
		offset := mouse.Y - 4 // Top line, pane border, title and list header.
		if offset < 0 || offset >= visible {
			break
		}
		if p.places {
			if offset < len(m.placeChoices(*p)) {
				p.placeCursor = offset
			}
			break
		}
		start := max(0, p.cursor-visible+1)
		rowIndex := start + offset
		if rowIndex >= 0 && rowIndex < len(m.rows(*p)) {
			p.cursor = rowIndex
			if rowIndex == m.lastClickRow && paneIndex == m.lastClickPane && time.Since(m.lastClick) < 500*time.Millisecond {
				if current, ok := m.currentRow(); ok {
					switch {
					case p.isNode() && current.parent:
						return m, m.nodePop()
					case p.isNode() && current.item.Dir:
						return m, m.nodePush(current.item)
					case p.isNode():
					case p.list != "" && !current.parent:
						return m, m.locate(locateOpen, []Item{current.item})
					case current.item.Dir && !current.parent:
						return m, m.openFolder(current.item.Name)
					}
				}
			}
			m.lastClick, m.lastClickPane, m.lastClickRow = time.Now(), paneIndex, rowIndex
		}
	}
	return m, nil
}

type row struct {
	item   Item
	parent bool
}

func (m model) rows(p pane) []row {
	rows := make([]row, 0, len(p.items)+1)
	if p.places {
		return nil
	}
	if p.list != "" {
		for _, item := range p.items {
			rows = append(rows, row{item: item})
		}
		return rows
	}
	if p.isNode() {
		rows = append(rows, row{item: Item{Name: "..", Dir: true}, parent: true})
		for _, item := range p.items {
			rows = append(rows, row{item: item})
		}
		return rows
	}
	if p.local {
		if filepath.Dir(p.path) != p.path {
			rows = append(rows, row{item: Item{Name: "..", Dir: true}, parent: true})
		}
	} else if p.path != "/" {
		rows = append(rows, row{item: Item{Name: "..", Dir: true}, parent: true})
	}
	for _, item := range p.items {
		rows = append(rows, row{item: item})
	}
	return rows
}
func sortedItems(items []Item) []Item {
	items = append([]Item(nil), items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Dir != items[j].Dir {
			return items[i].Dir
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items
}
func (p pane) isNode() bool { return len(p.node) > 0 }

// nodeID is the id of the directory a node place shows, or "".
func (p pane) nodeID() string {
	if len(p.node) == 0 {
		return ""
	}
	return p.node[len(p.node)-1].id
}

// nodeChain is the stack ids from the opened folder down to and including itemID, for the copy guard.
func (p pane) nodeChain(itemID string) []string {
	chain := make([]string, 0, len(p.node)+1)
	for _, e := range p.node {
		chain = append(chain, e.id)
	}
	return append(chain, itemID)
}

// nodeTitle names a node place's folders from the opened folder down to the directory shown.
func (p pane) nodeTitle() string {
	names := make([]string, len(p.node))
	for i, e := range p.node {
		names[i] = progress.Sanitize(e.name)
	}
	return "DRIVE  Shared: " + strings.Join(names, "/")
}

func (m *model) moveCursor(delta int) {
	p := &m.panes[m.active]
	p.cursor = clamp(p.cursor+delta, len(m.rows(*p)))
}
func clamp(n, length int) int {
	if length == 0 {
		return 0
	}
	if n < 0 {
		return 0
	}
	if n >= length {
		return length - 1
	}
	return n
}

const screenRowsOutsidePane = 3 // Top line, status line and key bar.

func visibleFileRows(paneHeight int) int {
	innerHeight := paneHeight - 3 // Two borders and the pane title.
	return max(0, innerHeight-2)  // Column header and footer.
}

func (m model) pageSize() int {
	return max(1, visibleFileRows(m.height-screenRowsOutsidePane))
}

func (m model) currentRow() (row, bool) {
	p := m.panes[m.active]
	rows := m.rows(p)
	if p.cursor < 0 || p.cursor >= len(rows) {
		return row{}, false
	}
	return rows[p.cursor], true
}

// openPlaces shows Places in the active pane, loading the drive folders first when they are unknown.
func (m *model) openPlaces() tea.Cmd {
	p := &m.panes[m.active]
	p.places = true
	p.placeCursor = 0
	if len(m.spaces) == 0 {
		return func() tea.Msg { spaces, err := m.drive.Spaces(m.ctx); return spacesResult{spaces, err} }
	}
	return nil
}

func (m *model) parent() tea.Cmd {
	p := &m.panes[m.active]
	p.list, p.query = "", ""
	if p.local {
		next := filepath.Dir(p.path)
		if next == p.path {
			return nil
		}
		p.path = next
	} else {
		if p.path == "/" {
			return nil
		}
		p.path = filepath.Dir(strings.TrimSuffix(p.path, "/"))
		if p.path == "." || p.path == "" {
			p.path = "/"
		}
	}
	p.cursor = 0
	p.marks = map[string]bool{}
	return m.requestList(m.active)
}
func (m *model) openFolder(name string) tea.Cmd {
	p := &m.panes[m.active]
	p.list, p.query = "", ""
	p.path = filepath.Join(p.path, name)
	if !p.local {
		p.path = "/" + strings.TrimPrefix(pathJoin(p.path), "/")
	}
	p.cursor = 0
	p.marks = map[string]bool{}
	return m.requestList(m.active)
}
func pathJoin(p string) string {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
	return strings.Join(parts, "/")
}

// openNodePlace shows a folder the caller can reach only by its node id, and keeps the list it came from so leaving
// the folder returns there with the cursor on the item.
func (m *model) openNodePlace(index int, item Item, spaceID string) tea.Cmd {
	p := &m.panes[index]
	if spaceID == "" {
		spaceID = item.SpaceID
	}
	p.backList, p.backQuery, p.backFocus = p.list, p.query, item.Name
	p.node = []nodeEntry{{id: item.ID, name: item.Name}}
	p.nodeSpace = spaceID
	p.places = false
	p.cursor, p.marks = 0, map[string]bool{}
	p.local = false
	p.list, p.query = "", ""
	p.spaceID, p.spaceName, p.path = "", "", ""
	return m.requestList(index)
}

// nodePush enters a folder of a node place, by its node id.
func (m *model) nodePush(item Item) tea.Cmd {
	p := &m.panes[m.active]
	p.node = append(append([]nodeEntry(nil), p.node...), nodeEntry{id: item.ID, name: item.Name})
	if item.SpaceID != "" {
		p.nodeSpace = item.SpaceID
	}
	p.cursor, p.marks = 0, map[string]bool{}
	return m.requestList(m.active)
}

// nodePop goes up one folder of a node place; at the opened folder it leaves for the list the pane came from, or Places.
func (m *model) nodePop() tea.Cmd {
	p := &m.panes[m.active]
	if len(p.node) <= 1 {
		return m.leaveNode(m.active)
	}
	left := p.node[len(p.node)-1].name
	p.node = append([]nodeEntry(nil), p.node[:len(p.node)-1]...)
	p.cursor, p.marks = 0, map[string]bool{}
	cmd := m.requestList(m.active)
	p.focus = left
	return cmd
}

// leaveNode drops a node place and shows the list it came from again, with the cursor on the item, or Places when the
// place did not come from a list.
func (m *model) leaveNode(index int) tea.Cmd {
	p := &m.panes[index]
	p.node = nil
	p.nodeSpace = ""
	p.cursor, p.marks = 0, map[string]bool{}
	if p.backList == "" {
		p.backList, p.backQuery, p.backFocus = "", "", ""
		p.places, p.placeCursor = true, 0
		if len(m.spaces) == 0 {
			return func() tea.Msg { spaces, err := m.drive.Spaces(m.ctx); return spacesResult{spaces, err} }
		}
		return nil
	}
	kind, query, focus := p.backList, p.backQuery, p.backFocus
	p.backList, p.backQuery, p.backFocus = "", "", ""
	p.places = false
	p.local = false
	p.list, p.query = kind, query
	p.spaceID, p.spaceName, p.path = "", "", ""
	cmd := m.requestList(index)
	p.focus = focus
	return cmd
}

func (m *model) openPlace() tea.Cmd {
	p := &m.panes[m.active]
	choices := m.placeChoices(*p)
	if p.placeCursor < 0 || p.placeCursor >= len(choices) {
		p.places = false
		return nil
	}
	choice := choices[p.placeCursor]
	if choice.list != "" {
		return m.enterList(m.active, choice.list, "")
	}
	if !choice.local {
		return m.enterSpace(m.active, choice.space)
	}
	p.places = false
	p.cursor = 0
	p.marks = map[string]bool{}
	p.local = true
	p.node = nil
	p.nodeSpace = ""
	p.backList, p.backQuery, p.backFocus = "", "", ""
	p.list, p.query = "", ""
	p.path = choice.path
	p.spaceID = ""
	p.spaceName = ""
	return m.requestList(m.active)
}

// enterList points a pane at a drive list and loads it: cursor 0, no marks, and no folder or space.
func (m *model) enterList(index int, kind, query string) tea.Cmd {
	p := &m.panes[index]
	p.places = false
	p.cursor = 0
	p.marks = map[string]bool{}
	p.local = false
	p.node = nil
	p.nodeSpace = ""
	p.backList, p.backQuery, p.backFocus = "", "", ""
	p.list, p.query = kind, query
	p.path, p.spaceID, p.spaceName = "", "", ""
	return m.requestList(index)
}

// enterSpace points a drive pane at a space's root and loads it, the way choosing that space in Places does.
func (m *model) enterSpace(index int, space Space) tea.Cmd {
	p := &m.panes[index]
	p.places = false
	p.cursor = 0
	p.marks = map[string]bool{}
	p.local = false
	p.node = nil
	p.nodeSpace = ""
	p.backList, p.backQuery, p.backFocus = "", "", ""
	p.list, p.query = "", ""
	p.spaceID = space.ID
	p.spaceName = space.Name
	p.path = "/"
	return m.requestList(index)
}

type place struct {
	label, path string
	local       bool
	space       Space
	// list names a drive list this place opens: "shared", "recent" or "starred".
	list string
}

func (m model) placeChoices(p pane) []place {
	choices := []place{{label: "Local: home", path: m.homeDir(), local: true}}
	choices = append(choices, place{label: "Local: " + progress.Sanitize(m.startDir), path: m.startDir, local: true})
	for _, space := range m.spaces {
		choices = append(choices, place{label: "Drive: " + progress.Sanitize(space.Name), space: space})
	}
	return append(choices, place{label: "Shared with me", list: "shared"}, place{label: "Recent", list: "recent"},
		place{label: "Starred", list: "starred"})
}
func (m model) homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return m.startDir
	}
	return h
}

func (m model) View() tea.View {
	var content string
	if m.width < 40 || m.height < 10 {
		content = screenContent("make the window bigger", m.width, m.height)
	} else if m.help {
		content = screenContent(helpText(m.width, m.height), m.width, m.height)
	} else {
		paneHeight := m.height - screenRowsOutsidePane
		var panes string
		if m.width < 80 {
			panes = m.renderPane(m.active, m.width, paneHeight)
		} else {
			leftWidth := (m.width + 1) / 2
			rightWidth := m.width - leftWidth
			panes = lipgloss.JoinHorizontal(lipgloss.Top,
				m.renderPane(0, leftWidth, paneHeight),
				m.renderPane(1, rightWidth, paneHeight))
		}
		lines := []string{topLine(m.width)}
		lines = append(lines, strings.Split(panes, "\n")...)
		lines = append(lines, m.statusRow(m.width), keyBar(m.width))
		content = strings.Join(lines, "\n")
		if m.dlg.kind != noDialog {
			content = overlay(content, m.dlg.render(m.width, m.height), m.width, m.height)
		}
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m model) renderPane(index, width, height int) string {
	width = max(1, width)
	height = max(5, height)
	p := m.panes[index]
	active := index == m.active
	lines := []string{paneBorder(width, "┌", "┐", active)}
	innerWidth := max(0, width-2)
	title := m.title(p)
	if p.places {
		title = "F2  Places"
	}
	lines = append(lines, paneTitle(title, index, active, width, m.width < 80))
	visible := visibleFileRows(height)
	bodyHeight := visible + 1 // Include the column header.
	body := make([]string, 0, bodyHeight)
	if p.places {
		body = append(body, paneLine(paneHeader("Choose a location", innerWidth), width, active))
		for i, choice := range m.placeChoices(p) {
			prefix := "  "
			style := func(text string) string { return text }
			if i == p.placeCursor {
				prefix = "▸ "
				style = func(text string) string { return colorStyle(text, "#091e21", "#69efbb", false) }
			}
			body = append(body, paneLine(style(fit(truncateCells(prefix+progress.Sanitize(choice.label), innerWidth), innerWidth)), width, active))
		}
	} else {
		headerName := "  Name"
		header := headerName + strings.Repeat(" ", max(1, innerWidth-lipgloss.Width(headerName)-4)) + "Size"
		body = append(body, paneLine(paneHeader(header, innerWidth), width, active))
		rows := m.rows(p)
		start := max(0, p.cursor-visible+1)
		leftWidth := max(0, innerWidth-7)
		nameWidth := max(1, leftWidth-2)
		for i := start; i < len(rows) && i < start+visible; i++ {
			r := rows[i]
			marked := p.marks[r.item.Name] && !r.parent
			prefix := "  "
			if marked {
				prefix = "✓ "
			}
			name := progress.Sanitize(r.item.Name)
			if r.item.Dir && name != ".." {
				name += "/"
			}
			name = truncateName(name, max(1, nameWidth-lipgloss.Width(prefix)))
			size := sizeCell(r.item.Size)
			if r.item.Dir {
				size = "<DIR>"
			}
			namePadding := strings.Repeat(" ", max(0, leftWidth-lipgloss.Width(prefix)-lipgloss.Width(name)))
			plainLine := fit(prefix+name+namePadding+fmt.Sprintf("%7s", progress.Sanitize(size)), innerWidth)
			line := plainLine
			if active && i == p.cursor {
				if os.Getenv("NO_COLOR") != "" {
					line = lipgloss.NewStyle().Reverse(true).Render(line)
				} else {
					line = colorStyle(plainLine, "#ffffff", "#19465d", false)
				}
			} else {
				nameColor := ""
				if marked {
					nameColor = "#ffcd70"
				} else if r.item.Dir && name != ".." {
					nameColor = "#76caff"
				}
				if marked {
					prefix = colorStyle(prefix, "#ffcd70", "", false)
				}
				name = colorStyle(name, nameColor, "", false)
				line = fit(prefix+name+namePadding+fmt.Sprintf("%7s", progress.Sanitize(size)), innerWidth)
			}
			body = append(body, paneLine(line, width, active))
		}
	}
	for len(body) < bodyHeight {
		body = append(body, paneLine(strings.Repeat(" ", max(0, width-2)), width, active))
	}
	if len(body) > bodyHeight {
		body = body[:bodyHeight]
	}
	lines = append(lines, body...)
	lines = append(lines, paneLine(m.footerPane(p, innerWidth), width, active))
	lines = append(lines, paneBorder(width, "└", "┘", active))
	return strings.Join(lines, "\n")
}

func (m model) footerPane(p pane, width int) string {
	if p.places {
		count := truncateCells(placeCount(len(m.placeChoices(p))), width)
		return colorStyle(fit(count, width), "#97aabe", "", false)
	}
	count := itemCount(len(p.items))
	marked := 0
	for _, isMarked := range p.marks {
		if isMarked {
			marked++
		}
	}
	count = truncateCells(count, width)
	countWidth := lipgloss.Width(count)
	if marked == 0 || countWidth >= width {
		return colorStyle(fit(count, width), "#97aabe", "", false)
	}
	var total int64
	for _, item := range p.items {
		if p.marks[item.Name] && !item.Dir {
			total += item.Size
		}
	}
	markedText := fmt.Sprintf("%d marked · %s", marked, progress.FormatBytes(total))
	markedText = truncateCells(markedText, max(0, width-countWidth-3))
	gap := max(0, width-countWidth-lipgloss.Width(markedText))
	return colorStyle(count+strings.Repeat(" ", gap), "#97aabe", "", false) + colorStyle(markedText, "#ffcd70", "", false)
}

func paneBorder(width int, left, right string, active bool) string {
	line := left + strings.Repeat("─", max(0, width-2)) + right
	color := "#35455a"
	if active {
		color = "#69efbb"
	}
	return colorStyle(fit(line, width), color, "", false)
}

func paneLine(text string, width int, active bool) string {
	color := "#35455a"
	if active {
		color = "#69efbb"
	}
	border := colorStyle("│", color, "", false)
	return border + fit(text, max(0, width-2)) + border
}

func paneHeader(text string, width int) string {
	return colorStyle(fit(text, width), "#97aabe", "", false)
}

func paneTitle(title string, index int, active bool, width int, compact bool) string {
	innerWidth := max(0, width-2)
	prefix := "  "
	if active {
		prefix = "▸ "
	}
	right := ""
	if compact {
		side := "Drive"
		if index == 1 {
			side = "Local"
		}
		right = "Tab ⇄ " + side
	}
	available := max(0, innerWidth-lipgloss.Width(prefix)-lipgloss.Width(right))
	left := truncateCells(prefix+progress.Sanitize(title), available)
	gap := strings.Repeat(" ", max(0, innerWidth-lipgloss.Width(left)-lipgloss.Width(right)))
	content := left + gap + right
	foreground, background, bold := "#e5edf7", "#1b293b", false
	if active {
		foreground, background, bold = "#091e21", "#69efbb", true
	}
	return paneLine(colorStyle(fit(content, innerWidth), foreground, background, bold), width, active)
}

func topLine(width int) string {
	left := colorStyle("▰ SelfCloud", "#69efbb", "", true)
	hint := colorStyle("Tab ⇄ Switch pane", "#97aabe", "", false)
	plainLeft := lipgloss.Width("▰ SelfCloud")
	plainHint := lipgloss.Width("Tab ⇄ Switch pane")
	if plainLeft+plainHint+1 > width {
		return fit(left, width)
	}
	return left + strings.Repeat(" ", max(1, width-plainLeft-plainHint)) + hint
}

func statusLine(message string, width int) string {
	return colorStyle(fit(message, width), "#e5edf7", "#142338", false)
}

func colorStyle(text, foreground, background string, bold bool) string {
	if os.Getenv("NO_COLOR") != "" {
		return text
	}
	style := lipgloss.NewStyle()
	if foreground != "" {
		style = style.Foreground(lipgloss.Color(foreground))
	}
	if background != "" {
		style = style.Background(lipgloss.Color(background))
	}
	if bold {
		style = style.Bold(true)
	}
	return style.Render(text)
}

// barSlot is one of the ten function keys on the bottom line. A key not built yet is drawn greyed and only says so.
type barSlot struct {
	number, label string
	unavailable   bool
}

var barSlots = [10]barSlot{{"1", "Help", false}, {"2", "Places", false}, {"3", "View", true}, {"4", "Edit", true},
	{"5", "Copy", false}, {"6", "Move", false}, {"7", "Mkdir", false}, {"8", "Delete", false}, {"9", "Menu", true},
	{"10", "Quit", false}}

// helpEntry is one key the help lists and what it does.
type helpEntry struct {
	key, what string
}

// plain is the entry as the help used to spell it, key and what separated by one space.
func (e helpEntry) plain() string {
	return e.key + " " + e.what
}

// helpEntries are the keys the help lists, the ones off the function-key bar among them.
var helpEntries = []helpEntry{
	{"↑ ↓ PgUp PgDn Home End", "move"},
	{"/", "search"},
	{"Enter / →", "open"},
	{"Backspace / ←", "parent"},
	{"Space / Insert", "mark"},
	{"Mouse", "click / wheel"},
	{"F2 / g", "Places"},
	{"F5 / c", "upload or download"},
	{"Tab", "switch pane"},
	{"F6 / m", "move a drive item"},
	{"x", "stop the running copy"},
	{"Ctrl-R", "reload"},
	{"F7 / n", "new folder"},
	{"F10 / q / Ctrl-C", "quit"},
	{"Shift-F6 / r", "rename (drive)"},
	{"F8 / Delete / d", "Trash (drive)"},
}

// helpText flows the help entries, each kept whole, into lines of at most width cells, and ends with the way back. At
// 40 by 10 they take nine lines with one space between entries, so the blank line before the way back goes when the
// screen has no room for it; at wider screens the entries keep their three-space gaps. The flow is on the plain text,
// so widths do not change; each entry's key is then coloured as the function-key bar does.
func helpText(width, height int) string {
	sep := "   "
	lines := flowHelp(width, sep)
	if len(lines)+1 > height {
		sep = " "
		lines = flowHelp(width, sep)
	}
	colored := make([]string, len(lines))
	for i, line := range lines {
		colored[i] = colorHelpLine(line, sep)
	}
	if len(lines)+2 <= height {
		colored = append(colored, "")
	}
	return strings.Join(append(colored, "Press Esc, F1 or ? to return."), "\n")
}

// flowHelp packs the plain help entries into lines of at most width cells, separated by sep.
func flowHelp(width int, sep string) []string {
	var lines []string
	line := ""
	for _, entry := range helpEntries {
		text := entry.plain()
		switch {
		case line == "":
			line = text
		case lipgloss.Width(line+sep+text) <= width:
			line += sep + text
		default:
			lines = append(lines, line)
			line = text
		}
	}
	return append(lines, line)
}

// colorHelpLine colours each entry's key part of a flowed plain help line, leaving the what parts and the separators
// plain. The line is a run of consecutive entries joined by sep, so they are matched back in order.
func colorHelpLine(line, sep string) string {
	var out strings.Builder
	end := 0
	matched := false
	for _, entry := range helpEntries {
		start := end
		if matched {
			if !strings.HasPrefix(line[end:], sep) {
				break
			}
			start = end + len(sep)
		}
		text := entry.plain()
		if start > len(line) || !strings.HasPrefix(line[start:], text) {
			if !matched {
				continue
			}
			break
		}
		matched = true
		if start > 0 {
			out.WriteString(sep)
		}
		out.WriteString(colorStyle(entry.key, "#76caff", "", true))
		out.WriteString(text[len(entry.key):])
		end = start + len(text)
	}
	// Colour is decoration: a line that is not exactly a run of help entries is left as it came.
	if !matched || end != len(line) {
		return line
	}
	return out.String()
}

// barKeys are the function keys of the ten slots, in order.
var barKeys = [10]rune{tea.KeyF1, tea.KeyF2, tea.KeyF3, tea.KeyF4, tea.KeyF5, tea.KeyF6, tea.KeyF7, tea.KeyF8, tea.KeyF9,
	tea.KeyF10}

// unbuiltLabel is the label of a function key whose slot is not built yet, or "".
func unbuiltLabel(code rune) string {
	for i, k := range barKeys {
		if code == k && barSlots[i].unavailable {
			return barSlots[i].label
		}
	}
	return ""
}

// keyBar is the bottom line, drawn the Midnight Commander way: ten slots of width/10 cells, the last taking the rest,
// each a number in the text colour and then its label on the label background, cut to the slot with no ellipsis. A
// label not built yet is greyed. Without colour a label is reversed, and one not built yet is not.
func keyBar(width int) string {
	slot := width / len(barSlots)
	var out strings.Builder
	for i, s := range barSlots {
		cells := slot
		if i == len(barSlots)-1 {
			cells = width - slot*(len(barSlots)-1)
		}
		number := cutCells(s.number, cells)
		rest := cells - lipgloss.Width(number)
		label := cutCells(s.label, rest)
		label += strings.Repeat(" ", rest-lipgloss.Width(label))
		out.WriteString(colorStyle(number, "#e5edf7", "", false))
		switch {
		case label == "":
		case os.Getenv("NO_COLOR") != "" && s.unavailable:
			out.WriteString(label)
		case os.Getenv("NO_COLOR") != "":
			out.WriteString(lipgloss.NewStyle().Reverse(true).Render(label))
		case s.unavailable:
			out.WriteString(colorStyle(label, "#97aabe", "#1b293b", false))
		default:
			out.WriteString(colorStyle(label, "#091e21", "#76caff", false))
		}
	}
	return out.String()
}

func screenContent(content string, width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	rows := strings.Split(content, "\n")
	if len(rows) > height {
		rows = rows[:height]
	}
	for i := range rows {
		rows[i] = fit(rows[i], width)
	}
	for len(rows) < height {
		rows = append(rows, strings.Repeat(" ", width))
	}
	return strings.Join(rows, "\n")
}

func (m model) title(p pane) string {
	if p.local {
		return "LOCAL  " + displayPath(p.path, m.homeDir())
	}
	if p.isNode() {
		return p.nodeTitle()
	}
	switch p.list {
	case "shared":
		return "DRIVE  Shared with me"
	case "recent":
		return "DRIVE  Recent"
	case "starred":
		return "DRIVE  Starred"
	case "search":
		return "DRIVE  Search: " + progress.Sanitize(p.query)
	}
	name := progress.Sanitize(p.spaceName)
	if name == "" {
		name = "My files"
	}
	path := name + strings.TrimSuffix(p.path, "/")
	if p.path == "/" {
		path = name
	}
	return "DRIVE  " + progress.Sanitize(path)
}
func displayPath(p, home string) string {
	p = progress.Sanitize(p)
	home = progress.Sanitize(home)
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
func (m model) footer() string {
	p := m.panes[m.active]
	count := len(p.items)
	marks := 0
	for _, v := range p.marks {
		if v {
			marks++
		}
	}
	if marks > 0 {
		return fmt.Sprintf("%s, %d marked", itemCount(count), marks)
	}
	return itemCount(count)
}
func itemCount(count int) string {
	unit := "items"
	if count == 1 {
		unit = "item"
	}
	return fmt.Sprintf("%d %s", count, unit)
}
func placeCount(count int) string {
	unit := "places"
	if count == 1 {
		unit = "place"
	}
	return fmt.Sprintf("%d %s", count, unit)
}
func safeError(err error) string {
	if err == nil {
		return ""
	}
	return progress.Sanitize(err.Error())
}

// accessLost reports whether a listing failed because the caller may no longer see the place: not found, or refused.
func accessLost(err error) bool {
	code, _, _ := exitcode.Of(err)
	return code == exitcode.NotFound || code == exitcode.Refused
}
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = truncateCells(s, width)
	return s + strings.Repeat(" ", max(0, width-lipgloss.Width(s)))
}

// sizeCell writes a size short enough for the 7-cell size column of the pane rows, where a longer one is cut.
func sizeCell(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", max(0, n))
	}
	units := []string{"KB", "MB", "GB", "TB", "PB", "EB"}
	v := float64(n) / 1024
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if r := math.Round(v*10) / 10; r < 10 {
		return fmt.Sprintf("%.1f %s", r, units[i])
	}
	w := int64(math.Round(v))
	if w == 1024 && i < len(units)-1 {
		return "1.0 " + units[i+1]
	}
	return fmt.Sprintf("%d %s", w, units[i])
}

func truncateName(s string, width int) string {
	if lipgloss.Width(s) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	ext := ""
	if n := strings.LastIndexByte(s, '.'); n > 0 && n < len(s)-1 {
		ext = s[n:]
	}
	if lipgloss.Width(ext) >= width {
		return truncateCells(s, width)
	}
	// truncateCells ends the cut base with the one ellipsis.
	return truncateCells(strings.TrimSuffix(s, ext), width-lipgloss.Width(ext)) + ext
}

// cutCells keeps the start of s that fits in width cells, with no ellipsis.
func cutCells(s string, width int) string {
	cells := 0
	for i, r := range s {
		w := lipgloss.Width(string(r))
		if cells+w > width {
			return s[:i]
		}
		cells += w
	}
	return s
}

func truncateCells(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	var b strings.Builder
	cells := 0
	for _, r := range s {
		w := lipgloss.Width(string(r))
		if cells+w > width-1 {
			return b.String() + "…"
		}
		b.WriteRune(r)
		cells += w
	}
	return b.String()
}

func Run(args []string, stdout, stderr io.Writer) int {
	fs := conn.NewFlagSet("tui")
	var g conn.Global
	g.Register(fs)
	pos, err := conn.Parse(fs, args, stdout)
	if err != nil {
		if err == flag.ErrHelp {
			return exitcode.OK
		}
		fmt.Fprintln(stderr, progress.Sanitize(err.Error()))
		return exitcode.Usage
	}
	if len(pos) > 1 {
		fmt.Fprintln(stderr, "selfcloud tui takes at most one start directory")
		return exitcode.Usage
	}
	if !terminalReader(os.Stdin) || !terminalWriter(stdout) {
		fmt.Fprintln(stderr, "selfcloud tui needs a terminal")
		return exitcode.Usage
	}
	start := ""
	if len(pos) == 1 {
		start = pos[0]
	}
	start = cleanLocalStart(start)
	c, err := files.Dial(g, stderr)
	if err != nil {
		fmt.Fprintln(stderr, progress.Sanitize(err.Error()))
		return 1
	}
	m := newModel(drive{conn: c}, local{}, start, 80, 24)
	defer m.cancel()
	if err := runProgram(m); err != nil {
		fmt.Fprintln(stderr, progress.Sanitize(err.Error()))
		return 1
	}
	return exitcode.OK
}

// runProgram runs the TUI program until it quits; Run passes no options, and the end-to-end test passes its input,
// output, context and window size.
func runProgram(m model, opts ...tea.ProgramOption) error {
	program := tea.NewProgram(m, opts...)
	_, err := program.Run()
	return err
}
func terminalReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
func terminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
