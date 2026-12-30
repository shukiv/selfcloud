// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/compat"
	"github.com/charmbracelet/colorprofile"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/id"
)

type listCall struct{ id, dir string }

// moveCall is one drive-to-drive Move: the node, its destination folder and path, and the conflict policy.
type moveCall struct{ id, spaceID, dir, on string }

type trashCall struct{ id, etag string }

type fakeDrive struct {
	home   string
	spaces []Space
	lists  map[string][]Item
	err    error
	t      *testing.T

	mu        sync.Mutex
	copies    []Transfer
	result    Progress
	copyErr   error
	listCalls []listCall
	// The organise calls, as "space:dir:name", "id:name" and ids, and the errors they return.
	mkdirs, renames, trashed []string
	trashCalls               []trashCall
	mkdirErr, renameErr      error
	trashErr                 map[string]error
	// The moves, their errors by node id, and the fetches a move job makes.
	moves     []moveCall
	moveErrs  map[string]error
	fetches   []Transfer
	fetchRes  Progress
	fetchErr  error
	liveFetch func(context.Context, Transfer, func(Progress)) (Progress, error)
	// fetchVerified overrides the node id Fetch reports; empty reports the transfer's id.
	fetchVerified string
	fetchOpen     chan struct{}
	fetchGate     chan struct{}
	// The drive lists by kind (and a search by kind and query), what they return beyond the items, and the most a
	// caller asked for. A locates entry answers Locate for a node id.
	listed     map[string][]Item
	listedMore map[string]bool
	listErr    error
	listSizes  []int
	locates    map[string]fakeLocate
	// The node places: a directory node's children by id, the ids listed, the folders made in one, and their errors.
	nodes      map[string][]Item
	nodeErr    error
	nodeLists  []string
	nodeMkdirs []string
	mkdirInErr error
}

// fakeLocate is what a fake drive says about a node's folder.
type fakeLocate struct {
	spaceID, parentPath string
	reachable           bool
	err                 error
}

func (f *fakeDrive) ListItems(_ context.Context, kind, query string, max int) ([]Item, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := kind + ":" + query
	f.listSizes = append(f.listSizes, max)
	if f.listErr != nil {
		return nil, false, f.listErr
	}
	items := f.listed[key]
	more := f.listedMore[key] || len(items) > max
	if len(items) > max {
		items = items[:max]
	}
	return items, more, nil
}

func (f *fakeDrive) Locate(_ context.Context, id string) (string, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ans := f.locates[id]
	return ans.spaceID, ans.parentPath, ans.reachable, ans.err
}

func (f *fakeDrive) Mkdir(_ context.Context, spaceID, dir, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkdirs = append(f.mkdirs, spaceID+":"+dir+":"+name)
	return f.mkdirErr
}

func (f *fakeDrive) Rename(_ context.Context, id, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renames = append(f.renames, id+":"+name)
	return f.renameErr
}

func (f *fakeDrive) Trash(_ context.Context, id, etag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trashCalls = append(f.trashCalls, trashCall{id, etag})
	if err := f.trashErr[id]; err != nil {
		return err
	}
	f.trashed = append(f.trashed, id)
	return nil
}

func (f *fakeDrive) Move(_ context.Context, id, spaceID, dir string, on files.Conflict) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, moveCall{id: id, spaceID: spaceID, dir: dir, on: string(on)})
	return f.moveErrs[id]
}

func (f *fakeDrive) Fetch(ctx context.Context, t Transfer, report func(Progress)) (Progress, error) {
	f.mu.Lock()
	f.fetches = append(f.fetches, t)
	open, gate := f.fetchOpen, f.fetchGate
	f.mu.Unlock()
	if f.liveFetch != nil {
		return f.liveFetch(ctx, t, report)
	}
	if open != nil {
		close(open)
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return f.fetchRes, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return f.fetchRes, err
	}
	report(Progress{Done: 1, Total: 2})
	res := f.fetchRes
	if f.fetchVerified == "" {
		res.VerifiedID = t.ID
	} else {
		res.VerifiedID = f.fetchVerified
	}
	return res, f.fetchErr
}

// calls is every organise call the drive got.
func (f *fakeDrive) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	out = append(out, f.mkdirs...)
	out = append(out, f.renames...)
	for _, call := range f.trashCalls {
		out = append(out, call.id)
	}
	return out
}

func (f *fakeDrive) Copy(_ context.Context, t Transfer, report func(Progress)) (Progress, error) {
	f.mu.Lock()
	f.copies = append(f.copies, t)
	f.mu.Unlock()
	report(Progress{Done: 1, Total: 2})
	return f.result, f.copyErr
}

func (f *fakeDrive) Home(context.Context) (string, error)    { return f.home, nil }
func (f *fakeDrive) Spaces(context.Context) ([]Space, error) { return f.spaces, nil }
func (f *fakeDrive) List(_ context.Context, id, dir string) ([]Item, error) {
	f.mu.Lock()
	f.listCalls = append(f.listCalls, listCall{id: id, dir: dir})
	if f.t != nil && id == "" {
		f.t.Errorf("List was called with an empty folder id and dir %q", dir)
	}
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.lists[id+":"+dir], nil
}

func (f *fakeDrive) ListNode(_ context.Context, id string) ([]Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodeLists = append(f.nodeLists, id)
	if f.nodeErr != nil {
		return nil, f.nodeErr
	}
	return f.nodes[id], nil
}

func (f *fakeDrive) MkdirIn(_ context.Context, folderID, parentID, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodeMkdirs = append(f.nodeMkdirs, folderID+":"+parentID+":"+name)
	return f.mkdirInErr
}

// pathCalls is every call the fake got that names a drive folder or path rather than a node id, for the node-place
// tests that must make none of them.
func (f *fakeDrive) pathCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.listCalls {
		out = append(out, "List "+c.id+":"+c.dir)
	}
	for _, m := range f.mkdirs {
		out = append(out, "Mkdir "+m)
	}
	for _, m := range f.moves {
		out = append(out, "Move "+m.id+":"+m.spaceID+":"+m.dir)
	}
	for _, t := range f.copies {
		if t.SpaceID != "" || t.Remote != "" {
			out = append(out, "Copy "+t.ID+":"+t.SpaceID+":"+t.Remote)
		}
	}
	for _, t := range f.fetches {
		if t.SpaceID != "" || t.Remote != "" {
			out = append(out, "Fetch "+t.ID+":"+t.SpaceID+":"+t.Remote)
		}
	}
	return out
}

// drain runs a command, feeds the messages it produces, and the commands those messages start, back into the model,
// and repeats until no command is left; it fails when the commands have not settled after maxDrainSteps rounds.
func drain(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	const maxDrainSteps = 20
	for step := 0; cmd != nil; step++ {
		if step == maxDrainSteps {
			t.Fatalf("the commands did not settle after %d rounds", maxDrainSteps)
		}
		var next []tea.Cmd
		for _, msg := range runCmds(cmd) {
			updated, after := m.Update(msg)
			m = updated.(model)
			if after != nil {
				next = append(next, after)
			}
		}
		cmd = tea.Batch(next...)
	}
	return m
}

// runCmd feeds every message a command (and any commands it batches) produces back into the model.
func runCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	pending := []tea.Cmd{cmd}
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if next == nil {
			continue
		}
		msg := next()
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			pending = append(pending, batch...)
			continue
		}
		updated, nextCmd := m.Update(msg)
		m = updated.(model)
		if nextCmd != nil {
			pending = append(pending, nextCmd)
		}
	}
	return m
}

