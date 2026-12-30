// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/files"
)

// driveDriveModel is two drive panes of one account: the active one in /src with two files, the other in /dst.
func driveDriveModel() model {
	m := testModel()
	m.panes[0] = pane{spaceID: "drive", spaceName: "My files", path: "/src", loaded: true,
		items: sortedItems([]Item{{ID: "1", Name: "a.txt", Size: 10}, {ID: "2", Name: "b.txt", Size: 20}}),
		marks: map[string]bool{}}
	m.panes[1] = pane{spaceID: "drive", spaceName: "My files", path: "/dst", loaded: true, marks: map[string]bool{}}
	m.active = 0
	return m
}

// moveDownloadModel is a drive pane over a local pane, with one file on the drive.
func moveDownloadModel() model {
	m := testModel()
	m.drive.(*fakeDrive).fetchRes.VerifiedETag = `"v1"`
	m.active = 1
	m.panes[1].items = sortedItems([]Item{{ID: "z", Name: "zeta.txt", Size: 10}})
	m.panes[1].marks = map[string]bool{}
	return m
}

func runOrganise(t *testing.T, cmd tea.Cmd) organiseDone {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	for _, msg := range runCmds(cmd) {
		if done, ok := msg.(organiseDone); ok {
			return done
		}
	}
	t.Fatal("no organiseDone")
	return organiseDone{}
}

func runJob(t *testing.T, m model, cmd tea.Cmd) jobDoneMsg {
	t.Helper()
	var done jobDoneMsg
	for _, msg := range runCmds(cmd) {
		switch msg := msg.(type) {
		case jobDoneMsg:
			done = msg
		case jobProgressMsg:
			m, _ = update(t, m, msg)
		}
	}
	return done
}

func TestMoveKeyRefusesWhatItCannotMove(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*model)
		want  string
	}{
		{"places", func(m *model) { m.panes[0].places = true }, "Choose a folder first"},
		{"local to drive", func(*model) {}, "The TUI does not delete local files: use F5 to copy"},
		{"local to local", func(m *model) { m.panes[1].local = true }, "Use your file manager to move between local folders"},
		{"source not loaded", func(m *model) {
			m.panes[0].local, m.panes[0].spaceID, m.panes[0].path = false, "drive", "/src"
			m.panes[0].loaded = false
		}, "Wait for this pane to load"},
		{"no drive folder", func(m *model) {
			m.panes[0].local, m.panes[0].spaceID, m.panes[0].path = false, "drive", "/src"
			m.panes[1].spaceID = ""
		}, "Open a folder in the other pane first"},
		{"destination not loaded", func(m *model) {
			m.panes[0].local, m.panes[0].spaceID, m.panes[0].path = false, "drive", "/src"
			m.panes[1].loaded = false
		}, "Wait for the other pane to load"},
		{"same folder", func(m *model) {
			m.panes[0].local, m.panes[0].spaceID, m.panes[0].path = false, "drive", "/src"
			m.panes[1].spaceID, m.panes[1].path = "drive", "/src"
		}, "Choose another folder in the other pane"},
		{"nothing chosen", func(m *model) {
			m.panes[0] = pane{spaceID: "drive", path: "/src", loaded: true, marks: map[string]bool{}}
		}, "Choose a file or folder to move"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := transferModel()
			m.active = 0
			tc.setup(&m)
			m, cmd := update(t, m, key(tea.KeyF6))
			d := m.drive.(*fakeDrive)
			if cmd != nil || m.busy || len(m.queue) != 0 || len(d.moves) != 0 || m.message != tc.want {
				t.Fatalf("command %v, busy %v, queue %v, moves %v, message %q", cmd != nil, m.busy,
					len(m.queue), d.moves, m.message)
			}
		})
	}
}

