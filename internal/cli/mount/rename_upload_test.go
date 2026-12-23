// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// uploadServer models a server that names an upload when it is created and completes it on its last piece.
type uploadServer struct {
	mu    sync.Mutex
	nodes []*Node
	data  map[string]string
	ups   map[string]*pendingUpload
	seq   int
	// failNext makes the next piece fail with a transient error, before it reaches the server.
	failNext atomic.Bool
}

type pendingUpload struct {
	target UploadTarget
	data   []byte
	size   int64
}

func newUploadServer(api *fakeAPI, folderID string, existing ...Node) *uploadServer {
	s := &uploadServer{data: map[string]string{}, ups: map[string]*pendingUpload{}}
	api.children[folderID] = append([]Node(nil), existing...)
	for i := range existing {
		n := existing[i]
		s.nodes = append(s.nodes, &n)
		s.data[n.ID] = "old"
	}
	api.createUploadFn = func(_ context.Context, tgt UploadTarget, size int64) (string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seq++
		key := id.New("upl")
		s.ups[key] = &pendingUpload{target: tgt, size: size}
		api.uploads[key] = nil
		return key, nil
	}
	api.uploadPieceFn = func(_ context.Context, key string, off int64, r io.Reader, n int64) (int64, string, error) {
		b, _ := io.ReadAll(r)
		if s.failNext.CompareAndSwap(true, false) {
			return off, "", ErrTransient
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		up := s.ups[key]
		if up == nil {
			return 0, "", ErrGone
		}
		up.data = append(up.data, b...)
		api.uploads[key] = up.data
		if int64(len(up.data)) < up.size {
			return off + int64(len(b)), "", nil
		}
		delete(s.ups, key)
		for _, n := range s.nodes {
			if n.Name == up.target.Name {
				if up.target.OnConflict != "replace" {
					return 0, "", ErrNameTaken
				}
				s.data[n.ID] = string(up.data)
				return off + int64(len(b)), n.ID, nil
			}
		}
		node := &Node{ID: id.New("nod"), Name: up.target.Name, Kind: "file", ETag: `"v1"`}
		s.nodes = append(s.nodes, node)
		s.data[node.ID] = string(up.data)
		return off + int64(len(b)), node.ID, nil
	}
	api.deleteUploadFn = func(_ context.Context, key string) error {
		s.mu.Lock()
		delete(s.ups, key)
		s.mu.Unlock()
		return nil
	}
	api.moveNodeFn = func(_ context.Context, nodeID, etag string, t MoveTarget) (Node, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, n := range s.nodes {
			if n.Name == t.Name && n.ID != nodeID {
				if t.OnConflict != "replace" {
					return Node{}, ErrNameTaken
				}
				s.nodes = append(s.nodes[:i], s.nodes[i+1:]...)
				break
			}
		}
		for _, n := range s.nodes {
			if n.ID == nodeID {
				n.Name = t.Name
				return Node{ID: nodeID, Name: t.Name, Kind: "file", ETag: etag}, nil
			}
		}
		return Node{}, ErrGone
	}
	return s
}

// state lists "name=content" for every node, sorted.
func (s *uploadServer) state() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, n := range s.nodes {
		out = append(out, n.Name+"="+s.data[n.ID])
	}
	sort.Strings(out)
	return out
}

func (s *uploadServer) wantState(t *testing.T, want ...string) {
	t.Helper()
	got := s.state()
	if len(got) != len(want) {
		t.Fatalf("server holds %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("server holds %q, want %q", got, want)
		}
	}
}

// blockFirstPiece parks the first piece upload until release is closed and reports when it is parked.
func blockFirstPiece(api *fakeAPI) (entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}, 1), make(chan struct{})
	var once atomic.Bool
	api.uploadPieceBeforeFn = func(context.Context, string, int64, int64) {
		if once.CompareAndSwap(false, true) {
			entered <- struct{}{}
			<-release
		}
	}
	return entered, release
}

// subdir makes a directory under the personal root so uploads there carry a real parent node, not the folder-root form.
func subdir(t *testing.T, f *FS, parent uint64) (uint64, string) {
	t.Helper()
	attr, e := f.Mkdir(context.Background(), parent, "d")
	if e != 0 {
		t.Fatal(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return attr.Ino, f.recs[attr.Ino].node
}

func uploadTreeOpts() Options {
	return Options{SpoolQuiet: 0, SpoolReserve: 0, MetaTimeout: 5 * time.Second, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
}

func waitEntered(t *testing.T, entered chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upload never reached its piece")
	}
}

// Editor safe save: the temporary file is renamed over the document while its bytes still upload.
func TestRenameOverExistingWhileUploadingReplacesIt(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	api.maxPiece = 4
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID, fileNode("doc", 3))
	entered, release := blockFirstPiece(api)
	ctx := context.Background()
	_, h, e := f.Create(ctx, parent, "doc.tmp")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "newcontent")
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitEntered(t, entered)
	if e = f.Rename(ctx, parent, "doc.tmp", parent, "doc", 0); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	close(release)
	waitNoPending(t, f)
	srv.wantState(t, "doc=newcontent")
}

// A plain same-folder rename while the upload runs must reach the server.
func TestRenameWhileUploadingKeepsNewName(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	api.maxPiece = 4
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID)
	entered, release := blockFirstPiece(api)
	ctx := context.Background()
	_, h, e := f.Create(ctx, parent, "a.tmp")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "newcontent")
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitEntered(t, entered)
	if e = f.Rename(ctx, parent, "a.tmp", parent, "a", 0); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	close(release)
	waitNoPending(t, f)
	srv.wantState(t, "a=newcontent")
}