type fakeLocal struct {
	items  []Item
	err    error
	exists map[string]bool
	// made records the Mkdir calls; fakeLocal is used by value, so it is a pointer.
	made     *[]string
	mkdirErr error
}

func (f fakeLocal) Exists(p string) (bool, error) { return f.exists[p], nil }

func (f fakeLocal) Mkdir(p string) error {
	if f.made != nil {
		*f.made = append(*f.made, p)
	}
	return f.mkdirErr
}

var updateGolden = flag.Bool("update", false, "update golden views")

func (f fakeLocal) List(string) ([]Item, error) { return f.items, f.err }

func testModel() model {
	d := &fakeDrive{home: "drive", spaces: []Space{{ID: "drive", Name: "My files"}, {ID: "team", Name: "Team"}}, lists: map[string][]Item{"drive:/": {{Name: "zeta.txt"}, {Name: "folder", Dir: true}, {Name: "Alpha", Dir: true}}}}
	m := newModel(d, fakeLocal{items: []Item{{Name: "local.txt"}}}, "/tmp/start", 100, 30)
	m.home = "drive"
	m.spaces = d.spaces
	m.panes[1].spaceID = "drive"
	m.panes[1].spaceName = "My files"
	m.panes[0].items = sortedItems([]Item{{Name: "local.txt"}})
	m.panes[0].loaded = true
	m.panes[1].items = sortedItems(d.lists["drive:/"])
	m.panes[1].loaded = true
	return m
}
func press(m model, key tea.Key) model {
	next, _ := m.Update(tea.KeyPressMsg(key))
	return next.(model)
}

func TestBrowsingPlacesSortAndKeys(t *testing.T) {
	m := testModel()
	if got := m.rows(m.panes[1]); len(got) != 3 || got[0].item.Name != "Alpha" || got[1].item.Name != "folder" || got[2].item.Name != "zeta.txt" {
		t.Fatalf("sorted rows = %#v", got)
	}
	m = press(m, tea.Key{Code: tea.KeyTab})
	if m.active != 1 {
		t.Fatal("Tab did not switch to the drive pane")
	}
	m.panes[1].cursor = 0
	m = press(m, tea.Key{Code: tea.KeyEnter})
	if m.panes[1].path != "/Alpha" {
		t.Fatalf("Enter path=%q", m.panes[1].path)
	}
	m = press(m, tea.Key{Code: tea.KeyBackspace})
	if m.panes[1].path != "/" {
		t.Fatalf("Backspace path=%q", m.panes[1].path)
	}
	if m.active != 1 {
		t.Fatal("Tab did not change pane")
	}
	m = press(m, tea.Key{Code: tea.KeyF2})
	if !m.panes[1].places {
		t.Fatal("F2 did not open Places")
	}
	choices := m.placeChoices(m.panes[1])
	if len(choices) != 7 {
		t.Fatalf("places = %#v", choices)
	}
	for i, choice := range choices {
		if choice.space.ID == "team" {
			m.panes[1].placeCursor = i
		}
	}
	m = press(m, tea.Key{Code: tea.KeyEnter})
	if m.panes[1].spaceID != "team" || m.panes[1].path != "/" {
		t.Fatalf("place selection = %#v", m.panes[1])
	}
	m.panes[1].cursor = 0
	m = press(m, tea.Key{Code: tea.KeySpace})
	if !m.panes[1].marks["Alpha"] {
		t.Fatal("Space did not mark row")
	}
}

func scrollingModel() model {
	m := testModel()
	m.active = 1
	items := make([]Item, 60)
	for i := range items {
		items[i].Name = fmt.Sprintf("file-%02d.txt", i)
	}
	m.panes[1].items = items
	return m
}

func TestCursorStaysVisibleWhileScrolling(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	for _, color := range []struct {
		name, noColor string
	}{{"color", ""}, {"no_color", "1"}} {
		for _, size := range []struct {
			width, height, rows int
		}{{100, 30, 22}, {60, 20, 12}, {40, 8, 0}} {
			t.Run(fmt.Sprintf("%s/%dx%d", color.name, size.width, size.height), func(t *testing.T) {
				t.Setenv("NO_COLOR", color.noColor)
				m := scrollingModel()
				defer m.cancel()
				m.width, m.height = size.width, size.height
				items := m.panes[m.active].items
				move := func(key rune, want int) {
					t.Helper()
					m = press(m, tea.Key{Code: key})
					if got := m.panes[m.active].cursor; got != want {
						t.Fatalf("cursor = %d, want %d", got, want)
					}
					view := m.View().Content
					if size.rows == 0 {
						if !strings.Contains(view, "make the window bigger") {
							t.Fatalf("missing resize message at cursor %d", want)
						}
					} else if !strings.Contains(view, items[want].Name) {
						t.Fatalf("cursor %d missing %q from view:\n%s", want, items[want].Name, view)
					}
				}
				for i := 1; i < len(items); i++ {
					move(tea.KeyDown, i)
				}
				move(tea.KeyHome, 0)
				move(tea.KeyPgDown, max(1, size.rows))
				move(tea.KeyEnd, len(items)-1)
			})
		}
	}
}

func TestMouseSelectsScrolledFileRow(t *testing.T) {
	m := scrollingModel()
	defer m.cancel()
	m = press(m, tea.Key{Code: tea.KeyEnd})
	for _, tc := range []struct{ y, want int }{
		{3, 59},  // Header
		{26, 59}, // Footer
		{4, 38},  // First of the last 22 files
	} {
		next, _ := m.Update(tea.MouseClickMsg{X: 55, Y: tc.y, Button: tea.MouseLeft})
		m = next.(model)
		if got := m.panes[1].cursor; got != tc.want {
			t.Fatalf("click at y=%d selected %d, want %d", tc.y, got, tc.want)
		}
	}
}

func TestMouseSelectsOnlyVisiblePlaces(t *testing.T) {
	m := testModel()
	defer m.cancel()
	m = press(m, tea.Key{Code: tea.KeyF2})
	m = press(m, tea.Key{Code: tea.KeyDown})
	click := func(y, want int) {
		t.Helper()
		next, _ := m.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
		m = next.(model)
		if got := m.panes[0].placeCursor; got != want {
			t.Fatalf("click at y=%d selected place %d, want %d", y, got, want)
		}
	}
	click(4, 0)  // First place
	click(10, 6) // Last place
	click(5, 1)  // Middle place so clamping to either end is detectable
	click(3, 1)  // Header
	click(11, 1) // Blank row below the last place
	click(26, 1) // Footer

	m.height = 10
	click(6, 1) // Footer when only two places fit
}

func TestResizeAndStaleResultAndError(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	m := testModel()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = next.(model)
	if !strings.Contains(m.View().Content, "LOCAL") || strings.Contains(m.View().Content, "DRIVE") {
		t.Fatalf("60x20 view not a single pane:\n%s", m.View().Content)
	}
	next, _ = m.Update(tea.WindowSizeMsg{Width: 30, Height: 8})
	m = next.(model)
	if !strings.HasPrefix(m.View().Content, "make the window bigger") {
		t.Fatalf("small view=%q", m.View().Content)
	}
	m = testModel()
	m.panes[1].serial = 2
	m.panes[1].path = "/other"
	next, _ = m.Update(listResult{pane: 1, serial: 1, items: []Item{{Name: "stale"}}})
	m = next.(model)
	if strings.Contains(m.View().Content, "stale") {
		t.Fatal("stale result rendered")
	}
	next, _ = m.Update(listResult{pane: 1, serial: 2, err: errors.New("bad listing")})
	m = next.(model)
	if !strings.Contains(m.View().Content, "bad listing") {
		t.Fatal("list error not shown")
	}
}