func TestF6AndMMoveDriveItemsWithTheServerMove(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  tea.Msg
	}{
		{"F6", key(tea.KeyF6)},
		{"m", text("m")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := driveDriveModel()
			m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true}
			m, cmd := update(t, m, tc.msg)
			done := runOrganise(t, cmd)
			d := m.drive.(*fakeDrive)
			want := []moveCall{{id: "1", spaceID: "drive", dir: "/dst", on: string(files.ConflictFail)},
				{id: "2", spaceID: "drive", dir: "/dst", on: string(files.ConflictFail)}}
			if len(d.moves) != len(want) || d.moves[0] != want[0] || d.moves[1] != want[1] {
				t.Fatalf("moves %+v, want %+v", d.moves, want)
			}
			if done.text != "Moved 2 items to dst/" {
				t.Fatalf("text %q", done.text)
			}
			srcSerial, dstSerial := m.panes[0].serial, m.panes[1].serial
			m, _ = update(t, m, done)
			if m.message != done.text || len(m.panes[0].marks) != 0 {
				t.Fatalf("after the move: message %q, marks %v", m.message, m.panes[0].marks)
			}
			if m.panes[0].serial != srcSerial+1 || m.panes[1].serial != dstSerial+1 {
				t.Fatalf("reloads: source %d, destination %d", m.panes[0].serial, m.panes[1].serial)
			}
		})
	}
}

func TestDriveMoveStopsAtTheFirstError(t *testing.T) {
	m := driveDriveModel()
	m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true}
	m.panes[0].items = append(m.panes[0].items, Item{ID: "3", Name: "c.txt"})
	m.panes[0].items = sortedItems(m.panes[0].items)
	m.panes[0].marks["c.txt"] = true
	d := m.drive.(*fakeDrive)
	d.moveErrs = map[string]error{"2": errors.New("name taken")}
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runOrganise(t, cmd)
	if len(d.moves) != 2 || d.moves[0].id != "1" || d.moves[1].id != "2" {
		t.Fatalf("moves %+v", d.moves)
	}
	if done.text != "Moved 1 of 3: name taken" {
		t.Fatalf("text %q", done.text)
	}
	m, _ = update(t, m, done)
	if m.message != done.text || len(m.panes[0].marks) != 3 {
		t.Fatalf("after the error: message %q, marks %v", m.message, m.panes[0].marks)
	}
	if m.panes[0].serial != 1 || m.panes[1].serial != 1 {
		t.Fatalf("reloads: source %d, destination %d", m.panes[0].serial, m.panes[1].serial)
	}
}

func TestDriveMoveConflictUsesTheUploadChoice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		option    int
		wantText  string
		wantMoves []moveCall
	}{
		{"replace", 0, "Replace · Replace the item there",
			[]moveCall{{id: "1", spaceID: "drive", dir: "/dst", on: string(files.ConflictReplace)},
				{id: "2", spaceID: "drive", dir: "/dst", on: string(files.ConflictFail)}}},
		{"keep both", 1, "Keep both · Assign a new name",
			[]moveCall{{id: "1", spaceID: "drive", dir: "/dst", on: string(files.ConflictRename)},
				{id: "2", spaceID: "drive", dir: "/dst", on: string(files.ConflictFail)}}},
		{"skip", 2, "Skip the file",
			[]moveCall{{id: "2", spaceID: "drive", dir: "/dst", on: string(files.ConflictFail)}}},
		{"cancel", 3, "Move canceled", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := driveDriveModel()
			m.panes[1].items = sortedItems([]Item{{ID: "9", Name: "a.txt"}})
			m.panes[0].marks = map[string]bool{"a.txt": true, "b.txt": true}
			m, cmd := update(t, m, key(tea.KeyF6))
			if cmd != nil || m.dlg.kind != conflictDialog || !m.dlg.move {
				t.Fatalf("dialog %+v", m.dlg)
			}
			if got := strings.Join(m.dlg.options, ","); got != "Replace,Keep both,Skip,Cancel" {
				t.Fatalf("options %s", got)
			}
			if !strings.Contains(m.dlg.help, "Replace replaces the item there") ||
				!strings.Contains(m.dlg.help, "Keep both lets the server rename the moved items") {
				t.Fatalf("help %q", m.dlg.help)
			}
			if len(m.dlg.conflicts) != 1 || m.dlg.conflicts[0].Name != "a.txt" {
				t.Fatalf("conflicts %+v", m.dlg.conflicts)
			}
			next, cmd := m.dialogChoose(tc.option)
			m = next.(model)
			done := organiseDone{}
			if cmd != nil {
				done = runOrganise(t, cmd)
			}
			d := m.drive.(*fakeDrive)
			if len(d.moves) != len(tc.wantMoves) {
				t.Fatalf("moves %+v, want %+v", d.moves, tc.wantMoves)
			}
			for i := range tc.wantMoves {
				if d.moves[i] != tc.wantMoves[i] {
					t.Fatalf("moves %+v, want %+v", d.moves, tc.wantMoves)
				}
			}
			if tc.wantMoves != nil && done.text == "" {
				t.Fatal("no result text")
			}
			if m.message != tc.wantText {
				t.Fatalf("message %q, want %q", m.message, tc.wantText)
			}
		})
	}
}

