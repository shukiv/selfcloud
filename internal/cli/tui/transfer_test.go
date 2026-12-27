// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/shukiv/selfcloud/internal/cli/files"
)

var testClock = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// transferModel is testModel with a fixed clock, the local pane holding three files and a folder.
func transferModel() model {
	m := testModel()
	m.now = func() time.Time { return testClock }
	m.panes[0].items = sortedItems([]Item{{Name: "a.txt", Size: 10}, {Name: "b.txt", Size: 20}, {Name: "c.txt", Size: 30},
		{Name: "photos", Dir: true}})
	return m
}

func update(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func key(code rune) tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: code}) }
func text(s string) tea.KeyPressMsg {
	return tea.KeyPressMsg(tea.Key{Code: []rune(s)[0], Text: s})
}
func ctrlC() tea.KeyPressMsg { return tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}) }

// cursorOn moves the active pane's cursor to name.
func cursorOn(t *testing.T, m model, name string) model {
	t.Helper()
	p := &m.panes[m.active]
	for i, r := range m.rows(*p) {
		if r.item.Name == name {
			p.cursor = i
			return m
		}
	}
	t.Fatalf("no row %q", name)
	return m
}

func queued(m model) []string {
	var out []string
	if m.busy {
		out = append(out, m.running.name)
	}
	for _, j := range m.queue {
		out = append(out, j.name)
	}
	return out
}

// runCmds runs a command and the commands of a batch, and returns the messages that came back within a second; a
// command still waiting then (the event listener) is left.
func runCmds(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 16)
	go func() { ch <- cmd() }()
	var out []tea.Msg
	timeout := time.After(time.Second)
	for pending := 1; pending > 0; {
		select {
		case msg := <-ch:
			pending--
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, c := range batch {
					if c != nil {
						pending++
						go func() { ch <- c() }()
					}
				}
				continue
			}
			if msg != nil {
				out = append(out, msg)
			}
		case <-timeout:
			return out
		}
	}
	return out
}

func TestCopyCursorAndMarksQueueJobs(t *testing.T) {
	m := cursorOn(t, transferModel(), "b.txt")
	m, cmd := update(t, m, key(tea.KeyF5))
	if cmd == nil || !m.busy || m.running.name != "b.txt" || len(m.queue) != 0 {
		t.Fatalf("F5 on the cursor queued %v", queued(m))
	}
	want := Transfer{Upload: true, Local: "/tmp/start/b.txt", SpaceID: "drive", Remote: "/", Size: 20}
	if m.running.transfer != want {
		t.Fatalf("transfer %+v, want %+v", m.running.transfer, want)
	}

	m = transferModel()
	m = press(m, tea.Key{Code: tea.KeyDown})
	for _, name := range []string{"a.txt", "c.txt", "photos"} {
		m = cursorOn(t, m, name)
		m = press(m, tea.Key{Code: tea.KeyInsert})
	}
	m = cursorOn(t, m, "b.txt")
	m, _ = update(t, m, text("c"))
	if got := strings.Join(queued(m), ","); got != "photos,a.txt,c.txt" {
		t.Fatalf("c on marks queued %s", got)
	}
	if !m.running.transfer.Dir || len(m.panes[0].marks) != 0 {
		t.Fatalf("the folder is not a tree copy, or marks were kept: %+v %v", m.running.transfer, m.panes[0].marks)
	}
}

func TestMarksFollowTheListing(t *testing.T) {
	m := transferModel()
	m.panes[0].marks = map[string]bool{"a.txt": true, "c.txt": true}
	m, _ = update(t, m, tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	if len(m.panes[0].marks) != 2 {
		t.Fatalf("a reload request dropped the marks: %v", m.panes[0].marks)
	}
	m, _ = update(t, m, listResult{pane: 0, serial: m.panes[0].serial, items: []Item{{Name: "a.txt"}, {Name: "b.txt"}}})
	if len(m.panes[0].marks) != 1 || !m.panes[0].marks["a.txt"] {
		t.Fatalf("after the reload the marks are %v, want a.txt alone", m.panes[0].marks)
	}

	// A mark whose name has left the listing is never copied.
	m = transferModel()
	m.panes[0].marks = map[string]bool{"a.txt": true, "gone.txt": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "a.txt" {
		t.Fatalf("F5 queued %s, want a.txt", got)
	}

	// A new place clears them.
	m = transferModel()
	m.panes[0].marks = map[string]bool{"a.txt": true}
	m = cursorOn(t, m, "photos")
	m = press(m, tea.Key{Code: tea.KeyEnter})
	if len(m.panes[0].marks) != 0 {
		t.Fatalf("opening a folder kept the marks %v", m.panes[0].marks)
	}
	m.panes[0].marks = map[string]bool{"x": true}
	m = press(m, tea.Key{Code: tea.KeyBackspace})
	if len(m.panes[0].marks) != 0 {
		t.Fatalf("going up kept the marks %v", m.panes[0].marks)
	}
}

func TestCopyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*model)
		want  string
	}{
		{"local to local", func(m *model) { m.panes[1] = pane{local: true, path: "/other", loaded: true} },
			"Use your file manager to copy between local folders"},
		{"drive to drive", func(m *model) {
			m.panes[0] = pane{path: "/", spaceID: "team", loaded: true, items: []Item{{Name: "x"}}}
		}, "Copy between drive folders comes in a later version"},
		{"a place list as the destination", func(m *model) { m.panes[1].places = true },
			"Open a folder in the other pane first"},
		{"the folder above", func(m *model) { m.panes[0].cursor = 0 }, "Choose a file or folder to copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := transferModel()
			m.panes[0].cursor = 1
			tc.setup(&m)
			m, cmd := update(t, m, key(tea.KeyF5))
			if cmd != nil || m.busy || len(m.queue) != 0 || m.dlg.kind != noDialog || m.message != tc.want {
				t.Fatalf("message %q busy %v queue %v", m.message, m.busy, m.queue)
			}
		})
	}
}