func TestStartWithoutHomeOpensPlaces(t *testing.T) {
	m := testModel()
	m.drive = &fakeDrive{spaces: []Space{{ID: "team", Name: "Team"}}}
	next, _ := m.Update(homeResult{})
	m = next.(model)
	if !m.panes[1].places {
		t.Fatal("drive pane did not open Places when there is no Home")
	}
	next, _ = m.Update(spacesResult{spaces: []Space{{ID: "team", Name: "Team"}}})
	m = next.(model)
	if got := m.placeChoices(m.panes[1]); len(got) != 6 || got[2].space.ID != "team" {
		t.Fatalf("Places = %#v", got)
	}
}

func TestHomeResultListsTheHomeFolderAtStartup(t *testing.T) {
	home := id.Derive("fld", "tui-home")
	items := []Item{{Name: "notes.txt"}, {Name: "Photos", Dir: true}}
	d := &fakeDrive{t: t, home: home, spaces: []Space{{ID: home, Name: "My files"}},
		lists: map[string][]Item{home + ":/": items}}
	m := newModel(d, fakeLocal{}, "/tmp/start", 100, 30)
	defer m.cancel()
	m = runCmd(t, m, m.Init())
	if len(d.listCalls) == 0 {
		t.Fatal("the drive pane never listed anything")
	}
	if first := d.listCalls[0]; first.id != home || first.dir != "/" {
		t.Fatalf("first List call = %+v, want id %q and dir %q", first, home, "/")
	}
	for _, call := range d.listCalls {
		if call.id == "" {
			t.Fatalf("a List call had an empty folder id: %+v", call)
		}
	}
	if got := m.panes[1].items; len(got) != len(items) || got[0].Name != "Photos" {
		t.Fatalf("drive pane items = %#v, want %#v", got, items)
	}
	if got := m.panes[1].spaceName; got != "My files" {
		t.Fatalf("space name = %q, want My files", got)
	}
	if title := m.title(m.panes[1]); !strings.Contains(title, "My files") {
		t.Fatalf("drive pane title = %q, want it to name My files", title)
	}
	if m.message != "" {
		t.Fatalf("startup message = %q, want none", m.message)
	}
}

func TestHomeErrorOpensPlaces(t *testing.T) {
	m := testModel()
	next, _ := m.Update(homeResult{err: errors.New("cannot find your files")})
	m = next.(model)
	if !m.panes[1].places {
		t.Fatal("drive pane did not open Places when Home failed")
	}
	if m.message != "cannot find your files" {
		t.Fatalf("message = %q, want the Home error", m.message)
	}
}

func TestFooterCountsPlacesWhilePlacesOpen(t *testing.T) {
	m := testModel()
	m.active = 1
	m = press(m, tea.Key{Code: tea.KeyF2})
	footer := stripANSI(m.footerPane(m.panes[1], 40))
	if !strings.Contains(footer, "7 places") {
		t.Fatalf("Places footer = %q, want 7 places", footer)
	}
	m = press(m, tea.Key{Code: tea.KeyBackspace})
	footer = stripANSI(m.footerPane(m.panes[1], 40))
	if !strings.Contains(footer, "3 items") {
		t.Fatalf("closed Places footer = %q, want 3 items", footer)
	}
	for _, tc := range []struct {
		count int
		want  string
	}{{1, "1 place"}, {7, "7 places"}} {
		if got := placeCount(tc.count); got != tc.want {
			t.Errorf("placeCount(%d) = %q, want %q", tc.count, got, tc.want)
		}
	}
}

func TestHostileNamesAreSanitized(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	m := testModel()
	hostile := "bad\x1b[31m\u202e\x9b.txt"
	m.panes[1].items = []Item{{Name: hostile}}
	m.panes[0].items = []Item{{Name: hostile}}
	m.panes[0].cursor = -1
	m.panes[1].cursor = -1
	view := stripANSI(m.View().Content)
	if strings.ContainsRune(view, '\x1b') || strings.ContainsRune(view, '\u009b') || strings.ContainsRune(view, '\u202e') {
		t.Fatalf("hostile text reached view: %q", view)
	}
}

func TestRunRequiresTerminal(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run(nil, &out, &errOut); code != 2 || errOut.String() != "selfcloud tui needs a terminal\n" {
		t.Fatalf("Run = %d, %q", code, errOut.String())
	}
	var help bytes.Buffer
	if code := Run([]string{"-h"}, &help, &errOut); code != 0 || !strings.Contains(help.String(), "usage: selfcloud tui") {
		t.Fatalf("help = %d %q", code, help.String())
	}
}

func TestGoldenViews(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name          string
		width, height int
		help          bool
	}{{"100x30", 100, 30, false}, {"60x20", 60, 20, false}, {"help-100x30", 100, 30, true},
		{"help-60x20", 60, 20, true}, {"help-40x10", 40, 10, true}} {
		t.Run(tc.name, func(t *testing.T) {
			m := goldenModel()
			m.width = tc.width
			m.height = tc.height
			if tc.help {
				m = press(m, tea.Key{Code: tea.KeyF1})
			}
			got := trimTrailingSpaces(stripANSI(m.View().Content)) + "\n"
			path := filepath.Join("testdata", tc.name+".golden")
			if *updateGolden {
				if err := os.MkdirAll("testdata", 0755); err != nil {
					t.Fatal(err)
				}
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
		})
	}
}

func TestHelpColoursKeysAtTheSmallestScreen(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	m := goldenModel()
	m.width, m.height = 40, 10
	m = press(m, tea.Key{Code: tea.KeyF1})
	view := m.View().Content
	idx := strings.Index(view, "F5 / c")
	if idx < 0 {
		t.Fatalf("the 40x10 help lacks the F5 key:\n%s", view)
	}
	before := view[:idx]
	if esc := strings.LastIndex(before, "\x1b["); esc < 0 || !strings.HasSuffix(before, "m") {
		t.Errorf("no escape sequence right before F5 / c:\n%q", before)
	}
	if !strings.Contains(view[idx:], " upload or download") {
		t.Errorf("the F5 what is not plain after its key:\n%q", view[idx:])
	}

	t.Setenv("NO_COLOR", "1")
	m = goldenModel()
	m.width, m.height = 40, 10
	m = press(m, tea.Key{Code: tea.KeyF1})
	if plain := m.View().Content; strings.ContainsRune(plain, '\x1b') {
		t.Errorf("NO_COLOR help contains an escape byte:\n%q", plain)
	}
}

func TestHelpColouredViewFitsTheScreen(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	for _, size := range []struct{ width, height int }{{40, 10}, {60, 20}, {100, 30}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			m := goldenModel()
			m.width, m.height = size.width, size.height
			m = press(m, tea.Key{Code: tea.KeyF1})
			lines := strings.Split(m.View().Content, "\n")
			if len(lines) > size.height {
				t.Fatalf("view has %d lines, want <= %d", len(lines), size.height)
			}
			for i, line := range lines {
				if got := lipgloss.Width(line); got > size.width {
					t.Errorf("line %d width = %d, want <= %d: %q", i+1, got, size.width, line)
				}
			}
		})
	}
}

