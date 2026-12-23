// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"strings"
	"testing"
	"time"
)

// editThenRename sets up a pending edit of f based on version v1, optionally lets another writer save v2, renames f
// (into a sub directory when intoSub is set) and lets the upload run. It returns the server's nodes by name.
func editThenRename(t *testing.T, theirSave, intoSub bool) (map[string]Node, string) {
	t.Helper()
	gate := make(chan struct{})
	var noted lockedBuffer
	f, api, parent := writeTree(t, Options{SpoolQuiet: time.Hour, SpoolReserve: 0, Notes: &noted,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil },
		Sleep: func(ctx context.Context, _ time.Duration) error {
			select {
			case <-gate:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
	ctx := context.Background()
	folderID := api.folders[0].ID
	fileID := "nod_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	api.children[folderID] = append(api.children[folderID], Node{ID: fileID, ParentID: folderID, Name: "f", Kind: "file", ETag: `"v1"`, Size: 3})
	dest, destKey := parent, folderID
	if intoSub {
		sub, e := f.Mkdir(ctx, parent, "sub")
		if e != 0 {
			t.Fatal(e)
		}
		f.mu.Lock()
		destKey = f.recs[sub.Ino].node
		f.mu.Unlock()
		dest = sub.Ino
		api.children[destKey] = nil
	}
	attr, e := f.Lookup(ctx, parent, "f")
	if e != 0 {
		t.Fatal(e)
	}
	h, e := f.OpenWrite(ctx, attr.Ino, true)
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "ours")
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	if theirSave {
		api.mu.Lock()
		for i := range api.children[folderID] {
			if api.children[folderID][i].ID == fileID {
				api.children[folderID][i].ETag, api.children[folderID][i].Size = `"v2"`, 7
			}
		}
		api.mu.Unlock()
		f.mu.Lock()
		f.recs[attr.Ino].etag = `"v2"` // what the change feed does when the other save arrives
		f.mu.Unlock()
	}
	api.moveNodeFn = func(_ context.Context, nodeID, etag string, tgt MoveTarget) (Node, error) {
		api.mu.Lock()
		defer api.mu.Unlock()
		for key, nodes := range api.children {
			for i, n := range nodes {
				if n.ID != nodeID {
					continue
				}
				api.children[key] = append(nodes[:i:i], nodes[i+1:]...)
				n.Name, n.ETag = tgt.Name, `"v3"`
				to := api.uploadParentKey(UploadTarget{Folder: tgt.Folder, Parent: tgt.Parent})
				api.children[to] = append(api.children[to], n)
				return n, nil
			}
		}
		return Node{}, ErrGone
	}
	if e = f.Rename(ctx, parent, "f", dest, "g", 0); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	close(gate)
	waitNoPending(t, f)
	api.mu.Lock()
	defer api.mu.Unlock()
	out := map[string]Node{}
	for _, n := range api.children[destKey] {
		out[n.Name] = n
	}
	return out, noted.String()
}

func conflictCopy(nodes map[string]Node) (Node, bool) {
	for name, n := range nodes {
		if strings.Contains(name, "conflict") {
			return n, true
		}
	}
	return Node{}, false
}

// Someone else saved while A's edit waited; A then renames. The edit must not replace their newer version.
func TestRenameKeepsEditBaseWhenServerChanged(t *testing.T) {
	for _, intoSub := range []bool{false, true} {
		name := "same folder"
		if intoSub {
			name = "other folder"
		}
		t.Run(name, func(t *testing.T) {
			nodes, noted := editThenRename(t, true, intoSub)
			if g, ok := nodes["g"]; !ok || g.Size != 7 {
				t.Fatalf("g = %+v, want the other writer's 7 bytes; nodes %+v", g, nodes)
			}
			if c, ok := conflictCopy(nodes); !ok || c.Size != 4 {
				t.Fatalf("conflict copy = %+v %v, want our 4 bytes; nodes %+v", c, ok, nodes)
			}
			if !strings.Contains(noted, "saved as") {
				t.Fatalf("no note about the conflict copy: %q", noted)
			}
		})
	}
}

// With nobody else saving, the rename's own version bump is the new base and the edit replaces g.
func TestRenameRebasesEditOnItsOwnVersion(t *testing.T) {
	nodes, _ := editThenRename(t, false, false)
	if g, ok := nodes["g"]; !ok || g.Size != 4 {
		t.Fatalf("g = %+v, want our 4 bytes; nodes %+v", g, nodes)
	}
	if _, ok := conflictCopy(nodes); ok {
		t.Fatalf("unexpected conflict copy: %+v", nodes)
	}
}
