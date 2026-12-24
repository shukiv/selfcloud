// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/id"
)

func TestWithoutConnectionFlags(t *testing.T) {
	got := withoutConnectionFlags([]string{"--ca-file", "F", "--url=http://a", "--timeout", "5s", "--profile", "p", "-token-file=X", "--json"})
	want := []string{"--ca-file", "F", "--timeout", "5s", "--json"}
	if !slices.Equal(got, want) {
		t.Fatalf("flags %v, want %v", got, want)
	}
	got = withoutConnectionFlags([]string{"--ca-file", "url", "--timeout", "5s", "--url", "x"})
	want = []string{"--ca-file", "url", "--timeout", "5s"}
	if !slices.Equal(got, want) {
		t.Fatalf("flags %v, want %v", got, want)
	}
}

func TestOpenRefusesConnectionEnvironment(t *testing.T) {
	for _, key := range []string{"SELFCLOUD_TOKEN", "SELFCLOUD_URL"} {
		t.Run(key, func(t *testing.T) {
			f := newFakeDrive(t)
			s, _, _ := testSession(t, f)
			s.gflags = []string{"--url=http://a", "--profile", "p", "--ca-file", "F"}
			before := append([]string(nil), s.gflags...)
			beforeG := s.g
			t.Setenv(key, " value ")
			calls := record(t, "login", 0)
			if code := s.cmdOpen([]string{"http://new"}); code != exitcode.Usage || len(*calls) != 0 ||
				!slices.Equal(s.gflags, before) || s.g != beforeG {
				t.Fatalf("open exit %d, calls %v, flags %v, global %#v", code, *calls, s.gflags, s.g)
			}
		})
	}
}

func TestOpenFailedLoginLeavesConnectionState(t *testing.T) {
	f := newFakeDrive(t)
	s, _, _ := testSession(t, f)
	t.Setenv("SELFCLOUD_TOKEN", "")
	t.Setenv("SELFCLOUD_URL", "")
	s.gflags = []string{"--url=http://a", "--profile", "p"}
	before := append([]string(nil), s.gflags...)
	beforeG := s.g
	loginCalls := record(t, "login", exitcode.Failed)
	if code := s.cmdOpen([]string{"http://new"}); code != exitcode.Failed || len(*loginCalls) != 1 ||
		!slices.Equal(s.gflags, before) || s.g != beforeG {
		t.Fatalf("open exit %d, calls %v, flags %v", code, *loginCalls, s.gflags)
	}
}

func TestOpenMovesOneShotCommandsToSavedProfile(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	f.on("/", node(testNodeA, "a.txt", "file"))
	s, _, errOut := testSession(t, f)
	t.Setenv("SELFCLOUD_TOKEN", "")
	t.Setenv("SELFCLOUD_URL", "")
	s.gflags = []string{"--url=http://old", "--profile", "p", "--token-file", "/old/token", "--ca-file", "F", "--timeout", "5s"}
	s.g.Profile = "p"
	oldLogin := run["login"]
	run["login"] = func([]string, io.Writer, io.Writer) int {
		store := profile.Open(os.Getenv("SELFCLOUD_PROFILES_DIR"))
		if err := store.Save(profile.File{Profiles: map[string]profile.Profile{"p": {
			URL: f.srv.URL, Kind: profile.KindAccount, Token: testAccountKey,
		}}}); err != nil {
			t.Errorf("save profile: %v", err)
			return exitcode.Failed
		}
		return exitcode.OK
	}
	t.Cleanup(func() { run["login"] = oldLogin })
	if code := s.cmdOpen([]string{"http://new"}); code != exitcode.OK {
		t.Fatalf("open exit %d", code)
	}
	s.folderID = testFolder
	get := record(t, "get", 0)
	if code, _ := s.exec("get a.txt"); code != 0 {
		t.Fatalf("get exit %d: %s", code, errOut.String())
	}
	rm := record(t, "rm", 0)
	if code, _ := s.exec("rm -y a.txt"); code != 0 {
		t.Fatalf("rm exit %d", code)
	}
	wantPrefix := []string{"--ca-file", "F", "--timeout", "5s", "--profile", "p"}
	for name, calls := range map[string]*[][]string{"get": get, "rm": rm} {
		if len(*calls) != 1 {
			t.Fatalf("%s calls %v", name, *calls)
		}
		got := (*calls)[0]
		if len(got) < len(wantPrefix) || !slices.Equal(got[:len(wantPrefix)], wantPrefix) ||
			hasFlag(got, "--url", "-url", "--token-file", "-token-file") {
			t.Errorf("%s argv %v", name, got)
		}
	}
	logout := record(t, "logout", 0)
	if code := s.cmdClose(); code != exitcode.OK || len(*logout) != 1 || !slices.Equal((*logout)[0], wantPrefix) {
		t.Fatalf("close exit %d, logout %v", code, *logout)
	}
}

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
		folder(id.Derive("fld", "shell-team"), "Team", "team", "editor"),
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

	f.folders = append(f.folders, folder(id.Derive("fld", "shell-team2"), "Team", "team", "editor"))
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

func TestListingWithAFlagShapedIDNeverReachesOneShot(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	f.on("/", node(testNodeA, "ok.txt", "file"), node("--token-file=/tmp/x", "evil.txt", "file"))
	s, _, errOut := testSession(t, f)
	rm := record(t, "rm", 0)
	stat := record(t, "stat", 0)
	for _, line := range []string{"rm -y evil.txt", "stat evil.txt"} {
		if code, _ := s.exec(line); code == 0 {
			t.Errorf("%q succeeded", line)
		}
	}
	if len(*rm) != 0 || len(*stat) != 0 {
		t.Fatalf("one-shot called: rm %v stat %v", *rm, *stat)
	}
	if !strings.Contains(errOut.String(), "not a node id") {
		t.Errorf("error not shown: %q", errOut.String())
	}
}

func TestListingWithNodeIDsStillWorks(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	f.on("/", node(testNodeA, "ok.txt", "file"))
	s, _, _ := testSession(t, f)
	stat := record(t, "stat", 0)
	if code, _ := s.exec("stat ok.txt"); code != 0 || len(*stat) != 1 {
		t.Fatalf("exit %d, calls %v", code, *stat)
	}
}