func TestDownloadMakesGetJobs(t *testing.T) {
	m := transferModel()
	m.active = 1
	m = cursorOn(t, m, "zeta.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	want := Transfer{SpaceID: "drive", Remote: "/zeta.txt", Local: "/tmp/start", Name: "zeta.txt"}
	if !m.busy || m.running.transfer != want || m.running.dest != "start/" {
		t.Fatalf("download %+v to %q", m.running.transfer, m.running.dest)
	}
}

func TestJobRunsThroughTheDriveAndReloadsTheDestination(t *testing.T) {
	m := cursorOn(t, transferModel(), "a.txt")
	d := m.drive.(*fakeDrive)
	d.result = Progress{Done: 10, Total: 10, Files: 1}
	m.panes[1].marks = map[string]bool{"zeta.txt": true}
	m, cmd := update(t, m, key(tea.KeyF5))
	var done jobDoneMsg
	for _, msg := range runCmds(cmd) {
		switch msg := msg.(type) {
		case jobDoneMsg:
			done = msg
		case jobProgressMsg:
			m, _ = update(t, m, msg)
		}
	}
	if len(d.copies) != 1 || d.copies[0].Local != "/tmp/start/a.txt" || done.id != m.running.id {
		t.Fatalf("copies %+v, done %+v", d.copies, done)
	}
	serial := m.panes[1].serial
	m, cmd = update(t, m, done)
	if m.busy || m.message != "Copied a.txt → My files/" {
		t.Fatalf("after the job: busy %v, message %q", m.busy, m.message)
	}
	if m.panes[1].serial != serial+1 || cmd == nil {
		t.Fatal("the destination pane was not listed again")
	}
	for _, msg := range runCmds(cmd) {
		m, _ = update(t, m, msg)
	}
	if !m.panes[1].loaded || !m.panes[1].marks["zeta.txt"] {
		t.Fatalf("after the reload: loaded %v, marks %v", m.panes[1].loaded, m.panes[1].marks)
	}
}

func TestOutcomeLines(t *testing.T) {
	folder := runningJob{job: job{name: "photos", dest: "Work/", transfer: Transfer{Dir: true}}}
	if got := outcomeText(folder, jobDoneMsg{progress: Progress{Files: 12, Failed: 1, Renamed: 2}}); got !=
		"Copied 12 files → Work/ · 1 failed · 2 names changed" {
		t.Fatalf("folder line %q", got)
	}
	file := runningJob{job: job{name: "video.mp4", dest: "Work/"}}
	if got := outcomeText(file, jobDoneMsg{progress: Progress{Files: 1, Renamed: 1}}); got !=
		"Copied video.mp4 → Work/ · 1 name changed" {
		t.Fatalf("file line %q", got)
	}
	if got := outcomeText(file, jobDoneMsg{err: errors.New("the server\nsaid no\x1b[31m")}); got !=
		"Could not copy video.mp4: the server?said no?[31m" {
		t.Fatalf("error line %q", got)
	}
}

// runningModel is goldenModel with an upload of video.mp4 to Work/ at 38%, at 12 MiB/s for the last five seconds,
// and report.pdf queued.
func runningModel() model {
	m := goldenModel()
	m.now = func() time.Time { return testClock }
	m.panes[1].items = sortedItems([]Item{{Name: "budget.xlsx", Size: 9_000}, {Name: "report.pdf", Size: 1},
		{Name: "video.mp4", Size: 1}})
	const total = 1_400_000_000
	done := int64(total * 38 / 100)
	ctx, cancel := context.WithCancel(context.Background())
	_ = ctx
	m.busy = true
	m.running = runningJob{job: job{id: 1, name: "video.mp4", dest: "Work/", destPane: 1, transfer: Transfer{
		Upload: true, Local: "/home/user/Documents/video.mp4", SpaceID: "drive", Remote: "/Work", Size: total}},
		cancel: cancel, progress: Progress{Done: done, Total: total},
		samples: []sample{{at: testClock.Add(-5 * time.Second), moved: 0}, {at: testClock, moved: 60 << 20}}}
	m.queue = []job{{id: 2, name: "report.pdf", dest: "Work/", destPane: 1}}
	m.panes[0].marks = map[string]bool{}
	return m
}

func checkGolden(t *testing.T, name string, m model) {
	t.Helper()
	got := trimTrailingSpaces(stripANSI(m.View().Content)) + "\n"
	path := filepath.Join("testdata", name+".golden")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("golden %s mismatch\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
	assertViewDimensions(t, m.View(), m.width, m.height)
	for i, line := range strings.Split(stripANSI(m.View().Content), "\n") {
		if w := lipgloss.Width(line); w != m.width {
			t.Errorf("%s line %d is %d cells wide, want %d", name, i+1, w, m.width)
		}
	}
}

func TestTransferGoldens(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}} {
		suffix := fmt.Sprintf("-%dx%d", size.width, size.height)
		t.Run("transfer"+suffix, func(t *testing.T) {
			m := runningModel()
			m.width, m.height = size.width, size.height
			checkGolden(t, "transfer"+suffix, m)
		})
		t.Run("conflict"+suffix, func(t *testing.T) {
			m := runningModel()
			m.busy, m.queue = false, nil
			m.width, m.height = size.width, size.height
			m.panes[0].marks = map[string]bool{"report.pdf": true, "video.mp4": true}
			m, _ = update(t, m, key(tea.KeyF5))
			if m.dlg.kind != conflictDialog {
				t.Fatalf("no conflict dialog; message %q", m.message)
			}
			checkGolden(t, "conflict"+suffix, m)
		})
		t.Run("quit"+suffix, func(t *testing.T) {
			m := runningModel()
			m.width, m.height = size.width, size.height
			m, _ = update(t, m, text("q"))
			if m.dlg.kind != quitDialog {
				t.Fatal("no quit dialog")
			}
			checkGolden(t, "quit"+suffix, m)
		})
	}
}

