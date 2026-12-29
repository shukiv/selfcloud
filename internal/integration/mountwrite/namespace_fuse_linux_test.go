//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/mount"
)

func TestRealFUSEIdentitySaveStaleTargetAndMoveReplace(t *testing.T) {
	s, key, accountID, folder := uploadSetup(t)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	c, err := client.New(client.Options{BaseURL: ts.URL, Credential: key})
	if err != nil {
		t.Fatal(err)
	}
	api := mount.NewAPI(c)
	seed := func(name, body string, target *mount.Node) mount.Node {
		t.Helper()
		dest := mount.UploadTarget{Folder: folder.ID, Name: name, OnConflict: "fail"}
		if target != nil {
			dest.OnConflict, dest.IfMatch = "replace", target.ETag
		}
		upload, _, _, err := api.CreateUpload(context.Background(), dest, int64(len(body)))
		if err != nil {
			t.Fatalf("start seed %s: %v", name, err)
		}
		_, uploadedNode, _, uploadErr := api.UploadPiece(context.Background(), upload, 0, []byte(body))
		if uploadErr != nil {
			t.Fatalf("send seed %s: %v", name, uploadErr)
		}
		nodeID := uploadedNode
		if nodeID == "" {
			nodeID, _, err = api.CommitUpload(context.Background(), upload, name, dest.OnConflict, func() *string {
				if dest.IfMatch != "" {
					return &dest.IfMatch
				}
				return nil
			}())
			if err != nil {
				t.Fatalf("commit seed %s: %v", name, err)
			}
		}
		nodes, err := api.Children(context.Background(), folder.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			if n.ID == nodeID {
				return n
			}
		}
		t.Fatalf("seed %s absent after commit", name)
		return mount.Node{}
	}
	original := seed("original.txt", "first", nil)
	baselineVersions, err := s.store.Versions(context.Background(), accountID, original.ID)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	mountpoint := filepath.Join(root, "drive")
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		t.Fatal(err)
	}
	rec := newRecordAPI(api)
	rec.printOnFail(t)
	notes := &lockedNotes{}
	printNotesOnFail(t, notes)
	f, err := mount.New(rec, mount.Options{Notes: notes, Folder: folder.ID, CacheDir: filepath.Join(root, "cache"), Identity: "mountwrite-fuse", SpoolQuiet: 5 * time.Second, SpoolReserve: 0, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	srv, err := mount.MountFUSE(f, mountpoint)
	if err != nil {
		if strings.Contains(err.Error(), "/dev/fuse") || strings.Contains(err.Error(), "fusermount") {
			t.Skipf("FUSE unavailable: %v", err)
		}
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- srv.Unmount() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("unmount: %v", err)
			}
			srv.Wait()
		case <-ctx.Done():
			t.Error("unmount timeout")
		}
	}()
	// Exercise the namespace calls through the mounted path as well as editor renames below.
	dirPath := filepath.Join(mountpoint, "empty-dir")
	if err := os.Mkdir(dirPath, 0700); err != nil {
		t.Fatalf("mkdir through FUSE: %v", err)
	}
	child, err := os.Create(filepath.Join(dirPath, "remove.txt"))
	if err != nil {
		t.Fatalf("create through FUSE: %v", err)
	}
	if _, err = child.WriteString("temporary"); err != nil {
		child.Close()
		t.Fatal(err)
	}
	if err = child.Sync(); err != nil {
		child.Close()
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	awaitMountWrites(t, f)
	rootNodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var emptyDirID string
	for _, node := range rootNodes {
		if node.Name == "empty-dir" {
			emptyDirID = node.ID
		}
	}
	if emptyDirID == "" {
		t.Fatalf("empty-dir absent before rmdir: %+v", rootNodes)
	}
	dirChildren, err := api.Children(context.Background(), emptyDirID)
	if err != nil || len(dirChildren) != 1 || dirChildren[0].Name != "remove.txt" {
		t.Fatalf("empty-dir contents before unlink = %+v, %v", dirChildren, err)
	}
	removeID := dirChildren[0].ID
	if err = os.Remove(filepath.Join(dirPath, "remove.txt")); err != nil {
		t.Fatalf("unlink through FUSE: %v", err)
	}
	if err = os.Remove(dirPath); err != nil {
		t.Fatalf("rmdir through FUSE: %v", err)
	}
	writeClosedTemp := func(name, body string) {
		t.Helper()
		file, err := os.Create(filepath.Join(mountpoint, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.WriteString(body); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err = file.Sync(); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err = file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeClosedTemp("temp.txt", "atomic save")
	if err := os.Rename(filepath.Join(mountpoint, "temp.txt"), filepath.Join(mountpoint, "original.txt")); err != nil {
		t.Fatalf("atomic rename: %v", err)
	}
	awaitMountWrites(t, f)
	nodes, err := api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var saved mount.Node
	for _, n := range nodes {
		if n.Name == "original.txt" {
			saved = n
		}
	}
	if saved.ID != original.ID {
		t.Fatalf("atomic save changed node ID: %s -> %s", original.ID, saved.ID)
	}
	versions, err := s.store.Versions(context.Background(), accountID, saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != len(baselineVersions)+1 {
		t.Fatalf("atomic save version count = %d, want %d; nodes=%+v body=%q pending=%+v", len(versions), len(baselineVersions)+1, nodes, fileBody(t, s, key, saved.ID), f.Pending())
	}

	writeClosedTemp("stale-temp.txt", "stale local save")
	seed("original.txt", "new server version", &saved)
	if err = os.Rename(filepath.Join(mountpoint, "stale-temp.txt"), filepath.Join(mountpoint, "original.txt")); err != nil {
		t.Fatalf("stale-target rename: %v", err)
	}
	awaitMountWrites(t, f)
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mainBody string
	conflictFound := false
	for _, n := range nodes {
		if n.Name == "original.txt" {
			mainBody = fileBody(t, s, key, n.ID)
		}
		if strings.HasPrefix(n.Name, "original (conflict ") {
			conflictFound = true
			if got := fileBody(t, s, key, n.ID); got != "stale local save" {
				t.Fatalf("conflict copy = %q", got)
			}
		}
	}
	if mainBody != "new server version" || !conflictFound {
		t.Fatalf("stale save main=%q conflict=%t nodes=%+v", mainBody, conflictFound, nodes)
	}

	source := seed("source.txt", "source", nil)
	target := seed("target.txt", "target", nil)
	if err = os.Rename(filepath.Join(mountpoint, "source.txt"), filepath.Join(mountpoint, "target.txt")); err != nil {
		t.Fatalf("committed replacement: %v", err)
	}
	nodes, err = api.Children(context.Background(), folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundSource := false
	for _, n := range nodes {
		if n.ID == source.ID && n.Name == "target.txt" {
			foundSource = true
		}
	}
	if !foundSource {
		t.Fatalf("moved source not in destination: %+v", nodes)
	}
	trash := call(t, s.server, "GET", "/api/v1/trash?folder="+folder.ID, key, nil)
	wantStatus(t, trash, 200)
	var trashDoc struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(trash.Body.Bytes(), &trashDoc); err != nil {
		t.Fatal(err)
	}
	trashedTarget, trashedFile, trashedDir := false, false, false
	for _, item := range trashDoc.Items {
		if item.ID == target.ID {
			trashedTarget = true
		}
		if item.ID == removeID || item.Name == "remove.txt" {
			trashedFile = true
		}
		if item.ID == emptyDirID || item.Name == "empty-dir" {
			trashedDir = true
		}
	}
	if !trashedTarget {
		t.Fatalf("replaced target %s was not retained in Trash: %s", target.ID, trash.Body.String())
	}
	if !trashedFile || !trashedDir {
		t.Fatalf("FUSE unlink/rmdir did not retain both nodes in Trash: file=%v dir=%v body=%s", trashedFile, trashedDir, trash.Body.String())
	}
}
