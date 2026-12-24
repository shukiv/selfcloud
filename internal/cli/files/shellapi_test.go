// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/id"
)

func dialFake(t *testing.T, f *fake) *conn.Conn {
	t.Helper()
	c, err := Dial(conn.Global{URL: f.srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second, HeaderTimeout: time.Second}, io.Discard)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return c
}

func TestReadDirFollowsTheCursor(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	f.on(http.MethodGet, "/api/v1/folders/"+testFolder+"/children",
		page("next-page", node(testNode, "First", "file"), node(testDest, "Folder", "dir")),
		page("", node(testOther, "Second", "file")))
	c := dialFake(t, f)
	entries, err := ReadDir(context.Background(), c, testFolder, "/")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries %v; want 3", entries)
	}
	if entries[0].Name != "First" || entries[1].Name != "Folder" || entries[2].Name != "Second" {
		t.Fatalf("entries %v; want First, Folder, Second", entries)
	}
	if entries[1].Kind != "dir" || entries[0].Kind != "file" {
		t.Errorf("kinds %q and %q", entries[0].Kind, entries[1].Kind)
	}
	f.wantCalls(
		"GET /api/v1/folders/"+testFolder+"/children?path=%2F",
		"GET /api/v1/folders/"+testFolder+"/children?cursor=next-page&path=%2F",
	)
}

func TestReadDirRefusesAnInvalidFolder(t *testing.T) {
	for _, folder := range []string{"", "fld_bad"} {
		t.Run(folder, func(t *testing.T) {
			f := newFake(t)
			isolate(t, testAccountKey)
			c := dialFake(t, f)
			_, err := ReadDir(context.Background(), c, folder, "/")
			if err == nil || !strings.Contains(err.Error(), "no drive folder is chosen") {
				t.Fatalf("ReadDir(%q) error = %v, want the no-folder refusal", folder, err)
			}
			f.wantNoCalls()
		})
	}
}

func TestLookupMatchesTheNameKey(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	f.on(http.MethodGet, "/api/v1/folders/"+testFolder+"/children",
		page("", node(testNode, "Café", "file")))
	c := dialFake(t, f)
	got, err := Lookup(context.Background(), c, testFolder, "/CAFE\u0301")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != testNode || got.Name != "Café" {
		t.Fatalf("lookup %+v; want %s Café", got, testNode)
	}
}

func TestLookupMissingIsNotFound(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	f.on(http.MethodGet, "/api/v1/folders/"+testFolder+"/children", page("", node(testNode, "Docs", "dir")))
	c := dialFake(t, f)
	_, err := Lookup(context.Background(), c, testFolder, "/Missing")
	if !errors.Is(err, ErrNoSuchItem) {
		t.Fatalf("error %v does not wrap ErrNoSuchItem", err)
	}
	if code, _, _ := exitcode.Of(err); code != exitcode.NotFound {
		t.Fatalf("exit %d; want %d", code, exitcode.NotFound)
	}
}

func TestLookupRootIsUsage(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	c := dialFake(t, f)
	_, err := Lookup(context.Background(), c, testFolder, "/")
	if code, _, _ := exitcode.Of(err); code != exitcode.Usage {
		t.Fatalf("exit %d; want %d (%v)", code, exitcode.Usage, err)
	}
	f.wantNoCalls()
}

func TestFoldersGivesNameKindAndRole(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	team := id.Derive("fld", "team")
	f.on(http.MethodGet, "/api/v1/folders", page("",
		map[string]any{"id": testFolder, "name": "My files", "kind": "personal", "role": "manager"},
		map[string]any{"id": team, "name": "Team", "kind": "team", "role": "editor"}))
	c := dialFake(t, f)
	folders, err := Folders(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := []FolderEntry{{ID: testFolder, Name: "My files", Kind: "personal", Role: "manager"},
		{ID: team, Name: "Team", Kind: "team", Role: "editor"}}
	if len(folders) != len(want) || folders[0] != want[0] || folders[1] != want[1] {
		t.Fatalf("folders %+v; want %+v", folders, want)
	}
}

func TestOwnFolderIDNeedsADeviceSignIn(t *testing.T) {
	f := newFake(t)
	isolate(t, testDeviceTok)
	f.on(http.MethodGet, "/api/v1/folders", page("",
		map[string]any{"id": testFolder, "name": "My files", "kind": "personal"}))
	c := dialFake(t, f)
	id, err := OwnFolderID(context.Background(), c)
	if err != nil || id != testFolder {
		t.Fatalf("own folder %q, %v; want %s", id, err, testFolder)
	}

	isolate(t, testAccountKey)
	c = dialFake(t, f)
	if _, err := OwnFolderID(context.Background(), c); err == nil {
		t.Fatal("an account key has no own folder, but got one")
	}
}

func TestReadDirRefusesAListedIDThatIsNotANodeID(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	f.on(http.MethodGet, "/api/v1/folders/"+testFolder+"/children",
		page("", node(testNode, "ok", "file"), node("--token-file=/tmp/x", "evil", "file")))
	_, err := ReadDir(context.Background(), dialFake(t, f), testFolder, "/")
	if err == nil || !strings.Contains(err.Error(), "the server's listing holds an item whose id is not a node id") {
		t.Fatalf("err %v", err)
	}
}

func TestFoldersRefusesAnIDThatIsNotAFolderID(t *testing.T) {
	f := newFake(t)
	isolate(t, testAccountKey)
	f.on(http.MethodGet, "/api/v1/folders", page("", map[string]any{"id": "--profile=other", "name": "x", "kind": "shared", "role": "viewer"}))
	if _, err := Folders(context.Background(), dialFake(t, f)); err == nil || !strings.Contains(err.Error(), "not a folder id") {
		t.Fatalf("err %v", err)
	}
}