func TestTransferLineParts(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := runningModel()
	wide := m.transferLine(100)
	for _, part := range []string{"▶ video.mp4 → Work/ ████░░░░░░░░ 38%", "507.4 MiB of 1.3 GiB", "12.0 MiB/s",
		"~1 min · 1 queued"} {
		if !strings.Contains(wide, part) {
			t.Errorf("the wide line %q lacks %q", wide, part)
		}
	}
	narrow := m.transferLine(60)
	for _, part := range []string{"→", " of ", "queued", "~"} {
		if strings.Contains(narrow, part) {
			t.Errorf("the narrow line %q has %q", narrow, part)
		}
	}
	if !strings.Contains(narrow, "38%") || !strings.Contains(narrow, "12.0 MiB/s") {
		t.Errorf("the narrow line %q lacks the percent or the speed", narrow)
	}
	// With under a second of samples, the speed and the time left are unknown and not drawn.
	m.running.samples = m.running.samples[1:]
	if line := m.transferLine(100); strings.Contains(line, "/s") || strings.Contains(line, "~") {
		t.Errorf("unknown speed drawn: %q", line)
	}
}

// TestSpeedLeavesOutWhatAResumedFileHeld: a file resumed at 540 MiB reports that as done at once; the speed counts
// only what moves after it.
func TestSpeedLeavesOutWhatAResumedFileHeld(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := transferModel()
	m.busy = true
	m.running = runningJob{job: job{id: 3, name: "video.mp4", dest: "Work/"}}
	const total = 1400 << 20
	for _, s := range []struct {
		after time.Duration
		p     Progress
	}{
		{0, Progress{Total: total}},
		{200 * time.Millisecond, Progress{Done: 540 << 20, Total: total}},
		{1200 * time.Millisecond, Progress{Done: 552 << 20, Moved: 12 << 20, Total: total}},
	} {
		m, _ = update(t, m, jobProgressMsg{id: 3, progress: s.p, at: testClock.Add(s.after)})
	}
	if speed, ok := m.running.speed(); !ok || speed > 11<<20 || speed < 9<<20 {
		t.Fatalf("speed %.0f, %v; want about 10 MiB/s", speed, ok)
	}
	if line := m.transferLine(100); !strings.Contains(line, "10.0 MiB/s") || !strings.Contains(line, "39%") {
		t.Fatalf("line %q", line)
	}
}