// lastPieceRename parks the only piece of "name" (the last one), renames it while parked, and returns how long the
// rename took. release unparks the piece.
func lastPieceRename(t *testing.T, f *FS, api *fakeAPI, parent uint64, from, to string, release chan struct{}, entered chan struct{}) {
	t.Helper()
	ctx := context.Background()
	waitEntered(t, entered)
	started := time.Now()
	if e := f.Rename(ctx, parent, from, parent, to, 0); e != 0 {
		close(release)
		t.Fatalf("rename = %v", e)
	}
	if d := time.Since(started); d >= time.Second {
		close(release)
		t.Fatalf("rename waited %v for the last piece", d)
	}
	close(release)
}

func putFile(t *testing.T, f *FS, parent uint64, name, content string) {
	t.Helper()
	_, h, e := f.Create(context.Background(), parent, name)
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, content)
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
}

// The rename arrives while the last piece is on the wire; it returns at once and the finished node is moved.
func TestRenameDuringLastPieceRenamesFinishedNode(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID)
	entered, release := blockFirstPiece(api)
	putFile(t, f, parent, "a.tmp", "abc")
	lastPieceRename(t, f, api, parent, "a.tmp", "a", release, entered)
	waitNoPending(t, f)
	srv.wantState(t, "a=abc")
}

// Safe save with the rename landing on the last piece: the existing document is replaced.
func TestRenameOverExistingDuringLastPiece(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID, fileNode("doc", 3))
	entered, release := blockFirstPiece(api)
	putFile(t, f, parent, "doc.tmp", "newcontent")
	lastPieceRename(t, f, api, parent, "doc.tmp", "doc", release, entered)
	waitNoPending(t, f)
	srv.wantState(t, "doc=newcontent")
}

// The last piece fails after the rename: the retry uploads under the new name.
func TestRenameDuringLastPieceThatFailsUsesNewName(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID)
	srv.failNext.Store(true)
	entered, release := blockFirstPiece(api)
	putFile(t, f, parent, "a.tmp", "abc")
	lastPieceRename(t, f, api, parent, "a.tmp", "a", release, entered)
	waitNoPending(t, f)
	srv.wantState(t, "a=abc")
}

// Before the upload exists there is nothing to restart: one session, created under the final name.
func TestRenameBeforeUploadStartsDoesNotRestart(t *testing.T) {
	f, api, root := writeTree(t, uploadTreeOpts())
	parent, dirNodeID := subdir(t, f, root)
	srv := newUploadServer(api, dirNodeID)
	ctx := context.Background()
	_, h, e := f.Create(ctx, parent, "a.tmp")
	if e != 0 {
		t.Fatal(e)
	}
	writeAll(t, f, h, "abc")
	if e = f.Rename(ctx, parent, "a.tmp", parent, "a", 0); e != 0 {
		t.Fatalf("rename = %v", e)
	}
	if e = f.Release(h); e != 0 {
		t.Fatal(e)
	}
	waitNoPending(t, f)
	srv.wantState(t, "a=abc")
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.createTargets) != 1 || api.createTargets[0].Name != "a" {
		t.Fatalf("uploads created = %+v, want one under a", api.createTargets)
	}
}

// Safe save while the last piece is on the wire, and another client changes (or removes) doc before the reply.
func TestRenameDuringLastPieceDoesNotReplaceNewerTarget(t *testing.T) {
	for _, vanish := range []bool{false, true} {
		name := "target changed"
		if vanish {
			name = "target vanished"
		}
		t.Run(name, func(t *testing.T) {
			var noted lockedBuffer
			opts := uploadTreeOpts()
			opts.Notes = &noted
			f, api, root := writeTree(t, opts)
			parent, dirNodeID := subdir(t, f, root)
			srv := newUploadServer(api, dirNodeID, fileNode("doc", 3))
			entered, release := blockFirstPiece(api)
			putFile(t, f, parent, "doc.tmp", "newcontent")
			waitEntered(t, entered)
			started := time.Now()
			if e := f.Rename(context.Background(), parent, "doc.tmp", parent, "doc", 0); e != 0 {
				close(release)
				t.Fatalf("rename = %v", e)
			}
			if d := time.Since(started); d >= time.Second {
				close(release)
				t.Fatalf("rename waited %v for the last piece", d)
			}
			// The other client's save (or delete) lands before the reply.
			api.mu.Lock()
			srv.mu.Lock()
			if vanish {
				api.children[dirNodeID] = nil
				srv.nodes = srv.nodes[1:]
			} else {
				api.children[dirNodeID][0].ETag = `"v2"`
				srv.data[srv.nodes[0].ID] = "theirs"
			}
			srv.mu.Unlock()
			api.mu.Unlock()
			close(release)
			waitNoPending(t, f)
			got := srv.state()
			var copyContent, docContent string
			for _, g := range got {
				switch {
				case strings.HasPrefix(g, "doc="):
					docContent = strings.TrimPrefix(g, "doc=")
				case strings.Contains(g, "conflict"):
					copyContent = g[strings.Index(g, "=")+1:]
				}
			}
			wantDoc := "theirs"
			if vanish {
				wantDoc = ""
			}
			if docContent != wantDoc || copyContent != "newcontent" || len(got) != map[bool]int{false: 2, true: 1}[vanish] {
				t.Fatalf("server holds %q; want doc=%q and one conflict copy of newcontent", got, wantDoc)
			}
			if !strings.Contains(noted.String(), "saved as") {
				t.Fatalf("no note about the conflict copy: %q", noted.String())
			}
		})
	}
}
