// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestRootLayout: My files comes first, the team spaces follow with the hidden one left out, and Shared with me is last.
// A team space named like the shared space takes the suffix.
func TestRootLayout(t *testing.T) {
	api := newFake()
	personal := personalFolder()
	team := teamFolder("Reports")
	hidden := teamFolder("Hidden")
	hidden.Hidden = true
	namedShared := teamFolder(sharedFolderName)
	api.folders = []Folder{team, personal, hidden, namedShared}
	api.shared = []Node{fileNode("note.txt", 3)}

	var noted bytes.Buffer
	f := testFS(t, api, Options{Notes: &noted})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	want := []string{personalFolderName, "Reports", sharedFolderName + " (2)", sharedFolderName}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("root names %q, want %q", names, want)
	}
	if _, ok := rootEntries(t, f, inoRoot)["Hidden"]; ok {
		t.Error("the hidden team space was listed")
	}
}

// TestRootWithoutShared: a caller refused the shared list gets no Shared with me entry.
func TestRootWithoutShared(t *testing.T) {
	api := newFake()
	api.folders = []Folder{personalFolder()}
	api.sharedErr = ErrForbidden
	f := testFS(t, api, Options{})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	if len(entries) != 1 || entries[0].Name != personalFolderName {
		t.Fatalf("root entries %+v, want only My files", entries)
	}
}

// TestOptionsFolderRoot: with a folder, the root is that space's top level.
func TestOptionsFolderRoot(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("readme.txt", 4)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}

	f := testFS(t, api, Options{Folder: folder.ID})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	if len(entries) != 1 || entries[0].Name != "readme.txt" || entries[0].Attr.Dir {
		t.Fatalf("root entries %+v", entries)
	}
	if got := f.Root(); got.Ino != inoRoot || !got.Dir {
		t.Fatalf("Root() = %+v", got)
	}
}

// TestLeftOutNodesAreNoted: names the mount cannot show, and a bad id, are left out with one note each.
func TestLeftOutNodesAreNoted(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	ok := fileNode("ok.txt", 1)
	ok.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{
		{ID: id.New("nod"), Name: ".", Kind: "file"},
		{ID: id.New("nod"), Name: "..", Kind: "file"},
		{ID: id.New("nod"), Name: "a/b", Kind: "file"},
		{ID: id.New("nod"), Name: "a\x00b", Kind: "file"},
		{ID: id.New("nod"), Name: "", Kind: "file"},
		{ID: "nod_bad", Name: "bad.txt", Kind: "file"},
		ok,
	}
	var noted bytes.Buffer
	f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	if len(entries) != 1 || entries[0].Name != "ok.txt" {
		t.Fatalf("entries %+v, want only ok.txt", entries)
	}
	if got := strings.Count(notesOf(&noted), "selfcloud: "); got != 6 {
		t.Fatalf("notes count %d, want 6:\n%s", got, noted.String())
	}
	if _, errno := f.Readdir(context.Background(), inoRoot); errno != 0 {
		t.Fatal(errno)
	}
	if got := strings.Count(notesOf(&noted), "selfcloud: "); got != 6 {
		t.Fatalf("a cached listing repeated the notes: %d", got)
	}
}

// TestSharedDuplicateNames: two shared roots of one name are told apart, the lower id keeping the real name.
func TestSharedDuplicateNames(t *testing.T) {
	api := newFake()
	api.folders = []Folder{personalFolder()}
	src := id.New("nod")
	low := Node{ID: withPrefix("aaaaaaaa", src), Name: "a.txt", Kind: "file", ETag: `"v1"`}
	high := Node{ID: withPrefix("zzzzzzzz", src), Name: "a.txt", Kind: "file", ETag: `"v1"`}
	api.shared = []Node{high, low}

	f := testFS(t, api, Options{})
	root := rootEntries(t, f, inoRoot)
	shared, ok := root[sharedFolderName]
	if !ok {
		t.Fatal("no Shared with me entry")
	}
	sharedEntries := rootEntries(t, f, shared.Attr.Ino)
	if _, ok := sharedEntries["a.txt"]; !ok {
		t.Fatalf("the real name is missing: %+v", sharedEntries)
	}
	want := "a~" + idPart(high.ID)[:8] + ".txt"
	if _, ok := sharedEntries[want]; !ok {
		t.Fatalf("the suffixed name %q is missing: %+v", want, sharedEntries)
	}
}