func TestStopShowsResumeLineAndQueueGoesOn(t *testing.T) {
	m := runningModel()
	ctx, cancel := context.WithCancel(context.Background())
	m.running.cancel = cancel
	m, _ = update(t, m, text("x"))
	if ctx.Err() == nil || !m.running.stopping {
		t.Fatal("x did not cancel the job")
	}
	if !strings.Contains(m.statusRow(100), "Stopping video.mp4…") {
		t.Fatalf("status %q", m.statusRow(100))
	}
	m, _ = update(t, m, jobDoneMsg{id: 1, progress: m.running.progress, err: context.Canceled})
	if m.message != "Stopped video.mp4 · Copy it again to resume at 38%" {
		t.Fatalf("message %q", m.message)
	}
	if !m.busy || m.running.name != "report.pdf" {
		t.Fatalf("the queue did not go on: %v", queued(m))
	}
	if !strings.Contains(m.statusRow(100), "Stopped video.mp4") {
		t.Fatal("the stop message is not shown over the next job")
	}
	m.now = func() time.Time { return testClock.Add(messageHold + time.Second) }
	if !strings.Contains(stripANSI(m.statusRow(100)), "▶ report.pdf") {
		t.Fatalf("after the hold the status is %q", m.statusRow(100))
	}
}

func TestFailedJobDoesNotStopTheQueue(t *testing.T) {
	m := runningModel()
	m, _ = update(t, m, jobDoneMsg{id: 1, err: errors.New("boom")})
	if m.message != "Could not copy video.mp4: boom" || !m.busy || m.running.name != "report.pdf" {
		t.Fatalf("message %q, queue %v", m.message, queued(m))
	}
	// A stale message from the old job changes nothing.
	m, _ = update(t, m, jobProgressMsg{id: 1, progress: Progress{Done: 5, Total: 5}})
	if m.running.progress.Done != 0 {
		t.Fatal("a finished job's progress reached the running one")
	}
}

func TestQueueOrderAndQueuedCount(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := transferModel()
	m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true, "c.txt": true}
	m, _ = update(t, m, key(tea.KeyF5))
	m.message = ""
	if got := strings.Join(queued(m), ","); got != "a.txt,b.txt,c.txt" || !strings.Contains(m.transferLine(100), "2 queued") {
		t.Fatalf("queue %s, line %q", got, m.transferLine(100))
	}
	m, _ = update(t, m, jobDoneMsg{id: m.running.id})
	m.message = ""
	if got := strings.Join(queued(m), ","); got != "b.txt,c.txt" || !strings.Contains(m.transferLine(100), "1 queued") {
		t.Fatalf("queue %s, line %q", got, m.transferLine(100))
	}
	// While the destination is listed again after a job, F5 waits for the listing; then it adds to the queue.
	m = cursorOn(t, m, "photos")
	m, _ = update(t, m, key(tea.KeyF5))
	if m.message != "Wait for the other pane to load" || len(m.queue) != 1 {
		t.Fatalf("F5 during the reload: %q %v", m.message, queued(m))
	}
	m, _ = update(t, m, listResult{pane: 1, serial: m.panes[1].serial, items: m.panes[1].items})
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "b.txt,c.txt,photos" {
		t.Fatalf("queue %s", got)
	}
}

func conflictModel(t *testing.T) model {
	t.Helper()
	m := transferModel()
	m.panes[1].items = sortedItems(append(m.panes[1].items, Item{Name: "A.TXT"}, Item{Name: "photos", Dir: true}))
	m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if m.dlg.kind != conflictDialog || m.busy {
		t.Fatalf("no conflict dialog: %q", m.message)
	}
	return m
}