func TestColorHelpLineLeavesUnrecognisedTextPlain(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })

	for _, line := range []string{"not an entry", helpEntries[0].plain() + " and then junk",
		helpEntries[0].plain() + "|" + helpEntries[1].plain()} {
		if got := colorHelpLine(line, " "); got != line {
			t.Errorf("unrecognised line = %q, want unchanged %q", got, line)
		}
	}
	for _, flowed := range []struct {
		width int
		sep   string
	}{{40, " "}, {60, "   "}, {100, "   "}} {
		for _, line := range flowHelp(flowed.width, flowed.sep) {
			if got := stripANSI(colorHelpLine(line, flowed.sep)); got != line {
				t.Errorf("colour changed the plain line: got %q, want %q", got, line)
			}
		}
	}
}

func trimTrailingSpaces(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}

func goldenModel() model {
	m := testModel()
	m.startDir = "/home/user/Documents"
	m.panes[0].path = m.startDir
	m.panes[0].items = sortedItems([]Item{
		{Name: "invoices", Dir: true},
		{Name: "report.pdf", Size: 2_100_000},
		{Name: "video.mp4", Size: 1_400_000_000},
		{Name: "notes.txt", Size: 4096},
	})
	m.panes[0].marks = map[string]bool{"report.pdf": true, "video.mp4": true}
	m.panes[0].cursor = 2
	m.panes[1].path = "/Work"
	m.panes[1].spaceName = "My files"
	return m
}

func TestColoredRenderUsesOwnerPaletteAndFitsWidth(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	m := goldenModel()
	m.width, m.height = 100, 30
	view := m.View().Content
	for _, sequence := range []string{
		"48;2;105;239;187", // focused mint title bar
		"38;2;118;202;255", // folder blue
		"38;2;255;205;112", // marked row gold
		"48;2;25;70;93",    // cursor background
	} {
		if !strings.Contains(view, sequence) {
			t.Errorf("colored view does not contain %q", sequence)
		}
	}
	for i, line := range strings.Split(view, "\n") {
		if got := lipgloss.Width(stripANSI(line)); got > 100 {
			t.Errorf("line %d width = %d, want <= 100", i+1, got)
		}
	}
}

func TestColoredCursorBackgroundCoversFolderAndMarkedRows(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	for _, tc := range []struct {
		name       string
		cursor     int
		rowContent string
	}{{"folder", 1, "invoices/"}, {"marked", 3, "✓ report.pdf"}} {
		t.Run(tc.name, func(t *testing.T) {
			m := goldenModel()
			m.width, m.height = 100, 30
			m.panes[0].cursor = tc.cursor
			var selected string
			for _, line := range strings.Split(m.View().Content, "\n") {
				if strings.Contains(stripANSI(line), tc.rowContent) {
					selected = line
					break
				}
			}
			if selected == "" {
				t.Fatalf("rendered view does not contain row %q", tc.rowContent)
			}
			assertBackgroundCoversInnerRow(t, selected, 48)
		})
	}
}

func assertBackgroundCoversInnerRow(t *testing.T, line string, width int) {
	t.Helper()
	background := "48;2;25;70;93"
	start := strings.Index(line, background)
	if start < 0 {
		t.Fatalf("selected row has no #19465d background: %q", line)
	}
	end := strings.Index(line[start:], "m")
	if end < 0 {
		t.Fatalf("selected row background sequence is incomplete: %q", line)
	}
	content := line[start+end+1:]
	reset := strings.Index(content, "\x1b[m")
	if reset < 0 {
		t.Fatalf("selected row background has no reset: %q", line)
	}
	active := content[:reset]
	if strings.Contains(active, "\x1b[") {
		t.Fatalf("selected row background resets or changes before its final cell: %q", line)
	}
	if got := lipgloss.Width(active); got != width {
		t.Fatalf("selected row background covers %d cells, want %d: %q", got, width, line)
	}
}

func TestRenderedLinesMatchTerminalWidth(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	for _, color := range []struct {
		name    string
		noColor string
	}{{"color", ""}, {"no_color", "1"}} {
		t.Run(color.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", color.noColor)
			for _, size := range []struct {
				width, height int
			}{{100, 30}, {60, 20}} {
				t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
					m := goldenModel()
					m.width, m.height = size.width, size.height
					lines := strings.Split(stripANSI(m.View().Content), "\n")
					if len(lines) != size.height {
						t.Fatalf("view has %d lines, want %d", len(lines), size.height)
					}
					for i, line := range lines {
						if got := lipgloss.Width(line); got != size.width {
							t.Errorf("line %d width = %d, want exactly %d: %q", i+1, got, size.width, line)
						}
					}
				})
			}
		})
	}
}

func TestNarrowNoColorCursorUsesReverseVideo(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	m := goldenModel()
	m.width, m.height = 60, 20
	view := m.View().Content
	if !strings.Contains(view, "\x1b[7m") {
		t.Fatalf("narrow no-color cursor is not reverse video: %q", view)
	}
	withoutReverse := strings.ReplaceAll(view, "\x1b[7m", "")
	withoutReverse = strings.ReplaceAll(withoutReverse, "\x1b[m", "")
	if strings.ContainsRune(withoutReverse, '\x1b') {
		t.Fatalf("NO_COLOR view has other escape codes: %q", view)
	}
}

func TestWriteANSIDumps(t *testing.T) {
	if os.Getenv("SELFCLOUD_TUI_WRITE_ANSI") == "" {
		t.Skip("set SELFCLOUD_TUI_WRITE_ANSI to write preview dumps")
	}
	dir := filepath.Join(os.Getenv("HOME"), ".cache", "selfcloud-tui")
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "")
	previous := compat.Profile
	compat.Profile = colorprofile.TrueColor
	t.Cleanup(func() { compat.Profile = previous })
	for _, tc := range []struct {
		name          string
		width, height int
	}{{"tui1s-100x30.ansi", 100, 30}, {"tui1s-60x20.ansi", 60, 20}} {
		m := goldenModel()
		m.width, m.height = tc.width, tc.height
		m.panes[0].cursor = 1
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tc.name), []byte(m.View().Content+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestViewFitsSupportedSizes(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	for _, size := range []struct {
		width, height int
	}{{100, 30}, {80, 24}, {120, 40}, {60, 20}, {30, 8}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			m := testModel()
			m.width, m.height = size.width, size.height
			assertViewDimensions(t, m.View(), size.width, size.height)
		})
	}
}

func TestWideDriveNamesKeepRowsAndSizeColumnWithinPane(t *testing.T) {
	const width = 60
	m := testModel()
	m.width, m.height = width, 8
	m.panes[1].items = sortedItems([]Item{
		{Name: "報告書-2026-🎉.pdf", Size: 1234},
		{Name: strings.Repeat("界", 100), Size: 5678},
	})
	view := stripANSI(m.renderPane(1, width, 8))
	for i, line := range strings.Split(view, "\n") {
		if got := lipgloss.Width(line); got != width {
			t.Errorf("row %d has display width %d, want %d: %q", i, got, width, line)
		}
	}
	for _, size := range []string{"1.2 KB", "5.5 KB"} {
		if !strings.Contains(view, size) {
			t.Errorf("size column does not contain %q: %q", size, view)
		}
	}
}

