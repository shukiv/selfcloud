// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
)

func seamDrive(t *testing.T, f *fake) Drive {
	t.Helper()
	g := conn.Global{URL: f.srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second, HeaderTimeout: time.Second}
	c, err := conn.Connect(g, io.Discard, true)
	if err != nil {
		t.Fatal(err)
	}
	return Drive{C: c}
}

func TestDriveRename(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on(http.MethodPatch, nodePath(testNode, ""), ok(node(testNode, "renamed", "file")))
	n, err := seamDrive(t, f).Rename(context.Background(), testNode, "renamed")
	if err != nil {
		t.Fatal(err)
	}
	f.wantCalls("PATCH " + nodePath(testNode, ""))
	if got := f.wantBody(0); got["name"] != "renamed" || len(got) != 1 {
		t.Fatalf("body %v", got)
	}
	if n.ID != testNode || n.FolderID != testFolder || n.ParentID != testDest || n.Name != "renamed" || n.Kind != "file" || n.Modified != "2026-11-02T10:00:00Z" || len(n.Raw) == 0 {
		t.Fatalf("node %+v", n)
	}
	for _, tc := range []struct{ id, name string }{{"nod_short", "x"}, {testNode, "x/y"}} {
		bad := newFake(t)
		if _, err := seamDrive(t, bad).Rename(context.Background(), tc.id, tc.name); err == nil {
			t.Fatalf("Rename(%q,%q) accepted", tc.id, tc.name)
		}
		bad.wantNoCalls()
	}
}

func TestDriveMoveAndCopy(t *testing.T) {
	for _, tc := range []struct {
		name, method, suffix string
		call                 func(Drive) (Node, error)
		conflict             string
	}{
		{"move", http.MethodPost, "/move", func(d Drive) (Node, error) {
			return d.Move(context.Background(), testNode, Dest{FolderID: testFolder, Path: "/archive"}, "new.txt", ConflictRename)
		}, "rename"},
		{"copy", http.MethodPost, "/copy", func(d Drive) (Node, error) {
			return d.Copy(context.Background(), testNode, Dest{ParentID: testDest}, "", ConflictFail)
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t, testAccountKey)
			f := newFake(t)
			f.on(tc.method, nodePath(testNode, tc.suffix), created(node(testOther, "result", "file")))
			n, err := tc.call(seamDrive(t, f))
			if err != nil {
				t.Fatal(err)
			}
			if n.ID != testOther {
				t.Fatalf("node %+v", n)
			}
			f.wantCalls(tc.method + " " + nodePath(testNode, tc.suffix))
			body := f.wantBody(0)
			if tc.name == "move" {
				if body["path"] != "/archive" || body["folder"] != testFolder || body["name"] != "new.txt" || body["on_conflict"] != tc.conflict {
					t.Fatalf("body %v", body)
				}
			} else if body["parent"] != testDest || len(body) != 1 {
				t.Fatalf("body %v", body)
			}
		})
	}
	for _, tc := range []struct {
		node string
		to   Dest
		name string
	}{{"bad", Dest{ParentID: testDest}, "x"}, {testNode, Dest{Path: "relative"}, "x"}, {testNode, Dest{ParentID: testDest}, "bad/name"}} {
		isolate(t, testAccountKey)
		f := newFake(t)
		d := seamDrive(t, f)
		if _, err := d.Move(context.Background(), tc.node, tc.to, tc.name, ConflictFail); err == nil {
			t.Errorf("Move accepted invalid input %+v", tc)
		}
		f.wantNoCalls()
	}
}

