// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"io"
	"net/http/httptrace"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

// fakeAPI is the API the unit tests drive. Its listings and folders are in memory, its reads run a callback, and its
// feeds block until a test gives them a script.
type fakeAPI struct {
	mu sync.Mutex

	folders      []Folder
	foldersErr   error
	foldersCalls int

	shared      []Node
	sharedErr   error
	sharedCalls int

	children          map[string][]Node
	childrenErr       map[string]error
	childrenCalls     map[string]int
	childrenFn        func(ctx context.Context, parent string) ([]Node, error)
	createDirectoryFn func(context.Context, string, string, string) (Node, error)
	moveNodeFn        func(context.Context, string, string, MoveTarget) (Node, error)
	deleteNodeFn      func(context.Context, string, string) error
	moveTargets       []MoveTarget
	deleteNodes       []string
	deleteEtags       []string

	readFn          func(ctx context.Context, nodeID, etag string, off, n int64) ([]byte, error)
	readCalls       int
	readInFlight    int
	maxReadInFlight int

	startFn   func(ctx context.Context, folderID string) (string, error)
	changesFn func(ctx context.Context, folderID, cursor string, wait int) (Feed, error)

	usageFn             func(ctx context.Context) (Usage, error)
	usageErr            error
	usageCalls          int
	uploads             map[string][]byte
	uploadSizes         map[string]int64
	createUploadFn      func(context.Context, UploadTarget, int64) (string, error)
	uploadPieceBeforeFn func(context.Context, string, int64, int64)
	// uploadPieceAfterFn runs once the server has handled a piece and before its answer returns; a non-nil error is
	// the answer instead, as a dropped connection would be. pieceETagFn names the ETag the answer to a piece carries.
	uploadPieceAfterFn func(context.Context, string, int64, int64) error
	pieceETagFn        func(key string) string
	offsetCalls        int
	// commitAfterFn runs once the server has handled a commit and before its answer returns; a non-nil error is the
	// answer instead.
	commitAfterFn  func(ctx context.Context, key string) error
	createZeroNode string
	createZeroETag string
	uploadOffsetFn func(context.Context, string) (int64, error)
	uploadPieceFn  func(context.Context, string, int64, io.Reader, int64) (int64, string, error)
	commitUploadFn func(context.Context, string, string, string, *string) (string, error)
	deleteUploadFn func(context.Context, string) error
	// checkUploadFn answers CheckUpload; without it every upload is gone.
	checkUploadFn func(context.Context, string) (UploadStatus, error)
	checkCalls    []string
	maxPiece      int64
	createTargets []UploadTarget
	commitCalls   []UploadTarget
	deleteCalls   []string
	uploadSeq     int
}

func (a *fakeAPI) CreateDirectory(ctx context.Context, folder, parent, name string) (Node, error) {
	a.mu.Lock()
	fn := a.createDirectoryFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, folder, parent, name)
	}
	return Node{ID: id.New("nod"), ParentID: parent, Name: name, Kind: "dir", ETag: `"v1"`}, nil
}
func (a *fakeAPI) MoveNode(ctx context.Context, nodeID, etag string, target MoveTarget) (Node, error) {
	a.mu.Lock()
	a.moveTargets = append(a.moveTargets, target)
	fn := a.moveNodeFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, nodeID, etag, target)
	}
	return Node{ID: nodeID, ParentID: target.Parent, Name: target.Name, Kind: "file", ETag: etag}, nil
}
func (a *fakeAPI) DeleteNode(ctx context.Context, nodeID, etag string) error {
	a.mu.Lock()
	a.deleteNodes = append(a.deleteNodes, nodeID)
	a.deleteEtags = append(a.deleteEtags, etag)
	fn := a.deleteNodeFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, nodeID, etag)
	}
	return nil
}

func newFake() *fakeAPI {
	return &fakeAPI{
		children:      map[string][]Node{},
		childrenErr:   map[string]error{},
		childrenCalls: map[string]int{},
		uploads:       map[string][]byte{}, uploadSizes: map[string]int64{}, maxPiece: 8 << 20,
	}
}

func (a *fakeAPI) uploadParentKey(target UploadTarget) string {
	parent := target.Parent
	if parent == "" {
		return target.Folder
	}
	for _, folder := range a.folders {
		if parent == folder.RootNodeID {
			return folder.ID
		}
	}
	return parent
}

func (a *fakeAPI) Folders(ctx context.Context) ([]Folder, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.foldersCalls++
	return append([]Folder(nil), a.folders...), a.foldersErr
}