func assertViewDimensions(t *testing.T, view tea.View, width, height int) {
	t.Helper()
	lines := strings.Split(view.Content, "\n")
	if len(lines) != height {
		t.Fatalf("view has %d lines, want %d", len(lines), height)
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got > width {
			t.Errorf("line %d has display width %d, want <= %d: %q", i+1, got, width, line)
		}
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func TestPaneSizeColumnShowsWholeSizes(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			m := goldenModel()
			m.width, m.height = size.width, size.height
			m.active = 1
			m.panes[1].items = sortedItems([]Item{{Name: "small.txt", Size: 90010}, {Name: "large.iso", Size: 1503238553}})
			view := stripANSI(m.View().Content)
			for _, want := range []string{"88 KB", "1.4 GB"} {
				if !strings.Contains(view, want) {
					t.Errorf("view does not contain %q:\n%s", want, view)
				}
			}
			// The drive pane is the rightmost pane, so its size cell is the last 7 cells before the closing border.
			for i, line := range strings.Split(view, "\n") {
				cells := []rune(line)
				if len(cells) < 8 || cells[len(cells)-1] != '│' {
					continue
				}
				if cell := string(cells[len(cells)-8 : len(cells)-1]); strings.Contains(cell, "…") {
					t.Errorf("line %d size cell %q is cut: %q", i+1, cell, line)
				}
			}
		})
	}
}

func TestSizeCell(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KB"}, {1536, "1.5 KB"}, {10188, "9.9 KB"}, {10239, "10 KB"},
		{90010, "88 KB"}, {1047552, "1023 KB"}, {1048575, "1.0 MB"}, {1503238553, "1.4 GB"}, {566231040, "540 MB"},
		{-5, "0 B"}, {math.MaxInt64, "8.0 EB"},
	} {
		if got := sizeCell(tc.n); got != tc.want {
			t.Errorf("sizeCell(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestSizeCellFitsTheSizeColumn(t *testing.T) {
	sizes := []int64{0, 1023, math.MaxInt64}
	for k := 1; k <= 6; k++ {
		unit := int64(1) << (10 * k)
		sizes = append(sizes, unit-1, unit, unit+1)
		if k < 6 {
			sizes = append(sizes, 10*unit-1, 10*unit, 1000*unit, 1023*unit, 1024*unit-1)
		}
	}
	for _, n := range sizes {
		if got := sizeCell(n); lipgloss.Width(got) > 7 {
			t.Errorf("sizeCell(%d) = %q is %d cells wide, want at most 7", n, got, lipgloss.Width(got))
		}
	}
}

// organiseModel is testModel with the drive pane active, listing two files and a folder with their node ids.
func organiseModel() model {
	m := testModel()
	m.active = 1
	d := m.drive.(*fakeDrive)
	d.lists["drive:/"] = []Item{{ID: "nod_a", Name: "a.txt", Size: 1}, {ID: "nod_c", Name: "c.txt", Size: 2},
		{ID: "nod_p", Name: "photos", Dir: true}}
	m.panes[1].items = sortedItems(d.lists["drive:/"])
	return m
}

// typeText types s one key at a time.
func typeText(t *testing.T, m model, s string) model {
	t.Helper()
	for _, r := range s {
		m, _ = update(t, m, text(string(r)))
	}
	return m
}

// finish runs the command an action returned and gives its result to the model; it returns the model and the reload.
func finish(t *testing.T, m model, cmd tea.Cmd) (model, tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatalf("no command; message %q", m.message)
	}
	return update(t, m, cmd())
}

// listAgain runs a reload command and gives its listing to the model.
func listAgain(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("the pane was not listed again")
	}
	msg, ok := cmd().(listResult)
	if !ok {
		t.Fatalf("the reload gave %T", msg)
	}
	m, _ = update(t, m, msg)
	return m
}

func TestNewFolderInTheDrivePane(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	d := m.drive.(*fakeDrive)
	m, _ = update(t, m, text("n"))
	if m.dlg.kind != inputDialog || m.dlg.field != "" || m.dlg.rename {
		t.Fatalf("n opened %+v", m.dlg)
	}
	m = typeText(t, m, "New")
	m, cmd := update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != noDialog {
		t.Fatalf("the dialog stayed open; message %q", m.message)
	}
	m, cmd = finish(t, m, cmd)
	if got := strings.Join(d.calls(), ","); got != "drive:/:New" {
		t.Fatalf("calls %s", got)
	}
	d.lists["drive:/"] = append(d.lists["drive:/"], Item{ID: "nod_n", Name: "New", Dir: true})
	m = listAgain(t, m, cmd)
	if row, ok := m.currentRow(); !ok || row.item.Name != "New" {
		t.Fatalf("the cursor is on %+v", row)
	}
}

func TestNewFolderInTheLocalPane(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	var made []string
	m.local = fakeLocal{items: []Item{{Name: "local.txt"}}, made: &made}
	m.active = 0
	m, _ = update(t, m, key(tea.KeyF7))
	if m.dlg.kind != inputDialog {
		t.Fatal("F7 did not open the dialog")
	}
	m = typeText(t, m, "New")
	m, cmd := update(t, m, key(tea.KeyEnter))
	m, cmd = finish(t, m, cmd)
	if len(made) != 1 || made[0] != filepath.Join("/tmp/start", "New") {
		t.Fatalf("Local.Mkdir calls %v", made)
	}
	if cmd == nil {
		t.Fatal("the local pane was not listed again")
	}
	if calls := m.drive.(*fakeDrive).calls(); len(calls) != 0 {
		t.Fatalf("the drive was called: %v", calls)
	}
}

func TestRenameADriveFile(t *testing.T) {
	m := cursorOn(t, organiseModel(), "a.txt")
	defer m.cancel()
	d := m.drive.(*fakeDrive)
	m, _ = update(t, m, text("r"))
	if m.dlg.kind != inputDialog || m.dlg.field != "a.txt" || m.dlg.cursor != 5 {
		t.Fatalf("r opened %+v", m.dlg)
	}
	// Esc calls nothing.
	esc, cmd := update(t, m, key(tea.KeyEscape))
	if esc.dlg.kind != noDialog || cmd != nil {
		t.Fatalf("Esc left %+v", esc.dlg)
	}
	// Home, Delete and a typed b: the edit keys work on the name.
	m, _ = update(t, m, key(tea.KeyHome))
	m, _ = update(t, m, key(tea.KeyDelete))
	m = typeText(t, m, "b")
	if m.dlg.field != "b.txt" {
		t.Fatalf("field %q", m.dlg.field)
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("calls before OK: %v", calls)
	}
	m, cmd = update(t, m, key(tea.KeyEnter))
	m, cmd = finish(t, m, cmd)
	if got := strings.Join(d.calls(), ","); got != "nod_a:b.txt" {
		t.Fatalf("calls %s", got)
	}
	d.lists["drive:/"][0] = Item{ID: "nod_a", Name: "b.txt", Size: 1}
	m = listAgain(t, m, cmd)
	if row, ok := m.currentRow(); !ok || row.item.Name != "b.txt" {
		t.Fatalf("the cursor is on %+v", row)
	}
}

func TestRenameToTheSameNameCallsNothing(t *testing.T) {
	m := cursorOn(t, organiseModel(), "a.txt")
	defer m.cancel()
	m, _ = update(t, m, tea.KeyPressMsg(tea.Key{Code: tea.KeyF6, Mod: tea.ModShift}))
	if m.dlg.kind != inputDialog || !m.dlg.rename {
		t.Fatal("Shift-F6 did not open the rename dialog")
	}
	m, cmd := update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != noDialog || cmd != nil || len(m.drive.(*fakeDrive).calls()) != 0 {
		t.Fatalf("the same name: dialog %v, cmd %v", m.dlg.kind, cmd != nil)
	}
}