// TestSameNodeTwoInos: a node reached through a team space and through Shared with me is two entries with two inodes.
func TestSameNodeTwoInos(t *testing.T) {
	api := newFake()
	team := teamFolder("Team")
	api.folders = []Folder{personalFolder(), team}
	sub := dirNode("sub", team.RootNodeID)
	api.children[team.ID] = []Node{sub}
	api.shared = []Node{sub}

	f := testFS(t, api, Options{})
	root := rootEntries(t, f, inoRoot)
	teamEntry, ok := root["Team"]
	if !ok {
		t.Fatalf("no team entry: %+v", root)
	}
	sharedEntry, ok := root[sharedFolderName]
	if !ok {
		t.Fatalf("no shared entry: %+v", root)
	}
	inTeam := rootEntries(t, f, teamEntry.Attr.Ino)["sub"]
	inShared := rootEntries(t, f, sharedEntry.Attr.Ino)["sub"]
	if inTeam.Attr.Ino == 0 || inShared.Attr.Ino == 0 {
		t.Fatal("a subdirectory is missing")
	}
	if inTeam.Attr.Ino == inShared.Attr.Ino {
		t.Fatalf("both paths reached inode %d", inTeam.Attr.Ino)
	}
}

// TestSharedDirectoriesListByNodeID: the shared root lists Shared(), but a directory inside it lists its children by
// node id.
func TestSharedDirectoriesListByNodeID(t *testing.T) {
	api := newFake()
	api.folders = []Folder{personalFolder()}
	sub := dirNode("sub", "")
	inner := fileNode("inner.txt", 2)
	inner.ParentID = sub.ID
	api.shared = []Node{sub}
	api.children[sub.ID] = []Node{inner}

	f := testFS(t, api, Options{})
	shared := rootEntries(t, f, inoRoot)[sharedFolderName]
	sharedRoot := rootEntries(t, f, shared.Attr.Ino)
	subEntry, ok := sharedRoot["sub"]
	if !ok {
		t.Fatalf("the shared directory is missing: %+v", sharedRoot)
	}
	inner2 := rootEntries(t, f, subEntry.Attr.Ino)
	if _, ok := inner2["inner.txt"]; !ok {
		t.Fatalf("the shared directory's children are missing: %+v", inner2)
	}
	if got := api.calls(sub.ID); got != 1 {
		t.Fatalf("Children(%s) called %d times, want 1", sub.ID, got)
	}
}

// TestListingsAreCached: a second Readdir within the short limit calls the API no more.
func TestListingsAreCached(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.txt", 1)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}
	f := testFS(t, api, Options{Folder: folder.ID})

	rootEntries(t, f, inoRoot)
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != 1 {
		t.Fatalf("Children called %d times, want 1", got)
	}
}

// TestSharedListingShortTTL: Shared with me is read again once the short limit passes.
func TestSharedListingShortTTL(t *testing.T) {
	api := newFake()
	api.folders = []Folder{personalFolder()}
	api.shared = []Node{fileNode("a.txt", 1)}
	clock := newFakeClock()
	f := testFS(t, api, Options{Now: clock.Now, Sleep: clock.Sleep})

	shared := rootEntries(t, f, inoRoot)[sharedFolderName]
	rootEntries(t, f, shared.Attr.Ino)
	api.mu.Lock()
	before := api.sharedCalls
	api.mu.Unlock()
	rootEntries(t, f, shared.Attr.Ino)
	api.mu.Lock()
	after := api.sharedCalls
	api.mu.Unlock()
	if after != before {
		t.Fatalf("a second read called Shared %d more times", after-before)
	}
	clock.Advance(11 * time.Second)
	rootEntries(t, f, shared.Attr.Ino)
	api.mu.Lock()
	again := api.sharedCalls
	api.mu.Unlock()
	if again != after+1 {
		t.Fatalf("after the short limit Shared was called %d more times, want 1", again-after)
	}
}

// TestInvalidFoldersAreLeftOut: a space whose id is not a fld_ id, or whose name cannot be shown, is left out with one
// note each and never collides with the virtual shared space.
func TestInvalidFoldersAreLeftOut(t *testing.T) {
	api := newFake()
	badID := teamFolder("Bad id")
	badID.ID = sharedKey
	badName := teamFolder("bad/name")
	good := teamFolder("Good")
	api.folders = []Folder{personalFolder(), badID, badName, good}
	var noted bytes.Buffer
	f := testFS(t, api, Options{Notes: &noted})
	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatal(errno)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	want := []string{personalFolderName, "Good", sharedFolderName}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("root names %q, want %q", names, want)
	}
	if got := strings.Count(notesOf(&noted), "left out of the mount"); got != 2 {
		t.Fatalf("notes count %d, want 2:\n%s", got, noted.String())
	}
	if _, errno := f.Readdir(context.Background(), inoRoot); errno != 0 {
		t.Fatal(errno)
	}
	if got := strings.Count(notesOf(&noted), "left out of the mount"); got != 2 {
		t.Fatalf("a cached root repeated the notes: %d", got)
	}
}