func (a *fakeAPI) Shared(ctx context.Context) ([]Node, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sharedCalls++
	return append([]Node(nil), a.shared...), a.sharedErr
}

func (a *fakeAPI) Children(ctx context.Context, parent string) ([]Node, error) {
	a.mu.Lock()
	a.childrenCalls[parent]++
	fn := a.childrenFn
	nodes := append([]Node(nil), a.children[parent]...)
	err := a.childrenErr[parent]
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, parent)
	}
	return nodes, err
}

func (a *fakeAPI) ReadRange(ctx context.Context, nodeID, etag string, off, n, size int64) ([]byte, error) {
	a.mu.Lock()
	a.readCalls++
	a.readInFlight++
	if a.readInFlight > a.maxReadInFlight {
		a.maxReadInFlight = a.readInFlight
	}
	fn := a.readFn
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.readInFlight--
		a.mu.Unlock()
	}()
	if fn != nil {
		return fn(ctx, nodeID, etag, off, n)
	}
	return make([]byte, n), nil
}

func (a *fakeAPI) ChangesStart(ctx context.Context, folderID string) (string, error) {
	a.mu.Lock()
	fn := a.startFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, folderID)
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (a *fakeAPI) Changes(ctx context.Context, folderID, cursor string, wait int) (Feed, error) {
	a.mu.Lock()
	fn := a.changesFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, folderID, cursor, wait)
	}
	<-ctx.Done()
	return Feed{}, ctx.Err()
}

func (a *fakeAPI) Usage(ctx context.Context) (Usage, error) {
	a.mu.Lock()
	a.usageCalls++
	fn, err := a.usageFn, a.usageErr
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return Usage{}, err
}

func (a *fakeAPI) CreateUpload(ctx context.Context, target UploadTarget, size int64) (string, string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.createTargets = append(a.createTargets, target)
	parent := a.uploadParentKey(target)
	if size == 0 && a.createZeroNode != "" {
		return "", a.createZeroNode, a.createZeroETag, nil
	}
	if target.OnConflict == "fail" {
		for _, n := range a.children[parent] {
			if n.Name == target.Name {
				return "", "", "", ErrNameTaken
			}
		}
	}
	if a.uploadSizes == nil {
		a.uploadSizes = map[string]int64{}
	}
	if a.createUploadFn != nil {
		key, err := a.createUploadFn(ctx, target, size)
		if err == nil {
			a.uploadSizes[key] = size
		}
		return key, "", "", err
	}
	a.uploadSeq++
	key := "upl_test" + string(rune('a'+a.uploadSeq%26))
	a.uploads[key] = nil
	a.uploadSizes[key] = size
	return key, "", "", nil
}
func (a *fakeAPI) UploadOffset(ctx context.Context, key string) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.offsetCalls++
	if a.uploadOffsetFn != nil {
		return a.uploadOffsetFn(ctx, key)
	}
	b, ok := a.uploads[key]
	if !ok {
		return 0, ErrGone
	}
	return int64(len(b)), nil
}
func (a *fakeAPI) UploadPiece(ctx context.Context, key string, off int64, part []byte) (int64, string, string, error) {
	a.mu.Lock()
	before := a.uploadPieceBeforeFn
	after := a.uploadPieceAfterFn
	a.mu.Unlock()
	if before != nil {
		before(ctx, key, off, int64(len(part)))
	}
	// Until the body is fully written the server has not got the piece: a cancelled request stores nothing.
	if err := ctx.Err(); err != nil {
		return 0, "", "", err
	}
	if trace := httptrace.ContextClientTrace(ctx); trace != nil && trace.WroteRequest != nil {
		trace.WroteRequest(httptrace.WroteRequestInfo{})
	}
	next, node, etag, err := a.uploadPiece(ctx, key, off, part)
	if after != nil {
		if aerr := after(ctx, key, off, int64(len(part))); aerr != nil {
			return 0, "", "", aerr
		}
	}
	return next, node, etag, err
}