func TestRenameRefusals(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	m.panes[1].marks = map[string]bool{"a.txt": true, "c.txt": true}
	got, _ := update(t, m, text("r"))
	if got.dlg.kind != noDialog || got.message != "Rename one item at a time" {
		t.Fatalf("2 marked: dialog %v, message %q", got.dlg.kind, got.message)
	}
	m.active = 0
	got, _ = update(t, m, text("r"))
	if got.dlg.kind != noDialog || got.message != "The TUI does not rename local files" {
		t.Fatalf("local: dialog %v, message %q", got.dlg.kind, got.message)
	}
}

func TestTrashMarkedDriveItems(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	d := m.drive.(*fakeDrive)
	m.panes[1].marks = map[string]bool{"a.txt": true, "c.txt": true}
	m, _ = update(t, m, text("d"))
	if m.dlg.kind != confirmDialog || !strings.Contains(stripANSI(m.View().Content), "Move 2 items to Trash?") {
		t.Fatalf("d opened %+v", m.dlg)
	}
	if m.dlg.options[m.dlg.choice] != "Cancel" {
		t.Fatalf("the default button is %q", m.dlg.options[m.dlg.choice])
	}
	for _, k := range []tea.KeyPressMsg{key(tea.KeyEnter), key(tea.KeyEscape)} {
		c, cmd := update(t, m, k)
		if c.dlg.kind != noDialog || cmd != nil {
			t.Fatalf("Cancel by %v: dialog %v", k, c.dlg.kind)
		}
	}
	m, _ = update(t, m, key(tea.KeyLeft))
	m, cmd := update(t, m, key(tea.KeyEnter))
	m, cmd = finish(t, m, cmd)
	if got := strings.Join(d.calls(), ","); got != "nod_a,nod_c" {
		t.Fatalf("calls %s", got)
	}
	if len(m.panes[1].marks) != 0 || m.message != "Moved 2 items to Trash" {
		t.Fatalf("marks %v, message %q", m.panes[1].marks, m.message)
	}
	listAgain(t, m, cmd)
}

func TestTrashStopsAtTheFirstError(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	d := m.drive.(*fakeDrive)
	d.trashErr = map[string]error{"nod_c": errors.New("denied")}
	m.panes[1].marks = map[string]bool{"a.txt": true, "c.txt": true}
	m, _ = update(t, m, key(tea.KeyF8))
	m, _ = update(t, m, key(tea.KeyTab))
	m, cmd := update(t, m, key(tea.KeyEnter))
	m, cmd = finish(t, m, cmd)
	if got := strings.Join(d.calls(), ","); got != "nod_a,nod_c" {
		t.Fatalf("calls %s", got)
	}
	if m.message != "Moved 1 of 2 to Trash: denied" {
		t.Fatalf("message %q", m.message)
	}
	// One item went: the pane is listed again.
	listAgain(t, m, cmd)
}

func TestTrashRefusals(t *testing.T) {
	m := cursorOn(t, organiseModel(), "a.txt")
	defer m.cancel()
	m.active = 0
	got, _ := update(t, m, text("d"))
	if got.dlg.kind != noDialog || got.message != "The TUI does not delete local files" {
		t.Fatalf("local: dialog %v, message %q", got.dlg.kind, got.message)
	}
	m.active = 1
	got, _ = update(t, m, key(tea.KeyDelete))
	if got.dlg.kind != confirmDialog || !strings.Contains(stripANSI(got.View().Content), "Move a.txt to Trash?") {
		t.Fatalf("Delete opened %+v", got.dlg)
	}
	// Never the ".." row.
	m.panes[1].path = "/photos"
	m.panes[1].items = nil
	m.panes[1].cursor = 0
	for _, k := range []tea.KeyPressMsg{text("d"), text("r")} {
		got, _ = update(t, m, k)
		if got.dlg.kind != noDialog {
			t.Fatalf("%v on .. opened %+v", k, got.dlg)
		}
	}
}

func TestOrganiseRefusalsInPlacesAndWhileLoading(t *testing.T) {
	for _, k := range []tea.KeyPressMsg{text("n"), text("r"), text("d")} {
		m := cursorOn(t, organiseModel(), "a.txt")
		m.panes[1].places = true
		got, _ := update(t, m, k)
		if got.dlg.kind != noDialog || got.message != "Choose a folder first" {
			t.Errorf("%v in Places: dialog %v, message %q", k, got.dlg.kind, got.message)
		}
		m.panes[1].places = false
		m.panes[1].loaded = false
		got, _ = update(t, m, k)
		if got.dlg.kind != noDialog || got.message != "Wait for this pane to load" {
			t.Errorf("%v while loading: dialog %v, message %q", k, got.dlg.kind, got.message)
		}
		m.cancel()
	}
}

func TestItemsBeingCopiedAreNotRenamedOrTrashed(t *testing.T) {
	m := cursorOn(t, organiseModel(), "a.txt")
	defer m.cancel()
	m, _ = update(t, m, key(tea.KeyF5))
	m = cursorOn(t, m, "c.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "a.txt,c.txt" {
		t.Fatalf("queue %s", got)
	}
	for _, tc := range []struct {
		on   string
		k    tea.KeyPressMsg
		want string
	}{{"a.txt", text("r"), "a.txt is being copied"}, {"c.txt", text("d"), "c.txt is being copied"}} {
		c := cursorOn(t, m, tc.on)
		c, _ = update(t, c, tc.k)
		if c.dlg.kind != noDialog || c.message != tc.want {
			t.Errorf("%s: dialog %v, message %q", tc.on, c.dlg.kind, c.message)
		}
	}
	// A folder that holds an item being copied counts too.
	m.queue = append(m.queue, job{id: 9, name: "deep.txt", transfer: Transfer{SpaceID: "drive", Remote: "/photos/deep.txt"}})
	c := cursorOn(t, m, "photos")
	c, _ = update(t, c, text("d"))
	if c.dlg.kind != noDialog || c.message != "photos/ is being copied" {
		t.Errorf("photos: dialog %v, message %q", c.dlg.kind, c.message)
	}
}

func TestRefusedNamesKeepTheDialogOpen(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "x\x1b[31m", "x\u0085", strings.Repeat("a", 256), "a\xffb"} {
		m := organiseModel()
		m, _ = update(t, m, text("n"))
		m, _ = update(t, m, tea.PasteMsg{Content: name})
		m, cmd := update(t, m, key(tea.KeyEnter))
		if m.dlg.kind != inputDialog || cmd != nil || m.message == "" {
			t.Errorf("%q: dialog %v, cmd %v, message %q", name, m.dlg.kind, cmd != nil, m.message)
		}
		if calls := m.drive.(*fakeDrive).calls(); len(calls) != 0 {
			t.Errorf("%q: calls %v", name, calls)
		}
		m.cancel()
	}
	// Spaces at the ends are kept, a pasted newline is dropped, and 255 bytes is allowed.
	for _, tc := range []struct{ paste, want string }{{" a b ", " a b "}, {"line\none\r\n", "lineone"},
		{strings.Repeat("é", 127) + "a", strings.Repeat("é", 127) + "a"}} {
		m := organiseModel()
		m, _ = update(t, m, text("n"))
		m, _ = update(t, m, tea.PasteMsg{Content: tc.paste})
		m, cmd := update(t, m, key(tea.KeyEnter))
		finish(t, m, cmd)
		if got := m.drive.(*fakeDrive).calls(); len(got) != 1 || got[0] != "drive:/:"+tc.want {
			t.Errorf("%q: calls %q", tc.paste, got)
		}
		m.cancel()
	}
}

