// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/files"
)

// renameFixture lists one drive file or folder and returns it, plus a local directory that already holds two names.
func renameFixture(t *testing.T, d drive, folder string, dir bool) (Item, string) {
	t.Helper()
	local := t.TempDir()
	if dir {
		writeFile(t, filepath.Join(local, "src", "A", "f.txt"), []byte("drive"))
		liveUpload(t, d, folder, "/", filepath.Join(local, "src", "A"), true)
		return liveItem(t, liveItems(t, d, folder, "/"), "A"), t.TempDir()
	}
	writeFile(t, filepath.Join(local, "a.txt"), []byte("drive"))
	liveUpload(t, d, folder, "/", filepath.Join(local, "a.txt"), false)
	return liveItem(t, liveItems(t, d, folder, "/"), "a.txt"), t.TempDir()
}

func noParts(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, _ os.DirEntry, _ error) error {
			if strings.HasSuffix(p, ".part") {
				t.Errorf("part file left: %s", p)
			}
			return nil
		})
	}
}

func mustRead(t *testing.T, p, want string) {
	t.Helper()
	if got, err := os.ReadFile(p); err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", p, got, err, want)
	}
}

// TestDriveReplaceOfARenamedFileFails: the user's Replace was for the listed name; a node renamed since must not
// overwrite another local file.
func TestDriveReplaceOfARenamedFileFails(t *testing.T) {
	for _, byPath := range []bool{false, true} {
		name := "by id"
		if byPath {
			name = "by path"
		}
		t.Run(name, func(t *testing.T) {
			d, folder, _, _ := liveDrive(t)
			item, dest := renameFixture(t, d, folder, false)
			newName, local, want := "b.txt", "b.txt", "b.txt is the owner's"
			if byPath {
				// The path still finds the node, by the server's name key.
				newName, local = "A.txt", "A.txt"
			}
			writeFile(t, filepath.Join(dest, "a.txt"), []byte("a is the owner's"))
			writeFile(t, filepath.Join(dest, local), []byte(want))
			if err := d.Rename(context.Background(), item.ID, newName); err != nil {
				t.Fatal(err)
			}
			tr := Transfer{Local: dest, Size: item.Size, Replace: true, Name: "a.txt", GuardID: item.ID}
			if byPath {
				tr.SpaceID, tr.Remote = folder, "/a.txt"
			} else {
				tr.ID = item.ID
			}
			_, err := d.Copy(context.Background(), tr, nil)
			if err == nil || !strings.Contains(err.Error(), "a.txt was renamed on the drive to "+newName+"; list again") {
				t.Fatalf("Replace of a renamed file: %v", err)
			}
			mustRead(t, filepath.Join(dest, local), want)
			mustRead(t, filepath.Join(dest, "a.txt"), "a is the owner's")
			noParts(t, dest)
		})
	}
}

func TestDriveReplaceOfARenamedFolderFails(t *testing.T) {
	for _, byPath := range []bool{false, true} {
		name := "by id"
		if byPath {
			name = "by path"
		}
		t.Run(name, func(t *testing.T) {
			d, folder, _, _ := liveDrive(t)
			item, dest := renameFixture(t, d, folder, true)
			newName := "B"
			if byPath {
				newName = "a" // the path /A still finds it by name key
			}
			writeFile(t, filepath.Join(dest, newName, "keep.txt"), []byte("mine"))
			writeFile(t, filepath.Join(dest, "A", "f.txt"), []byte("mine too"))
			if err := d.Rename(context.Background(), item.ID, newName); err != nil {
				t.Fatal(err)
			}
			tr := Transfer{Dir: true, Local: dest, Replace: true, Name: "A", GuardID: item.ID}
			if byPath {
				tr.SpaceID, tr.Remote = folder, "/A"
			} else {
				tr.ID = item.ID
			}
			_, err := d.Copy(context.Background(), tr, nil)
			if err == nil || !strings.Contains(err.Error(), "A was renamed on the drive to "+newName+"; list again") {
				t.Fatalf("Replace of a renamed folder: %v", err)
			}
			mustRead(t, filepath.Join(dest, newName, "keep.txt"), "mine")
			mustRead(t, filepath.Join(dest, "A", "f.txt"), "mine too")
			if _, err := os.Stat(filepath.Join(dest, newName, "f.txt")); err == nil {
				t.Fatal("the renamed folder was merged into the local one")
			}
			noParts(t, dest)
		})
	}
}