func (a *fakeAPI) uploadPiece(ctx context.Context, key string, off int64, part []byte) (int64, string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn := a.uploadPieceFn
	if fn != nil {
		next, node, err := fn(ctx, key, off, bytes.NewReader(part), int64(len(part)))
		etag := `"v3"`
		if a.pieceETagFn != nil {
			etag = a.pieceETagFn(key)
		}
		return next, node, etag, err
	}
	b, ok := a.uploads[key]
	if !ok {
		return 0, "", "", ErrGone
	}
	if int64(len(b)) != off {
		return int64(len(b)), "", "", ErrConflict
	}
	a.uploads[key] = append(b, part...)
	if len(a.createTargets) > 0 {
		target := a.createTargets[len(a.createTargets)-1]
		if int64(len(a.uploads[key])) == a.uploadSizes[key] && target.OnConflict != "" {
			parent, name := a.uploadParentKey(target), target.Name
			nameExists, etagMatches := false, false
			for _, n := range a.children[parent] {
				if n.Name != name {
					continue
				}
				nameExists = true
				if n.ETag == target.IfMatch {
					etagMatches = true
				}
			}
			if nameExists && target.OnConflict == "replace" && target.IfMatch != "" && !etagMatches {
				return int64(len(a.uploads[key])), "", "", &client.APIError{Status: 412, Details: map[string]any{"state": "awaiting_commit"}}
			}
			if nameExists && target.OnConflict != "replace" {
				return int64(len(a.uploads[key])), "", "", &client.APIError{Status: 409, Details: map[string]any{"state": "awaiting_commit"}}
			}
		}
	}
	if len(a.createTargets) > 0 {
		target := a.createTargets[len(a.createTargets)-1]
		if int64(len(a.uploads[key])) == a.uploadSizes[key] && target.OnConflict != "" {
			data := a.uploads[key]
			parent, name := a.uploadParentKey(target), target.Name
			nodes := a.children[parent]
			var nodeID string
			for i := range nodes {
				if nodes[i].Name == name && target.OnConflict == "replace" {
					if target.IfMatch != "" && nodes[i].ETag != target.IfMatch {
						continue
					}
					nodes[i].Size = int64(len(data))
					nodes[i].ETag = `"v2"`
					nodeID = nodes[i].ID
					break
				}
			}
			if nodeID == "" {
				nodeID = id.New("nod")
				nodes = append(nodes, Node{ID: nodeID, ParentID: parent, Name: name, Kind: "file", ETag: `"v1"`, Size: int64(len(data)), ModifiedAt: time.Now()})
			}
			a.children[parent] = nodes
			delete(a.uploads, key)
			delete(a.uploadSizes, key)
			var etag string
			for _, node := range nodes {
				if node.ID == nodeID {
					etag = node.ETag
					break
				}
			}
			return int64(len(data)), nodeID, etag, nil
		}
	}
	return int64(len(a.uploads[key])), "", "", nil
}
func (a *fakeAPI) CommitUpload(ctx context.Context, key, name, onConflict string, ifMatch *string) (string, string, error) {
	node, etag, err := a.commitUpload(ctx, key, name, onConflict, ifMatch)
	a.mu.Lock()
	after := a.commitAfterFn
	a.mu.Unlock()
	if after != nil {
		if aerr := after(ctx, key); aerr != nil {
			return "", "", aerr
		}
	}
	return node, etag, err
}

func (a *fakeAPI) commitUpload(ctx context.Context, key, name, onConflict string, ifMatch *string) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.commitCalls = append(a.commitCalls, UploadTarget{Name: name, OnConflict: onConflict})
	if a.commitUploadFn != nil {
		node, err := a.commitUploadFn(ctx, key, name, onConflict, ifMatch)
		etag := `"v4"`
		if a.pieceETagFn != nil {
			etag = a.pieceETagFn(key)
		}
		return node, etag, err
	}
	data, ok := a.uploads[key]
	if !ok {
		return "", "", ErrGone
	}
	if len(a.createTargets) > 0 {
		target := a.createTargets[len(a.createTargets)-1]
		if name == "" {
			name = target.Name
		}
		parent := a.uploadParentKey(target)
		nodes := a.children[parent]
		replaced, nameExists, preconditionFailed := false, false, false
		var committedNode string
		for i := range nodes {
			if nodes[i].Name == name && onConflict == "replace" {
				nameExists = true
				if ifMatch != nil && *ifMatch != "" && nodes[i].ETag != *ifMatch {
					preconditionFailed = true
					continue
				}
				nodes[i].Size = int64(len(data))
				nodes[i].ETag = `"v2"`
				committedNode = nodes[i].ID
				replaced = true
				break
			}
		}
		if !replaced {
			if preconditionFailed {
				return "", "", ErrPrecondition
			}
			for _, n := range nodes {
				if n.Name == name {
					nameExists = true
				}
			}
			if nameExists {
				return "", "", ErrNameTaken
			}
			committedNode = id.New("nod")
			nodes = append(nodes, Node{ID: committedNode, ParentID: parent, Name: name, Kind: "file", ETag: `"v1"`, Size: int64(len(data)), ModifiedAt: time.Now()})
		}
		a.children[parent] = nodes
		delete(a.uploads, key)
		delete(a.uploadSizes, key)
		return committedNode, `"v4"`, nil
	}
	delete(a.uploads, key)
	delete(a.uploadSizes, key)
	return id.New("nod"), `"v4"`, nil
}
func (a *fakeAPI) DeleteUpload(ctx context.Context, key string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.deleteCalls = append(a.deleteCalls, key)
	delete(a.uploads, key)
	if a.deleteUploadFn != nil {
		return a.deleteUploadFn(ctx, key)
	}
	return nil
}
func (a *fakeAPI) CheckUpload(ctx context.Context, key string) (UploadStatus, error) {
	a.mu.Lock()
	a.checkCalls = append(a.checkCalls, key)
	fn := a.checkUploadFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, key)
	}
	return UploadStatus{}, ErrGone
}
func (a *fakeAPI) MaxPiece(ctx context.Context) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.maxPiece <= 0 {
		return 8 << 20, nil
	}
	return a.maxPiece, nil
}