func TestEditorKeys(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	m, _ = update(t, m, text("n"))
	m = typeText(t, m, "abc")
	for _, step := range []struct {
		k          tea.KeyPressMsg
		field      string
		cursor     int
		descriptor string
	}{
		{key(tea.KeyLeft), "abc", 2, "Left"},
		{key(tea.KeyBackspace), "ac", 1, "Backspace"},
		{key(tea.KeyHome), "ac", 0, "Home"},
		{key(tea.KeyBackspace), "ac", 0, "Backspace at the start"},
		{key(tea.KeyDelete), "c", 0, "Delete"},
		{key(tea.KeyRight), "c", 1, "Right"},
		{key(tea.KeyRight), "c", 1, "Right at the end"},
		{text("界"), "c界", 2, "a wide rune"},
		{key(tea.KeyEnd), "c界", 2, "End"},
		{text("q"), "c界q", 3, "q types, it does not quit"},
		{tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}), "c界q ", 4, "Space"},
	} {
		m, _ = update(t, m, step.k)
		if m.dlg.field != step.field || m.dlg.cursor != step.cursor || m.quit {
			t.Fatalf("%s: field %q cursor %d", step.descriptor, m.dlg.field, m.dlg.cursor)
		}
	}
	// Tab moves to Cancel, where Enter cancels.
	m, _ = update(t, m, key(tea.KeyTab))
	m, cmd := update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != noDialog || cmd != nil {
		t.Fatalf("Enter on Cancel: dialog %v", m.dlg.kind)
	}
}

func TestInputFieldShowsTheCursorWithinTheBox(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	d := dialog{kind: inputDialog, title: "New folder", options: []string{"OK", "Cancel"},
		field: strings.Repeat("界", 30) + "end", cursor: 33}
	for _, width := range []int{40, 60, 100} {
		box := d.render(width, 20)
		plain := stripANSI(box)
		if !strings.Contains(plain, "end") {
			t.Errorf("%d: the text at the cursor is not shown:\n%s", width, plain)
		}
		lines := strings.Split(plain, "\n")
		for i, line := range lines {
			if w := lipgloss.Width(line); w != lipgloss.Width(lines[0]) {
				t.Errorf("%d: line %d is %d cells, want %d: %q", width, i+1, w, lipgloss.Width(lines[0]), line)
			}
		}
	}
	d.cursor = 0
	if plain := stripANSI(d.render(40, 20)); !strings.Contains(plain, "界界") {
		t.Errorf("the start is not shown with the cursor at 0:\n%s", plain)
	}
}

func TestHostileNamesInOrganiseDialogs(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	hostile := "bad\x1b[31m\u202e\x9b" + strings.Repeat("界", 40) + ".txt"
	m := organiseModel()
	defer m.cancel()
	m.panes[1].items = sortedItems([]Item{{ID: "nod_h", Name: hostile}})
	m.panes[1].cursor = 0
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}, {40, 10}} {
		m.width, m.height = size.width, size.height
		for _, k := range []tea.KeyPressMsg{text("r"), text("d")} {
			c, _ := update(t, m, k)
			if c.dlg.kind == noDialog {
				t.Fatalf("%v opened no dialog; message %q", k, c.message)
			}
			view := c.View().Content
			plain := strings.ReplaceAll(strings.ReplaceAll(view, "\x1b[7m", ""), "\x1b[m", "")
			if strings.ContainsAny(plain, "\x1b\u202e\u009b") {
				t.Fatalf("%v: hostile text reached the view: %q", k, view)
			}
			if box := stripANSI(c.dlg.render(size.width, size.height)); !strings.Contains(box, "….txt") {
				t.Errorf("%v at %d: the name is not shortened keeping its extension:\n%s", k, size.width, box)
			}
			for i, line := range strings.Split(stripANSI(view), "\n") {
				if w := lipgloss.Width(line); w != size.width {
					t.Fatalf("%v: line %d is %d cells, want %d: %q", k, i+1, w, size.width, line)
				}
			}
		}
	}
}

func TestServerErrorIsSanitizedOnTheMessageLine(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := cursorOn(t, organiseModel(), "a.txt")
	defer m.cancel()
	m.drive.(*fakeDrive).renameErr = errors.New("refused \x1b]0;x\x07 \u202eevil")
	m, _ = update(t, m, text("r"))
	m = typeText(t, m, "2")
	m, cmd := update(t, m, key(tea.KeyEnter))
	m, reload := finish(t, m, cmd)
	if !strings.HasPrefix(m.message, "Could not rename a.txt: refused") || strings.ContainsAny(m.message, "\x1b\x07\u202e") {
		t.Fatalf("message %q", m.message)
	}
	if reload != nil {
		t.Fatal("a failed rename listed the pane again")
	}
	if view := m.View().Content; strings.ContainsAny(strings.ReplaceAll(strings.ReplaceAll(view, "\x1b[7m", ""),
		"\x1b[m", ""), "\x1b\x07\u202e") {
		t.Fatalf("hostile text reached the view: %q", view)
	}
}

func TestKeyBarHasTheTenFunctionKeySlots(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		width int
		want  string
	}{
		{100, "1Help     2Places   3View     4Edit     5Copy     6Move     7Mkdir    8Delete   9Menu     10Quit    "},
		{60, "1Help 2Place3View 4Edit 5Copy 6Move 7Mkdir8Delet9Menu 10Quit"},
		{40, "1Hel2Pla3Vie4Edi5Cop6Mov7Mkd8Del9Men10Qu"},
		{45, "1Hel2Pla3Vie4Edi5Cop6Mov7Mkd8Del9Men10Quit   "}, // The last slot takes the 5 cells left over.
	} {
		bar := keyBar(tc.width)
		if got := stripANSI(bar); got != tc.want {
			t.Errorf("%d: bar %q, want %q", tc.width, got, tc.want)
		}
		if w := lipgloss.Width(bar); w != tc.width {
			t.Errorf("%d: the bar is %d cells", tc.width, w)
		}
	}
	// The ten labels, in order, at 100 columns.
	bar, at := stripANSI(keyBar(100)), 0
	for i, label := range []string{"Help", "Places", "View", "Edit", "Copy", "Move", "Mkdir", "Delete", "Menu", "Quit"} {
		n := strings.Index(bar[at:], fmt.Sprint(i+1)+label)
		if n < 0 {
			t.Fatalf("no slot %d%s after cell %d in %q", i+1, label, at, bar)
		}
		at += n + 1
	}
}

func TestKeyBarGreysTheKeysNotBuiltYet(t *testing.T) {
	var unbuilt []string
	for i, slot := range barSlots {
		if slot.number != fmt.Sprint(i+1) {
			t.Errorf("slot %d is numbered %q", i+1, slot.number)
		}
		if slot.unavailable {
			unbuilt = append(unbuilt, slot.number+slot.label)
		}
	}
	if got := strings.Join(unbuilt, ","); got != "3View,4Edit,9Menu" {
		t.Fatalf("unavailable slots %s", got)
	}
	// Without colour a label stands in reverse video, and a label not built yet does not.
	t.Setenv("NO_COLOR", "1")
	bar := keyBar(100)
	for _, slot := range barSlots {
		reversed := strings.Contains(bar, "\x1b[7m"+slot.label)
		if reversed == slot.unavailable {
			t.Errorf("slot %s%s: reversed %v, unavailable %v: %q", slot.number, slot.label, reversed, slot.unavailable, bar)
		}
	}
}