func TestConflictChoices(t *testing.T) {
	m := conflictModel(t)
	if m.dlg.title != "1 file already exists in My files/" || m.dlg.body != "a.txt" ||
		!strings.HasSuffix(m.dlg.help, "Your choice applies to the file.") {
		t.Fatalf("dialog %+v", m.dlg)
	}
	if strings.Join(m.dlg.options, ",") != "Replace,Keep both,Skip,Cancel" || m.dlg.choice != 1 {
		t.Fatalf("options %v, choice %d", m.dlg.options, m.dlg.choice)
	}
	for _, tc := range []struct {
		keys    []tea.KeyPressMsg
		message string
		queue   string
		replace bool
		rename  bool
	}{
		{[]tea.KeyPressMsg{key(tea.KeyLeft), key(tea.KeyEnter)}, "Replace · Save a new version", "a.txt,b.txt", true, false},
		{[]tea.KeyPressMsg{key(tea.KeyEnter)}, "Keep both · Assign a new name", "a.txt,b.txt", false, true},
		{[]tea.KeyPressMsg{key(tea.KeyRight), key(tea.KeyEnter)}, "Skip the file", "b.txt", false, false},
		{[]tea.KeyPressMsg{key(tea.KeyEscape)}, "Copy canceled", "", false, false},
	} {
		t.Run(tc.message, func(t *testing.T) {
			m := conflictModel(t)
			for _, k := range tc.keys {
				m, _ = update(t, m, k)
			}
			if m.dlg.kind != noDialog || m.message != tc.message || strings.Join(queued(m), ",") != tc.queue {
				t.Fatalf("message %q, queue %v", m.message, queued(m))
			}
			// The choice reaches the listed conflict, a.txt, alone; b.txt keeps no choice, so a name taken meanwhile
			// ends as a conflict.
			jobs := append([]job{m.running.job}, m.queue...)
			for _, j := range jobs[:len(queued(m))] {
				replace, rename := tc.replace, tc.rename
				if j.name != "a.txt" {
					replace, rename = false, false
				}
				if j.transfer.Replace != replace || j.transfer.Rename != rename {
					t.Errorf("%s: replace %v rename %v", j.name, j.transfer.Replace, j.transfer.Rename)
				}
			}
			if tc.queue == "" && len(m.panes[0].marks) != 2 {
				t.Errorf("Cancel dropped the marks")
			}
		})
	}

	// A folder among the conflicts makes them items, and the choice reaches the files in it.
	m = transferModel()
	m.panes[1].items = append(m.panes[1].items, Item{Name: "photos", Dir: true}, Item{Name: "c.txt"})
	m.panes[0].marks = map[string]bool{"photos": true, "c.txt": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if m.dlg.title != "2 items already exist in My files/" ||
		!strings.HasSuffix(m.dlg.help, "Your choice applies to both items and every file in them.") {
		t.Fatalf("folder dialog %+v", m.dlg)
	}
	m, _ = update(t, m, key(tea.KeyRight))
	m, _ = update(t, m, key(tea.KeyEnter))
	if m.message != "Skip both items" || m.busy {
		t.Fatalf("skip: %q %v", m.message, queued(m))
	}
}

func TestDownloadConflictOffersReplaceSkipCancel(t *testing.T) {
	m := transferModel()
	m.local = fakeLocal{exists: map[string]bool{"/tmp/start/zeta.txt": true, "/tmp/start/Alpha": true}}
	m.active = 1
	m.panes[1].marks = map[string]bool{"zeta.txt": true, "Alpha": true, "folder": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if m.dlg.kind != conflictDialog || strings.Join(m.dlg.options, ",") != "Replace,Skip,Cancel" ||
		m.dlg.title != "2 items already exist in start/" || !strings.HasPrefix(m.dlg.help, "Replace overwrites the local copies.") {
		t.Fatalf("dialog %+v", m.dlg)
	}
	m, _ = update(t, m, key(tea.KeyUp))
	m, _ = update(t, m, key(tea.KeyEnter))
	if m.message != "Replace · Overwrite the local copies" || len(queued(m)) != 3 {
		t.Fatalf("message %q, queue %v", m.message, queued(m))
	}
	for _, j := range append([]job{m.running.job}, m.queue...) {
		if want := j.name != "folder"; j.transfer.Replace != want || j.transfer.Rename {
			t.Errorf("%s: replace %v rename %v", j.name, j.transfer.Replace, j.transfer.Rename)
		}
	}
}

func TestQuitDialog(t *testing.T) {
	m := runningModel()
	ctx, cancel := context.WithCancel(context.Background())
	m.running.cancel = cancel
	m, _ = update(t, m, key(tea.KeyF10))
	if m.dlg.kind != quitDialog || m.dlg.title != "Stop the upload and quit?" ||
		m.dlg.body != "video.mp4 is 38% complete. Copy it again to resume. Nothing runs after you quit." ||
		m.dlg.options[m.dlg.choice] != "Keep working" {
		t.Fatalf("quit dialog %+v", m.dlg)
	}
	m, cmd := update(t, m, key(tea.KeyEnter))
	if m.dlg.kind != noDialog || m.quit || cmd != nil || ctx.Err() != nil {
		t.Fatal("Keep working did not keep working")
	}
	m, _ = update(t, m, text("q"))
	m, _ = update(t, m, key(tea.KeyLeft))
	m, cmd = update(t, m, key(tea.KeyEnter))
	if !m.quitting || ctx.Err() == nil || cmd == nil || m.quit || len(m.queue) != 0 {
		t.Fatalf("Stop and quit: quitting %v, canceled %v, queue %v", m.quitting, ctx.Err(), m.queue)
	}
	if !strings.Contains(m.statusRow(100), "Stopping video.mp4") {
		t.Fatalf("status %q", m.statusRow(100))
	}
	m, cmd = update(t, m, jobDoneMsg{id: 1, err: context.Canceled})
	if !m.quit || cmd == nil || m.busy {
		t.Fatal("the stopped job did not end the program")
	}

	// A job that does not stop is left after quitWait.
	m = runningModel()
	m, _ = update(t, m, text("q"))
	m, _ = update(t, m, key(tea.KeyLeft))
	m, _ = update(t, m, key(tea.KeyEnter))
	m, _ = update(t, m, quitTimeoutMsg{})
	if !m.quit {
		t.Fatal("the wait for the job is not bounded")
	}
}

func TestCtrlCTwice(t *testing.T) {
	m := runningModel()
	ctx, cancel := context.WithCancel(context.Background())
	m.running.cancel = cancel
	m, _ = update(t, m, ctrlC())
	if m.dlg.kind != quitDialog || ctx.Err() != nil {
		t.Fatal("the first Ctrl-C did not ask")
	}
	m, _ = update(t, m, ctrlC())
	if !m.quitting || ctx.Err() == nil || m.dlg.kind != noDialog {
		t.Fatal("the second Ctrl-C did not stop the job")
	}
	m, _ = update(t, m, jobDoneMsg{id: 1, err: context.Canceled})
	if !m.quit {
		t.Fatal("the program did not end")
	}

	m = transferModel()
	m, cmd := update(t, m, ctrlC())
	if !m.quit || cmd == nil {
		t.Fatal("Ctrl-C with nothing running did not quit")
	}
}

func TestHostileNamesInTransferLineAndDialogs(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	hostile := "bad\x1b[31m\u202e\x9b" + strings.Repeat("界", 40) + ".mp4"
	m := runningModel()
	m.running.name = hostile
	m.running.dest = "dest\x1b]0;x\x07/"
	m.panes[1].items = append(m.panes[1].items, Item{Name: hostile})
	m.panes[0].items = append(m.panes[0].items, Item{Name: hostile, Size: 5})
	check := func(view string, width int) {
		t.Helper()
		plain := strings.ReplaceAll(strings.ReplaceAll(view, "\x1b[7m", ""), "\x1b[m", "")
		if strings.ContainsAny(plain, "\x1b\u202e\u009b\x07") {
			t.Fatalf("hostile text reached the view: %q", view)
		}
		for i, line := range strings.Split(stripANSI(view), "\n") {
			if w := lipgloss.Width(line); w != width {
				t.Fatalf("line %d is %d cells, want %d: %q", i+1, w, width, line)
			}
		}
	}
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}} {
		m.width, m.height = size.width, size.height
		line := m.transferLine(size.width)
		if !strings.Contains(line, "….mp4") {
			t.Fatalf("the long name is not shortened keeping its extension: %q", line)
		}
		check(m.View().Content, size.width)
		q, _ := update(t, m, text("q"))
		check(q.View().Content, size.width)
		c := m
		c.busy, c.queue = false, nil
		c.panes[0].marks = map[string]bool{hostile: true}
		c, _ = update(t, c, key(tea.KeyF5))
		if c.dlg.kind != conflictDialog {
			t.Fatal("no conflict dialog for the hostile name")
		}
		check(c.View().Content, size.width)
		d, _ := update(t, m, jobDoneMsg{id: 1, err: errors.New(hostile)})
		check(d.View().Content, size.width)
	}
}