// TestDriveMoveOfARenamedItemStaysOnTheDrive: Fetch fails before any write, so the runner never reaches the Trash.
func TestDriveMoveOfARenamedItemStaysOnTheDrive(t *testing.T) {
	for _, dir := range []bool{false, true} {
		d, folder, _, _ := liveDrive(t)
		item, dest := renameFixture(t, d, folder, dir)
		listed, now := "a.txt", "b.txt"
		if dir {
			listed, now = "A", "B"
		}
		if err := d.Rename(context.Background(), item.ID, now); err != nil {
			t.Fatal(err)
		}
		tr := Transfer{Dir: dir, SpaceID: folder, Remote: "/" + listed, Local: dest, Move: true, ID: item.ID, Name: listed}
		if _, err := d.Fetch(context.Background(), tr, nil); err == nil {
			t.Fatalf("dir=%v: Fetch of a renamed item succeeded", dir)
		}
		if ents, _ := os.ReadDir(dest); len(ents) != 0 {
			t.Fatalf("dir=%v: Fetch wrote %d entries", dir, len(ents))
		}
		liveItem(t, liveItems(t, d, folder, "/"), now)
	}
}

// TestDriveReplaceKeepsWorkingWhenTheNameIsUnchanged: the guard does not touch an honest Replace or a plain copy.
func TestDriveReplaceKeepsWorkingWhenTheNameIsUnchanged(t *testing.T) {
	for _, dir := range []bool{false, true} {
		d, folder, _, _ := liveDrive(t)
		item, dest := renameFixture(t, d, folder, dir)
		p, plain := filepath.Join(dest, "a.txt"), "a.txt"
		if dir {
			p, plain = filepath.Join(dest, "A", "f.txt"), "A"
		}
		writeFile(t, p, []byte("old"))
		tr := Transfer{Dir: dir, Local: dest, Replace: true, Name: item.Name, ID: item.ID, GuardID: item.ID}
		if _, err := d.Copy(context.Background(), tr, nil); err != nil {
			t.Fatalf("dir=%v Replace: %v", dir, err)
		}
		mustRead(t, p, "drive")
		fresh := t.TempDir()
		tr = Transfer{Dir: dir, SpaceID: folder, Remote: "/" + plain, Local: fresh, Name: item.Name}
		if _, err := d.Copy(context.Background(), tr, nil); err != nil {
			t.Fatalf("dir=%v plain copy: %v", dir, err)
		}
		if _, err := os.Stat(filepath.Join(fresh, plain)); err != nil {
			t.Fatalf("dir=%v plain copy wrote nothing: %v", dir, err)
		}
	}
}

// TestTransferOfCarriesTheListedName: a download or move remembers the listed name; an upload carries none.
func TestTransferOfCarriesTheListedName(t *testing.T) {
	var m model
	m.panes[0] = pane{spaceID: "f", path: "/"}
	m.panes[1] = pane{local: true, path: "/tmp"}
	for _, move := range []bool{false, true} {
		if got := m.transferOf(Item{Name: "a.txt", ID: "n1"}, 0, move); got.Name != "a.txt" {
			t.Fatalf("move=%v: Name = %q", move, got.Name)
		}
	}
	if got := m.transferOf(Item{Name: "a.txt"}, 1, false); got.Name != "" {
		t.Fatalf("upload Name = %q", got.Name)
	}
	_ = files.ErrRenamed
}
