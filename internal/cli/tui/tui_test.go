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
	"github.com/shukiv/selfcloud/internal/id"
)

type listCall struct{ id, dir string }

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
}

func (f fakeLocal) Exists(p string) (bool, error) { return f.exists[p], nil }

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
	if len(m.placeChoices(m.panes[1])) != 4 {
		t.Fatalf("places = %#v", m.placeChoices(m.panes[1]))
	}
	m = press(m, tea.Key{Code: tea.KeyEnd})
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
	click(7, 3)  // Last place
	click(5, 1)  // Middle place so clamping to either end is detectable
	click(3, 1)  // Header
	click(8, 1)  // Blank row below the last place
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
	if got := m.placeChoices(m.panes[1]); len(got) != 3 || got[2].space.ID != "team" {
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
	if !strings.Contains(footer, "4 places") {
		t.Fatalf("Places footer = %q, want 4 places", footer)
	}
	m = press(m, tea.Key{Code: tea.KeyBackspace})
	footer = stripANSI(m.footerPane(m.panes[1], 40))
	if !strings.Contains(footer, "3 items") {
		t.Fatalf("closed Places footer = %q, want 3 items", footer)
	}
	for _, tc := range []struct {
		count int
		want  string
	}{{1, "1 place"}, {4, "4 places"}} {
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
	}{{"100x30", 100, 30}, {"60x20", 60, 20}} {
		t.Run(tc.name, func(t *testing.T) {
			m := goldenModel()
			m.width = tc.width
			m.height = tc.height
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