func TestUnbuiltFunctionKeysOnlySaySo(t *testing.T) {
	for _, tc := range []struct {
		code rune
		want string
	}{{tea.KeyF3, "View is not available yet"}, {tea.KeyF4, "Edit is not available yet"},
		{tea.KeyF9, "Menu is not available yet"}} {
		for _, active := range []int{0, 1} {
			var made []string
			m := cursorOn(t, organiseModel(), "a.txt")
			m.local = fakeLocal{items: []Item{{Name: "local.txt"}}, made: &made}
			m.active = active
			before := m.panes
			m, cmd := update(t, m, key(tc.code))
			if m.message != tc.want || cmd != nil || m.dlg.kind != noDialog || m.help || m.quit || m.busy {
				t.Errorf("pane %d: message %q, cmd %v, dialog %v", active, m.message, cmd != nil, m.dlg.kind)
			}
			d := m.drive.(*fakeDrive)
			if calls := d.calls(); len(calls) != 0 || len(d.copies) != 0 || len(made) != 0 {
				t.Errorf("pane %d: calls %v, copies %v, local %v", active, calls, d.copies, made)
			}
			for i := range before {
				if m.panes[i].path != before[i].path || m.panes[i].cursor != before[i].cursor || m.panes[i].places != before[i].places {
					t.Errorf("pane %d: pane %d moved", active, i)
				}
			}
			m.cancel()
		}
	}
}

func TestF10IsQ(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	f10, cmd := update(t, m, key(tea.KeyF10))
	if !f10.quit || cmd == nil {
		t.Fatal("F10 with nothing running did not quit")
	}
	q, cmd := update(t, organiseModel(), text("q"))
	if !q.quit || cmd == nil {
		t.Fatal("q with nothing running did not quit")
	}
	running := runningModel()
	f10, _ = update(t, running, key(tea.KeyF10))
	q, _ = update(t, running, text("q"))
	if f10.dlg.kind != quitDialog || f10.quit || f10.dlg.title != q.dlg.title || f10.dlg.body != q.dlg.body ||
		q.dlg.kind != quitDialog {
		t.Fatalf("F10 %+v, q %+v", f10.dlg, q.dlg)
	}
}

// TestEditingKeepsAnInvalidByte: an edit after a pasted invalid byte keeps the byte, so OK still refuses the name.
func TestEditingKeepsAnInvalidByte(t *testing.T) {
	for _, edit := range []tea.KeyPressMsg{text("c"), key(tea.KeyBackspace), key(tea.KeyDelete)} {
		m := organiseModel()
		m, _ = update(t, m, text("n"))
		m, _ = update(t, m, tea.PasteMsg{Content: "a\xffbc"})
		if edit.Code == tea.KeyDelete {
			m, _ = update(t, m, key(tea.KeyHome))
		}
		m, _ = update(t, m, edit)
		m, cmd := update(t, m, key(tea.KeyEnter))
		if m.dlg.kind != inputDialog || cmd != nil || !strings.Contains(m.dlg.field, "\xff") {
			t.Errorf("after %v: field %q, dialog %v, cmd %v", edit, m.dlg.field, m.dlg.kind, cmd != nil)
		}
		if calls := m.drive.(*fakeDrive).calls(); len(calls) != 0 {
			t.Errorf("after %v: calls %q", edit, calls)
		}
		m.cancel()
	}
}

func TestNameProblemRefusesInvalidUTF8(t *testing.T) {
	for _, name := range []string{"a\xffb", "\xc3", "ok\xed\xa0\x80"} {
		if nameProblem(name) == "" {
			t.Errorf("%q is taken", name)
		}
	}
	if why := nameProblem("café"); why != "" {
		t.Errorf("café: %s", why)
	}
}

func TestOrganiseGoldens(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}} {
		suffix := fmt.Sprintf("-%dx%d", size.width, size.height)
		t.Run("input"+suffix, func(t *testing.T) {
			m := inputGoldenModel(t)
			m.width, m.height = size.width, size.height
			checkGolden(t, "input"+suffix, m)
		})
		t.Run("confirm"+suffix, func(t *testing.T) {
			m := confirmGoldenModel(t)
			m.width, m.height = size.width, size.height
			checkGolden(t, "confirm"+suffix, m)
		})
	}
}

// organiseGoldenModel is goldenModel with the drive pane active on a long name.
func organiseGoldenModel(t *testing.T) model {
	t.Helper()
	m := goldenModel()
	m.active = 1
	m.panes[1].items = sortedItems([]Item{{ID: "nod_b", Name: "budget.xlsx", Size: 9_000},
		{ID: "nod_q", Name: "quarterly report 2026 final version.pdf", Size: 1}, {ID: "nod_v", Name: "video.mp4", Size: 1}})
	return cursorOn(t, m, "quarterly report 2026 final version.pdf")
}

func inputGoldenModel(t *testing.T) model {
	t.Helper()
	m, _ := update(t, organiseGoldenModel(t), text("r"))
	if m.dlg.kind != inputDialog {
		t.Fatalf("no input dialog; message %q", m.message)
	}
	return m
}

func confirmGoldenModel(t *testing.T) model {
	t.Helper()
	m, _ := update(t, organiseGoldenModel(t), text("d"))
	if m.dlg.kind != confirmDialog {
		t.Fatalf("no confirm dialog; message %q", m.message)
	}
	return m
}

func TestTruncateNameKeepsTheExtensionWithOneEllipsis(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		want  string
	}{
		{"quarterly report 2026 final version.pdf", 20, "quarterly repor….pdf"},
		{"界界界界界界.txt", 9, "界界….txt"},
		{"short.txt", 20, "short.txt"},
	} {
		got := truncateName(tc.name, tc.width)
		if got != tc.want || lipgloss.Width(got) > tc.width {
			t.Errorf("truncateName(%q, %d) = %q, want %q", tc.name, tc.width, got, tc.want)
		}
	}
}

// TestNewFolderNeedsADriveFolder: a drive pane with no drive folder, as after a failed listing, has nowhere to make one.
func TestNewFolderNeedsADriveFolder(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	m.panes[1].spaceID = ""
	m, _ = update(t, m, text("n"))
	if m.dlg.kind != noDialog || m.message != "Choose a folder first" {
		t.Fatalf("dialog %v, message %q", m.dlg.kind, m.message)
	}
}

func TestCtrlRWaitsWhileHelpShows(t *testing.T) {
	m := testModel()
	m.width, m.height = 100, 30
	m = press(m, tea.Key{Code: tea.KeyF1})
	if !m.help {
		t.Fatal("help is not open")
	}
	before := m.panes[m.active].serial
	m, cmd := update(t, m, tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	if cmd != nil {
		t.Fatal("Ctrl-R requested a listing while help shows")
	}
	if !m.help || m.panes[m.active].serial != before {
		t.Fatalf("help %v, serial %d", m.help, m.panes[m.active].serial)
	}
	m, _ = update(t, m, tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.help {
		t.Fatal("Esc did not close the help")
	}
	m, cmd = update(t, m, tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	if cmd == nil || m.panes[m.active].serial != before+1 {
		t.Fatalf("Ctrl-R after Esc: command %v, serial %d", cmd != nil, m.panes[m.active].serial)
	}
}

func TestHelpListsTheOrganiseKeysAtTheSmallestScreen(t *testing.T) {
	m := organiseModel()
	defer m.cancel()
	m.width, m.height = 40, 10
	m = press(m, tea.Key{Code: tea.KeyF1})
	help := stripANSI(m.View().Content)
	for _, want := range helpEntries {
		if !strings.Contains(help, want.plain()) {
			t.Errorf("the 40x10 help lacks %q:\n%s", want.plain(), help)
		}
	}
}