func TestDriveMoveListsOnlyThePanesStillAtThePlace(t *testing.T) {
	t.Run("destination changed", func(t *testing.T) {
		m := driveDriveModel()
		m.panes[0].marks = map[string]bool{"a.txt": true}
		m, cmd := update(t, m, key(tea.KeyF6))
		done := runOrganise(t, cmd)
		m.panes[1].path = "/elsewhere"
		m, _ = update(t, m, done)
		if m.panes[0].serial != 1 || m.panes[1].serial != 0 || len(m.panes[0].marks) != 0 {
			t.Fatalf("serials %d, %d; marks %v", m.panes[0].serial, m.panes[1].serial, m.panes[0].marks)
		}
	})
	t.Run("source changed", func(t *testing.T) {
		m := driveDriveModel()
		m.panes[0].marks = map[string]bool{"a.txt": true}
		m, cmd := update(t, m, key(tea.KeyF6))
		done := runOrganise(t, cmd)
		m.panes[0].path = "/elsewhere"
		m, _ = update(t, m, done)
		if m.panes[0].serial != 0 || m.panes[1].serial != 1 || len(m.panes[0].marks) != 1 {
			t.Fatalf("serials %d, %d; marks %v", m.panes[0].serial, m.panes[1].serial, m.panes[0].marks)
		}
	})
}

func TestDownloadMoveQueuesFetchThenTrash(t *testing.T) {
	m := moveDownloadModel()
	want := Transfer{SpaceID: "drive", Remote: "/zeta.txt", Local: "/tmp/start", Size: 10, Move: true, ID: "z", Name: "zeta.txt",
		GuardID: "z"}
	m, cmd := update(t, m, key(tea.KeyF6))
	if !m.busy || m.running.transfer != want || len(m.queue) != 0 {
		t.Fatalf("busy %v, transfer %+v, queue %v", m.busy, m.running.transfer, queued(m))
	}
	done := runJob(t, m, cmd)
	d := m.drive.(*fakeDrive)
	if len(d.fetches) != 1 || d.fetches[0] != want {
		t.Fatalf("fetches %+v", d.fetches)
	}
	if len(d.trashed) != 1 || d.trashed[0] != "z" {
		t.Fatalf("trashed %v", d.trashed)
	}
	srcSerial, dstSerial := m.panes[1].serial, m.panes[0].serial
	m, _ = update(t, m, done)
	if m.message != "Moved zeta.txt to start/" {
		t.Fatalf("message %q", m.message)
	}
	if m.panes[1].serial != srcSerial+1 || m.panes[0].serial != dstSerial+1 {
		t.Fatalf("reloads: source %d, destination %d", m.panes[1].serial, m.panes[0].serial)
	}
}