// TestHelpListsTheKeysOffTheBar: the keys the function-key bar does not show are in the help.
// TestHelpListsTheKeysOffTheBar: the keys the function-key bar does not show are in the help, whole, at every
// supported size, with the way back.
func TestHelpListsTheKeysOffTheBar(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	for _, size := range []struct{ width, height int }{{100, 30}, {60, 20}, {40, 10}} {
		m := transferModel()
		m.width, m.height = size.width, size.height
		m = press(m, tea.Key{Code: tea.KeyF1})
		help := m.View().Content
		for _, want := range []string{"↑ ↓ PgUp PgDn Home End move", "/ search", "Enter / → open", "Backspace / ← parent",
			"Space / Insert mark", "Mouse click / wheel", "F2 / g Places", "F5 / c upload or download",
			"Tab switch pane", "F6 / m move a drive item", "x stop the running copy", "Ctrl-R reload",
			"F7 / n new folder", "F10 / q / Ctrl-C quit", "Shift-F6 / r rename (drive)",
			"F8 / Delete / d Trash (drive)", "Press Esc, F1 or ? to return."} {
			if !strings.Contains(help, want) {
				t.Errorf("%dx%d: the help lacks %q:\n%s", size.width, size.height, want, help)
			}
		}
		assertViewDimensions(t, m.View(), size.width, size.height)
		m.cancel()
	}
}

