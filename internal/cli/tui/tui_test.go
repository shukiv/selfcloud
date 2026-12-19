// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type fakeDrive struct {
	home   string
	spaces []Space
	lists  map[string][]Item
	err    error
}

func (f *fakeDrive) Home(context.Context) (string, error)    { return f.home, nil }
func (f *fakeDrive) Spaces(context.Context) ([]Space, error) { return f.spaces, nil }
func (f *fakeDrive) List(_ context.Context, id, dir string) ([]Item, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.lists[id+":"+dir], nil
}

type fakeLocal struct {
	items []Item
	err   error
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

func TestResizeAndStaleResultAndError(t *testing.T) {
	m := testModel()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = next.(model)
	if !strings.Contains(m.View().Content, "Local:") || strings.Contains(m.View().Content, "Drive:") {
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

func TestHostileNamesAreSanitized(t *testing.T) {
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
	t.Setenv("NO_COLOR", "1")
	for _, tc := range []struct {
		name          string
		width, height int
	}{{"100x30", 100, 30}, {"60x20", 60, 20}} {
		t.Run(tc.name, func(t *testing.T) {
			m := testModel()
			m.width = tc.width
			m.height = tc.height
			got := stripANSI(m.View().Content) + "\n"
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

func TestViewFitsSupportedSizes(t *testing.T) {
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
	view := stripANSI(m.renderPane(1, width, 6))
	for i, line := range strings.Split(view, "\n") {
		if got := lipgloss.Width(line); got != width {
			t.Errorf("row %d has display width %d, want %d: %q", i, got, width, line)
		}
	}
	for _, size := range []string{"1.2 KiB", "5.5 KiB"} {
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