func (a *fakeAPI) calls(parent string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.childrenCalls[parent]
}

func (a *fakeAPI) reads() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.readCalls
}

func (a *fakeAPI) usageCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.usageCalls
}

// fakeClock is the injected clock: tests move it by hand and see the waits the feeds ask for.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
	hook   func(ctx context.Context, d time.Duration) error
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	hook := c.hook
	c.mu.Unlock()
	if hook != nil {
		return hook(ctx, d)
	}
	return nil
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) waits() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

// testFS builds an FS with sensible defaults and closes it after the test.
func testFS(t *testing.T, api API, o Options) *FS {
	t.Helper()
	if o.SpoolQuiet == 0 {
		o.SpoolQuiet = -1
	}
	clock := newFakeClock()
	if o.CacheDir == "" {
		o.CacheDir = t.TempDir()
	}
	if o.CacheMax == 0 {
		o.CacheMax = 10 << 20
	}
	if o.Identity == "" {
		o.Identity = "https://drive.test\x00user:usr_test"
	}
	if o.MetaTimeout == 0 {
		o.MetaTimeout = 100 * time.Millisecond
	}
	if o.ReadTimeout == 0 {
		o.ReadTimeout = 100 * time.Millisecond
	}
	if o.ListTTL == 0 {
		o.ListTTL = 5 * time.Minute
	}
	if o.ShortTTL == 0 {
		o.ShortTTL = 10 * time.Second
	}
	if o.FeedWait == 0 {
		o.FeedWait = 25
	}
	if o.Now == nil {
		o.Now = clock.Now
	}
	if o.Sleep == nil {
		o.Sleep = clock.Sleep
	}
	f, err := New(api, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// runMount keeps the mount's feeds running for the test and stops them at cleanup.
func runMount(t *testing.T, f *FS) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// nodeAt makes a file node with a valid id and etag.
func fileNode(name string, size int64) Node {
	return Node{ID: id.New("nod"), Name: name, Kind: "file", Size: size, ETag: `"v1"`,
		ModifiedAt: time.Unix(1700000000, 0).UTC()}
}

func dirNode(name, parent string) Node {
	return Node{ID: id.New("nod"), Name: name, Kind: "dir", ParentID: parent}
}

// personalFolder is one personal space with a root node.
func personalFolder() Folder {
	return Folder{ID: id.New("fld"), Name: "Personal", Kind: "personal", RootNodeID: id.New("nod")}
}

func teamFolder(name string) Folder {
	return Folder{ID: id.New("fld"), Name: name, Kind: "team", RootNodeID: id.New("nod")}
}

// rootEntries reads a directory into a name map.
func rootEntries(t *testing.T, f *FS, ino uint64) map[string]Entry {
	t.Helper()
	entries, errno := f.Readdir(context.Background(), ino)
	if errno != 0 {
		t.Fatalf("Readdir(%d) errno %v", ino, errno)
	}
	out := make(map[string]Entry, len(entries))
	for _, e := range entries {
		out[e.Name] = e
	}
	return out
}

// notes returns what the mount has written to its Notes writer.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func notesOf(buf *lockedBuffer) string { return buf.String() }