func TestReporterNeverBlocksAndThrottles(t *testing.T) {
	events := make(chan tea.Msg, 1)
	now := testClock
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	report := reporter(events, 7, clock)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			mu.Lock()
			now = now.Add(time.Second)
			mu.Unlock()
			report(Progress{Done: int64(i)})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reporter blocked on a full channel")
	}
	msg := (<-events).(jobProgressMsg)
	if msg.id != 7 || msg.progress.Done != 0 {
		t.Fatalf("first message %+v", msg)
	}
	report(Progress{Done: 1})
	select {
	case <-events:
		t.Fatal("a report within progressEvery was sent")
	default:
	}
}

func TestCopyEventsSumFilesFromSeveralGoroutines(t *testing.T) {
	var last Progress
	var mu sync.Mutex
	ev := &copyEvents{report: func(p Progress) { mu.Lock(); last = p; mu.Unlock() }}
	ev.Planned(4, 400)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f := ev.FileStarted("f", 100)
			for done := int64(10); done <= 100; done += 10 {
				f.Progress(done)
			}
			f.Finished()
		}()
	}
	wg.Wait()
	ev.Renamed("a", "b")
	ev.Failed("c", errors.New("x"))
	if last.Done != 400 || last.Moved != 360 || last.Total != 400 || last.Files != 4 || last.Renamed != 1 ||
		last.Failed != 1 {
		t.Fatalf("progress %+v", last)
	}
	if p := ev.file(nil, "x (1).txt", "x.txt"); p.Renamed != 1 || p.Name != "x (1).txt" || p.Files != 4 {
		t.Fatalf("file %+v", p)
	}
	if p := ev.file(nil, "x.txt", "x.txt"); p.Renamed != 1 || p.Name != "" {
		t.Fatalf("file with its own name %+v", p)
	}
	if p := ev.file(errors.New("x"), "x (1).txt", "x.txt"); p.Name != "" {
		t.Fatalf("failed file %+v", p)
	}
}

// TestF5WaitsForTheSourcePaneToLoad: right after Enter or Ctrl-R the pane still holds the old listing, whose names
// may not be in the place it now shows, so F5 copies nothing until the listing comes.
func TestF5WaitsForTheSourcePaneToLoad(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []tea.KeyPressMsg
	}{
		{"Enter then F5", []tea.KeyPressMsg{key(tea.KeyEnter), key(tea.KeyF5)}},
		{"Ctrl-R then F5", []tea.KeyPressMsg{tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}), key(tea.KeyF5)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := cursorOn(t, transferModel(), "photos")
			d := m.drive.(*fakeDrive)
			var cmd tea.Cmd
			for _, k := range tc.keys {
				m, cmd = update(t, m, k)
			}
			if m.busy || len(m.queue) != 0 || m.message != "Wait for this pane to load" {
				t.Fatalf("queue %v, message %q", queued(m), m.message)
			}
			for _, msg := range runCmds(cmd) {
				if _, ok := msg.(jobDoneMsg); ok {
					t.Fatal("a job ran")
				}
			}
			if len(d.copies) != 0 {
				t.Fatalf("Copy was called: %+v", d.copies)
			}
		})
	}
}

func TestAlreadyQueuedItemsAreNotQueuedTwice(t *testing.T) {
	m := cursorOn(t, transferModel(), "a.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "a.txt" || m.message != "Already in the queue: a.txt" {
		t.Fatalf("queue %s, message %q", got, m.message)
	}
	m = cursorOn(t, m, "b.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true, "c.txt": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "a.txt,b.txt,c.txt" || m.message != "2 items already in the queue" {
		t.Fatalf("queue %s, message %q", got, m.message)
	}
	// Copying the same item the other way, or after it finished, is a new copy.
	m, _ = update(t, m, jobDoneMsg{id: m.running.id})
	m, _ = update(t, m, listResult{pane: 1, serial: m.panes[1].serial, items: m.panes[1].items})
	m = cursorOn(t, m, "a.txt")
	m, _ = update(t, m, key(tea.KeyF5))
	if got := strings.Join(queued(m), ","); got != "b.txt,c.txt,a.txt" {
		t.Fatalf("queue %s, message %q", got, m.message)
	}
}

func TestKeepBothShowsTheNameTheCopyGot(t *testing.T) {
	m := runningModel()
	m, _ = update(t, m, jobDoneMsg{id: 1, progress: Progress{Files: 1, Name: "video (1).mp4", Renamed: 1}})
	if m.message != "Copied video (1).mp4 → Work/ · 1 name changed" {
		t.Fatalf("message %q", m.message)
	}
}

