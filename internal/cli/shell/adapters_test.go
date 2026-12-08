// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTransferWords(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	s.path = "/Docs"
	s.interactive = true
	for _, tc := range []struct {
		command string
		line    string
		want    []string
	}{
		{"put", "put a.txt", []string{"a.txt", "/Docs", "--folder", testFolder}},
		{"put", "put a.txt b.txt", []string{"a.txt", "/Docs", "--folder", testFolder, "--name=b.txt"}},
		{"get", "get -r Pics out", []string{"-r", "--folder", testFolder, "/Docs/Pics", "out"}},
		{"put", "put -r tree -v", []string{"--verbose", "-r", "tree", "/Docs", "--folder", testFolder}},
		{"put", "put -v -r tree", []string{"--verbose", "-r", "tree", "/Docs", "--folder", testFolder}},
		{"put", "put --bwlimit 1M file", []string{"--bwlimit", "1M", "file", "/Docs", "--folder", testFolder}},
		{"put", "put -r --bwlimit 1M dir", []string{"--bwlimit", "1M", "-r", "dir", "/Docs", "--folder", testFolder}},
		{"put", "put tree -r", []string{"-r", "tree", "/Docs", "--folder", testFolder}},
		{"get", "get -v -r Pics out", []string{"--verbose", "-r", "--folder", testFolder, "/Docs/Pics", "out"}},
		{"get", "get -r -v /x dir", []string{"--verbose", "-r", "--folder", testFolder, "/x", "dir"}},
		{"mkdir", "mkdir -p a/b", []string{"--folder", testFolder, "--parents", "/Docs/a/b"}},
	} {
		calls := record(t, tc.command, 0)
		if code, _ := s.exec(tc.line); code != 0 {
			t.Fatalf("%q: exit %d", tc.line, code)
		}
		want := append(append([]string{}, s.gflags...), tc.want...)
		if len(*calls) != 1 || !slices.Equal((*calls)[0], want) {
			t.Errorf("%q words %v; want %v", tc.line, *calls, want)
		}
	}
}

func TestBatchTransfersAreQuiet(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	s.path = "/Docs"
	s.interactive = false
	for _, tc := range []struct{ command, line string }{
		{"put", "put a.txt"},
		{"get", "get x"},
	} {
		calls := record(t, tc.command, 0)
		if code, _ := s.exec(tc.line); code != 0 {
			t.Fatalf("%q: exit %d", tc.line, code)
		}
		got := (*calls)[0]
		if got[len(got)-1] != "--quiet" {
			t.Errorf("%q words %v; want --quiet", tc.line, got)
		}
	}
}

func TestMoveWords(t *testing.T) {
	t.Run("into an existing directory", func(t *testing.T) {
		f := newFakeDrive(t)
		f.on("/", node(testNodeA, "Docs", "dir"))
		f.on("/Docs", node(testNodeB, "from", "file"), node(testNodeC, "dest", "dir"))
		s, _, _ := testSession(t, f)
		s.path = "/Docs"
		calls := record(t, "mv", 0)
		if code, _ := s.exec("mv from dest"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		want := append(append([]string{}, s.gflags...), testNodeB, "/Docs/dest", "--folder", testFolder)
		if !slices.Equal((*calls)[0], want) {
			t.Errorf("words %v; want %v", *calls, want)
		}
	})
	t.Run("a rename in place", func(t *testing.T) {
		f := newFakeDrive(t)
		f.on("/", node(testNodeA, "Docs", "dir"))
		f.on("/Docs", node(testNodeB, "from", "file"))
		s, _, _ := testSession(t, f)
		s.path = "/Docs"
		calls := record(t, "mv", 0)
		if code, _ := s.exec("mv from renamed"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		want := append(append([]string{}, s.gflags...), testNodeB, "--name=renamed")
		if !slices.Equal((*calls)[0], want) {
			t.Errorf("words %v; want %v", *calls, want)
		}
	})
	t.Run("a copy under a new name in another directory", func(t *testing.T) {
		f := newFakeDrive(t)
		f.on("/", node(testNodeA, "Docs", "dir"), node(testNodeC, "Other", "dir"))
		f.on("/Docs", node(testNodeB, "from", "file"))
		f.on("/Other")
		s, _, _ := testSession(t, f)
		s.path = "/Docs"
		calls := record(t, "cp", 0)
		if code, _ := s.exec("cp from /Other/new"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		want := append(append([]string{}, s.gflags...), testNodeB, "/Other", "--folder", testFolder, "--name=new")
		if !slices.Equal((*calls)[0], want) {
			t.Errorf("words %v; want %v", *calls, want)
		}
	})
}

func TestRenameRefusesASlash(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	calls := record(t, "mv", 0)
	if code, _ := s.exec("rename a b/c"); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if len(*calls) != 0 {
		t.Fatalf("mv was called %v", *calls)
	}
}

func TestFolderListAndUse(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{
		folder(testFolder, "My files", "personal", "manager"),
		folder(testNodeB, "Team", "team", "editor"),
	}
	s, out, _ := testSession(t, f)
	if code, _ := s.exec("folders"); code != 0 {
		t.Fatalf("folders exit %d", code)
	}
	for _, want := range []string{"#", "NAME", "KIND", "ROLE", "My files", "Team"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("folders output %q lacks %q", out.String(), want)
		}
	}
	if code, _ := s.exec("use 2"); code != 0 || s.folderName != "Team" || s.path != "/" {
		t.Fatalf("use 2: exit %d, folder %q, path %q", code, s.folderName, s.path)
	}

	f.folders = append(f.folders, folder(testNodeC, "Team", "team", "editor"))
	s, _, errOut := testSession(t, f)
	if code, _ := s.exec("use Team"); code != 2 {
		t.Fatalf("use Team exit %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "use N") {
		t.Errorf("stderr %q does not say how to choose", errOut.String())
	}
}

func TestMoveOntoAnExistingFileName(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "Docs", "dir"))
	f.on("/Docs", node(testNodeB, "from", "file"), node(testNodeC, "taken", "file"))
	s, _, _ := testSession(t, f)
	s.path = "/Docs"
	calls := record(t, "mv", 0)
	if code, _ := s.exec("mv from taken"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), testNodeB, "--name=taken")
	if !slices.Equal((*calls)[0], want) {
		t.Errorf("words %v; want %v", *calls, want)
	}
}

func TestPutWordsKeepDashedNamesAsFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "-odd"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "put", 0)

	if code, _ := s.exec("put -odd"); code != 0 {
		t.Fatalf("put -odd exit %d", code)
	}
	if got := (*calls)[0][len(s.gflags)]; got != "./-odd" {
		t.Errorf("put -odd local word %q, want ./-odd", got)
	}

	if code, _ := s.exec("put a.txt new-name"); code != 0 {
		t.Fatalf("put a.txt new-name exit %d", code)
	}
	call := (*calls)[1]
	if !slices.Contains(call, "--name=new-name") {
		t.Errorf("put a.txt new-name words %v, want --name=new-name", call)
	}
	if slices.Contains(call, "--name") {
		t.Errorf("put a.txt new-name words %v, want --name as one word", call)
	}
}

func TestGetWordKeepsADashedDestinationAsAPath(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "get", 0)

	if code, _ := s.exec("get b.txt -out"); code != 0 {
		t.Fatalf("get b.txt -out exit %d", code)
	}
	if got := (*calls)[0][len((*calls)[0])-1]; got != "./-out" {
		t.Errorf("get local destination %q, want ./-out", got)
	}
}