// moveWithLiveFetch downloads real bytes and lets the fake drive record or refuse the final Trash.
func moveWithLiveFetch(t *testing.T, dir bool) (model, files.Entry, string) {
	t.Helper()
	d, folder, _, _ := liveDrive(t)
	name, rel := "a.txt", "a.txt"
	if dir {
		name, rel = "photos", filepath.Join("photos", "a.txt")
	}
	src := t.TempDir()
	writeFile(t, filepath.Join(src, rel), []byte("original"))
	liveUpload(t, d, folder, "/", filepath.Join(src, name), dir)
	entry, err := files.Lookup(context.Background(), d.conn, folder, "/"+name)
	if err != nil || entry.ETag == "" {
		t.Fatalf("listing %q: etag %q, error %v", name, entry.ETag, err)
	}
	m := moveDownloadModel()
	t.Cleanup(m.cancel)
	m.drive.(*fakeDrive).liveFetch = d.Fetch
	m.panes[0].path = t.TempDir()
	m.panes[1].spaceID = folder
	m.panes[1].items = []Item{{ID: entry.ID, Name: name, Dir: dir, Size: entry.Size}}
	return m, entry, filepath.Join(m.panes[0].path, rel)
}

var moveItems = []struct {
	name string
	dir  bool
}{{"file", false}, {"folder", true}}

func TestMoveTrashCarriesVerifiedVersion(t *testing.T) {
	for _, tc := range moveItems {
		t.Run(tc.name, func(t *testing.T) {
			m, entry, _ := moveWithLiveFetch(t, tc.dir)
			d := m.drive.(*fakeDrive)
			m, cmd := update(t, m, key(tea.KeyF6))
			done := runJob(t, m, cmd)
			want := trashCall{entry.ID, entry.ETag}
			if len(d.trashCalls) != 1 || d.trashCalls[0] != want {
				t.Fatalf("Trash got %v, want %v", d.trashCalls, want)
			}
			if done.changed || done.err != nil || done.trashErr != nil || done.progress.VerifiedETag != entry.ETag {
				t.Fatalf("move result %+v", done)
			}
		})
	}
}

func TestMoveTrashRefusedAsChangedKeepsNode(t *testing.T) {
	for _, tc := range moveItems {
		t.Run(tc.name, func(t *testing.T) {
			m, entry, local := moveWithLiveFetch(t, tc.dir)
			d := m.drive.(*fakeDrive)
			d.trashErr = map[string]error{entry.ID: &client.APIError{
				Status: http.StatusPreconditionFailed, Code: "precondition_failed", Message: "the node changed",
			}}
			m, cmd := update(t, m, key(tea.KeyF6))
			done := runJob(t, m, cmd)
			if !done.changed || done.err != nil || done.trashErr != nil {
				t.Errorf("changed = %v, err = %v, trashErr = %v", done.changed, done.err, done.trashErr)
			}
			if len(d.trashCalls) != 1 || d.trashCalls[0] != (trashCall{entry.ID, entry.ETag}) || len(d.trashed) != 0 {
				t.Errorf("Trash calls %v, trashed %v", d.trashCalls, d.trashed)
			}
			m, _ = update(t, m, done)
			want := entry.Name
			if tc.dir {
				want += "/"
			}
			want += " changed on the drive during the move, so it stays on the drive"
			if m.busy || m.message != want {
				t.Errorf("busy %v, message %q", m.busy, m.message)
			}
			if got, err := os.ReadFile(local); err != nil || string(got) != "original" {
				t.Errorf("local copy = %q, error %v", got, err)
			}
		})
	}
}

func TestMoveTrashRequiresVerifiedVersion(t *testing.T) {
	m := moveDownloadModel()
	defer m.cancel()
	d := m.drive.(*fakeDrive)
	d.fetchRes.VerifiedETag = ""
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runJob(t, m, cmd)
	if !done.changed || len(d.trashCalls) != 0 {
		t.Fatalf("missing version: changed = %v, Trash calls = %v", done.changed, d.trashCalls)
	}
}