func TestDriveMkdirAndTrash(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	dirPath := "/api/v1/folders/" + testFolder + "/directories"
	f.on(http.MethodPost, dirPath, created(node(testOther, "new", "dir")))
	d := seamDrive(t, f)
	n, err := d.Mkdir(context.Background(), MkdirOptions{FolderID: testFolder, ParentID: testDest, Name: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != "new" {
		t.Fatalf("node %+v", n)
	}
	f.wantCalls("POST " + dirPath)
	if body := f.wantBody(0); body["parent"] != testDest || body["name"] != "new" {
		t.Fatalf("body %v", body)
	}
	for _, o := range []MkdirOptions{{FolderID: "bad", Path: "/x"}, {FolderID: testFolder, Path: "relative"}, {FolderID: testFolder, ParentID: testDest, Name: "bad/name"}} {
		bad := newFake(t)
		if _, err := seamDrive(t, bad).Mkdir(context.Background(), o); err == nil {
			t.Errorf("Mkdir accepted %+v", o)
		}
		bad.wantNoCalls()
	}
	f2 := newFake(t)
	f2.on(http.MethodDelete, nodePath(testNode, ""), done(http.StatusNoContent))
	if err := seamDrive(t, f2).Trash(context.Background(), testNode); err != nil {
		t.Fatal(err)
	}
	f2.wantCalls("DELETE " + nodePath(testNode, ""))
	if err := seamDrive(t, newFake(t)).Trash(context.Background(), "bad"); err == nil {
		t.Fatal("Trash accepted bad node id")
	}
}

func TestDriveTrashVersion(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	path := nodePath(testNode, "")
	f.on(http.MethodDelete, path, done(http.StatusNoContent),
		apiErr(http.StatusPreconditionFailed, "precondition_failed", "the node changed"))
	d := seamDrive(t, f)
	ctx := context.Background()
	if err := d.TrashVersion(ctx, testNode, ""); err != nil {
		t.Fatal(err)
	}
	const etag = `"verified"`
	err := d.TrashVersion(ctx, testNode, etag)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusPreconditionFailed || apiCode(err) != "precondition_failed" {
		t.Fatalf("expected a precondition failure, got %v", err)
	}
	f.wantCalls("DELETE "+path, "DELETE "+path)
	if got := f.headers[0].Values("If-Match"); len(got) != 0 {
		t.Errorf("unexpected If-Match %q without a version", got)
	}
	if got := f.header(1, "If-Match"); got != etag {
		t.Errorf("If-Match = %q, want %q", got, etag)
	}
}

func TestDriveAncestors(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on(http.MethodGet, nodePath(testNode, "/ancestors"), reply{status: http.StatusOK, body: jsonOf(map[string]any{"ancestors": []map[string]any{node(testDest, "parent", "dir")}})})
	items, err := seamDrive(t, f).Ancestors(context.Background(), testNode)
	if err != nil {
		t.Fatal(err)
	}
	f.wantCalls("GET " + nodePath(testNode, "/ancestors"))
	if len(items) != 1 || items[0].ID != testDest || items[0].Kind != "dir" {
		t.Fatalf("ancestors %+v", items)
	}
	bad := newFake(t)
	if _, err := seamDrive(t, bad).Ancestors(context.Background(), "bad"); err == nil {
		t.Fatal("Ancestors accepted bad node id")
	}
	bad.wantNoCalls()
}

func TestDriveChildren(t *testing.T) {
	isolate(t, testAccountKey)
	f := newFake(t)
	f.on(http.MethodGet, nodePath(testNode, "/children"), page("next", node(testDest, "child", "file")))
	pg, err := seamDrive(t, f).Children(context.Background(), testNode, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Items) != 1 || pg.Items[0].ID != testDest || pg.Items[0].Name != "child" || pg.Next != "next" {
		t.Fatalf("page %+v", pg)
	}
	f.wantCalls("GET " + nodePath(testNode, "/children"))

	withCursor := newFake(t)
	withCursor.on(http.MethodGet, nodePath(testNode, "/children"), page("", node(testDest, "child", "file")))
	if _, err := seamDrive(t, withCursor).Children(context.Background(), testNode, "c2"); err != nil {
		t.Fatal(err)
	}
	withCursor.wantCalls("GET " + nodePath(testNode, "/children") + "?cursor=c2")

	refused := newFake(t)
	refused.on(http.MethodGet, nodePath(testNode, "/children"), reply{status: http.StatusForbidden,
		body: `{"error":{"code":"forbidden","message":"not shared"}}`})
	if _, err := seamDrive(t, refused).Children(context.Background(), testNode, ""); err == nil {
		t.Fatal("Children accepted a refused answer")
	}
	refused.wantCalls("GET " + nodePath(testNode, "/children"))

	invalid := newFake(t)
	if _, err := seamDrive(t, invalid).Children(context.Background(), "bad", ""); err == nil {
		t.Fatal("Children accepted an invalid node id")
	}
	invalid.wantNoCalls()
}

func TestDriveListPages(t *testing.T) {
	date := "2026-11-01T00:00:00Z"
	for _, tc := range []struct {
		name, path, want string
		call             func(Drive) (ListPage, error)
	}{
		{"starred", "/api/v1/starred", "GET /api/v1/starred?cursor=c2&modified_after=1793491200000&type=image", func(d Drive) (ListPage, error) {
			return d.Starred(context.Background(), ListQuery{Type: "image", ModifiedAfter: date}, "c2")
		}},
		{"recent", "/api/v1/recent", "GET /api/v1/recent?modified_before=1793491200000", func(d Drive) (ListPage, error) {
			return d.Recent(context.Background(), ListQuery{ModifiedBefore: date}, "")
		}},
		{"shared", "/api/v1/shared", "GET /api/v1/shared?cursor=c2&order=recent", func(d Drive) (ListPage, error) {
			return d.SharedWithMe(context.Background(), SharedQuery{Recent: true}, "c2")
		}},
		{"search", "/api/v1/search", "GET /api/v1/search?cursor=c2&in=content&kind=file&q=needle&scope=" + testDest, func(d Drive) (ListPage, error) {
			return d.Search(context.Background(), SearchQuery{Query: "needle", In: "content", Kind: "file", Scope: testDest}, "c2")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t, testAccountKey)
			f := newFake(t)
			f.on(http.MethodGet, tc.path, page("next", node(testNode, "item", "file")))
			pg, err := tc.call(seamDrive(t, f))
			if err != nil {
				t.Fatal(err)
			}
			if len(pg.Items) != 1 || pg.Items[0].ID != testNode || pg.Items[0].Name != "item" || pg.Next != "next" || len(pg.Items[0].Raw) == 0 {
				t.Fatalf("page %+v", pg)
			}
			f.wantCalls(tc.want)
		})
	}
	for _, badQuery := range []SearchQuery{{In: "content"}, {Scope: "bad"}, {Limit: 51, LimitSet: true}, {Labels: []string{"bad"}}} {
		isolate(t, testAccountKey)
		f := newFake(t)
		if _, err := seamDrive(t, f).Search(context.Background(), badQuery, ""); err == nil {
			t.Errorf("Search accepted %+v", badQuery)
		}
		f.wantNoCalls()
	}
}