func TestStopPressedAsTheJobFinishedSaysCopied(t *testing.T) {
	m := runningModel()
	m, _ = update(t, m, text("x"))
	m, _ = update(t, m, jobDoneMsg{id: 1, progress: Progress{Done: 10, Total: 10, Files: 1}})
	if m.message != "Copied video.mp4 → Work/" {
		t.Fatalf("message %q", m.message)
	}
	m = runningModel()
	m, _ = update(t, m, text("x"))
	m, _ = update(t, m, jobDoneMsg{id: 1, progress: m.running.progress, err: errors.New("the connection was cut")})
	if !strings.HasPrefix(m.message, "Stopped video.mp4 · Copy it again to resume at 38%") {
		t.Fatalf("message %q", m.message)
	}
}

func TestDownloadConflictUsesGetsLocalName(t *testing.T) {
	m := transferModel()
	m.local = fakeLocal{exists: map[string]bool{"/tmp/start/caf\u00e9.txt": true, "/tmp/start/.hidden": true}}
	m.active = 1
	m.panes[1].items = sortedItems([]Item{{Name: "cafe\u0301.txt"}, {Name: ".hidden"}})
	m.panes[1].marks = map[string]bool{"cafe\u0301.txt": true, ".hidden": true}
	m, _ = update(t, m, key(tea.KeyF5))
	if m.dlg.kind != conflictDialog || len(m.dlg.conflicts) != 1 || m.dlg.conflicts[0].Name != "cafe\u0301.txt" {
		t.Fatalf("dialog %+v", m.dlg)
	}
}

func TestPlainRefusalReachesTheStatusLine(t *testing.T) {
	_, err := files.LocalName(".hidden")
	m := runningModel()
	m, _ = update(t, m, jobDoneMsg{id: 1, err: err})
	if !strings.HasPrefix(m.message, "Could not copy video.mp4: the file's name on the server, .hidden, starts with a dot") ||
		strings.Contains(m.message, "selfcloud") {
		t.Fatalf("message %q", m.message)
	}
}

func TestFailedListingClearsTheMarks(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	m := transferModel()
	m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true}
	m, _ = update(t, m, tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	m, _ = update(t, m, listResult{pane: 0, serial: m.panes[0].serial, err: errors.New("gone")})
	if len(m.panes[0].marks) != 0 || strings.Contains(m.View().Content, "marked") {
		t.Fatalf("marks %v after a failed listing", m.panes[0].marks)
	}
}

func TestDialogsFitTheSmallestScreen(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("NO_COLOR", "1")
	m := runningModel()
	m.busy, m.queue = false, nil
	m.width, m.height = 40, 10
	m.panes[0].marks = map[string]bool{"report.pdf": true, "video.mp4": true}
	m, _ = update(t, m, key(tea.KeyF5))
	checkGolden(t, "conflict-40x10", m)
	for _, button := range []string{"[Replace]", "[Keep both]", "[Skip]", "[Cancel]"} {
		if !strings.Contains(m.View().Content, button) {
			t.Errorf("the 40x10 conflict dialog lacks %s", button)
		}
	}
	q, _ := update(t, runningModel(), text("q"))
	q.width, q.height = 40, 10
	checkGolden(t, "quit-40x10", q)
	for _, button := range []string{"[Stop and quit]", "[Keep working]"} {
		if !strings.Contains(q.View().Content, button) {
			t.Errorf("the 40x10 quit dialog lacks %s", button)
		}
	}
	in := inputGoldenModel(t)
	in.width, in.height = 40, 10
	checkGolden(t, "input-40x10", in)
	cf := confirmGoldenModel(t)
	cf.width, cf.height = 40, 10
	checkGolden(t, "confirm-40x10", cf)
	// The input and confirm boxes leave the status row free: it says why a name is refused.
	for _, d := range []dialog{in.dlg, cf.dlg} {
		if h := lipgloss.Height(d.render(40, 10)); h > 7 {
			t.Errorf("a %v box is %d rows at 40x10, which covers the status row", d.kind, h)
		}
	}
	// Every dialog at every size keeps its buttons.
	for _, d := range []dialog{m.dlg, q.dlg, in.dlg, cf.dlg} {
		for _, size := range []struct{ width, height int }{{40, 10}, {60, 20}, {100, 30}, {40, 6}} {
			box := d.render(size.width, size.height)
			if !strings.Contains(box, d.options[len(d.options)-1]) {
				t.Errorf("%dx%d: no last button in %q", size.width, size.height, box)
			}
			if size.height >= 10 && lipgloss.Height(box) > size.height {
				t.Errorf("%dx%d: the box is %d rows", size.width, size.height, lipgloss.Height(box))
			}
		}
	}
}