func TestDownloadMoveFetchFailureLeavesTheItemOnTheDrive(t *testing.T) {
	m := moveDownloadModel()
	d := m.drive.(*fakeDrive)
	d.fetchErr = errors.New("short read")
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runJob(t, m, cmd)
	if len(d.trashed) != 0 {
		t.Fatalf("trashed %v", d.trashed)
	}
	m, _ = update(t, m, done)
	if m.message != "Could not copy zeta.txt: short read It stays on the drive." {
		t.Fatalf("message %q", m.message)
	}
}

func TestDownloadMoveTrashFailureSaysTheFileStays(t *testing.T) {
	m := moveDownloadModel()
	d := m.drive.(*fakeDrive)
	d.trashErr = map[string]error{"z": errors.New("no")}
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runJob(t, m, cmd)
	m, _ = update(t, m, done)
	if m.message != "Copied zeta.txt to start/, but it stays on the drive: no" {
		t.Fatalf("message %q", m.message)
	}
}

func TestDownloadMoveWithAnotherVerifiedIDNeverTrashes(t *testing.T) {
	m := moveDownloadModel()
	d := m.drive.(*fakeDrive)
	d.fetchVerified = "another-node"
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runJob(t, m, cmd)
	if len(d.trashed) != 0 {
		t.Fatalf("trashed %v", d.trashed)
	}
	m, _ = update(t, m, done)
	if m.message != "zeta.txt changed on the drive during the move, so it stays on the drive" {
		t.Fatalf("message %q", m.message)
	}
}

func TestDownloadMoveChangedOnTheDriveSaysItOnce(t *testing.T) {
	m := moveDownloadModel()
	d := m.drive.(*fakeDrive)
	d.fetchErr = changedOnDrive(Transfer{Remote: "/zeta.txt"})
	m, cmd := update(t, m, key(tea.KeyF6))
	done := runJob(t, m, cmd)
	if len(d.trashed) != 0 {
		t.Fatalf("trashed %v", d.trashed)
	}
	m, _ = update(t, m, done)
	if m.message != "zeta.txt changed on the drive during the move, so it stays on the drive" {
		t.Fatalf("message %q", m.message)
	}
}

func TestStoppedDownloadMoveNeverTrashes(t *testing.T) {
	m := moveDownloadModel()
	m.listening = true
	d := m.drive.(*fakeDrive)
	d.fetchOpen, d.fetchGate = make(chan struct{}), make(chan struct{})
	m, cmd := update(t, m, key(tea.KeyF6))
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	<-d.fetchOpen
	m, _ = update(t, m, text("x"))
	close(d.fetchGate)
	m, _ = update(t, m, <-ch)
	if len(d.trashed) != 0 {
		t.Fatalf("trashed %v", d.trashed)
	}
	if m.message != "Stopped zeta.txt · Copy it again to resume" {
		t.Fatalf("message %q", m.message)
	}
}

func TestMoveIsNotQueuedTwiceAndRefusedWhileCopying(t *testing.T) {
	t.Run("already queued", func(t *testing.T) {
		m := moveDownloadModel()
		m, _ = update(t, m, key(tea.KeyF6))
		m, cmd := update(t, m, key(tea.KeyF6))
		if cmd != nil || len(m.queue) != 0 || m.message != "Already in the queue: zeta.txt" {
			t.Fatalf("command %v, queue %v, message %q", cmd != nil, m.queue, m.message)
		}
	})
	t.Run("copying", func(t *testing.T) {
		m := moveDownloadModel()
		m, _ = update(t, m, key(tea.KeyF5))
		if !m.busy || m.running.transfer.Move {
			t.Fatal("F5 did not queue a copy")
		}
		m, cmd := update(t, m, key(tea.KeyF6))
		if cmd != nil || len(m.queue) != 0 || m.message != "zeta.txt is being copied" {
			t.Fatalf("command %v, queue %v, message %q", cmd != nil, m.queue, m.message)
		}
	})
}
