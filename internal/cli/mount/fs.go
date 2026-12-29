// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/fsutil"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
)

const (
	// inoRoot is the root directory's inode.
	inoRoot = 1
	// personalFolderName is store.PersonalFolderName: a personal folder is shown as My files.
	personalFolderName = "My files"
	// sharedFolderName is the virtual space the shared nodes are listed under.
	sharedFolderName = "Shared with me"
	// sharedKey and rootSpaceKey are the tree's own space keys. They cannot clash with a fld_ id.
	sharedKey    = "@shared"
	rootSpaceKey = "@root"
	// statfsBlockSize is the block size statfs reports.
	statfsBlockSize = 4096
	// statRefresh is the least time between two quota reads.
	statRefresh = 60 * time.Second
	// statRefusalBackoff avoids repeating quota reads a device credential cannot make.
	statRefusalBackoff = time.Hour
	// statFixedTotal is the size statfs shows before an answer, or when the caller has no quota it may read.
	statFixedTotal = 1 << 50
)

// Attr is what Lookup and Getattr answer, and what an Entry carries.
type Attr struct {
	Ino   uint64
	Dir   bool
	Size  int64
	Mtime time.Time
}

// Entry is one child of a directory, with its shown name.
type Entry struct {
	Name string
	Attr Attr
}

// Options configures a mount.
type Options struct {
	Folder       string // "" = all spaces; else a fld_ id: the root is that space's tree
	CacheDir     string // block cache directory
	CacheMax     int64  // bytes, LRU cap
	CacheOff     bool   // disable disk block reads and writes
	ReadOnly     bool
	SpoolMax     int64
	SpoolReserve int64
	SpoolQuiet   time.Duration
	Identity     string
	FreeBytes    func(string) (uint64, error)
	MetaTimeout  time.Duration // 30 s: Lookup, Getattr, Readdir, Open
	ReadTimeout  time.Duration // 60 s: each Read
	ListTTL      time.Duration // 5 min: listings of a space whose feed is healthy
	ShortTTL     time.Duration // 10 s: Shared with me, and any space whose feed is unhealthy
	FeedWait     int           // 25 (seconds, the wait= parameter)
	Notes        io.Writer     // one line per event worth telling (truncated name, feed reset), "selfcloud: " prefix
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration) error // waits between feed calls; tests pass a fake
}

// inoKey names an inode: the space it was first seen through, and the node's id ("" for the space's own entry).
type inoKey struct {
	space, node string
}

// nodeRec is what the tree knows about one inode.
type nodeRec struct {
	ino        uint64
	space      string
	node       string // "" for a space's root entry
	route      string // the id its children are listed by: a fld_ id for a space top, else the node id
	name       string
	serverName string
	dir        bool
	file       bool
	size       int64
	serverSize int64 // the size the server last gave; size is the open spool's while one lives
	mtime      time.Time
	etag       string
	parent     string
}

func (r *nodeRec) attr() Attr {
	if r.dir {
		return Attr{Ino: r.ino, Dir: true}
	}
	return Attr{Ino: r.ino, Size: r.size, Mtime: r.mtime}
}

// dirKey names one cached directory listing. parent is the id Children is called with.
type dirKey struct {
	space, parent string
}

// dir is one cached listing.
type dir struct {
	key     dirKey
	space   string
	route   string // the parent id the listing was read by
	root    bool
	entries []Entry
	byName  map[string]uint64
	fetched time.Time
	ok      bool
}

// space is one top-level space: a personal folder, a team space, or the virtual Shared with me.
type space struct {
	key             string // a fld_ id, or sharedKey
	folderID        string // "" for the virtual shared space
	name            string
	kind            string
	rootNode        string
	shared          bool
	longPoll        bool
	lastOK          time.Time
	feedNeedsRelist bool
	feed            *feedRun
	gen             uint64
}

// FS is the mount's tree. Its methods are safe for concurrent use.
type FS struct {
	api API
	o   Options
	now func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	cache *blockCache

	mu          sync.Mutex
	nextIno     uint64
	inos        map[inoKey]uint64
	recs        map[uint64]*nodeRec
	spaces      map[string]*space
	dirs        map[dirKey]*dir
	dirByParent map[string]map[dirKey]bool
	noted       map[string]bool
	pendingNote []string
	runCtx      context.Context

	fetches map[blockKey]*fetch
	sem     chan struct{}
	// cacheWrites caps the block-cache writes pending at once; a fetch that finds it full does not cache its block.
	cacheWrites chan struct{}

	statAt        time.Time
	statBackoff   time.Time
	statBusy      bool
	statKnown     bool
	statTotal     uint64
	statFree      uint64
	spoolDir      string
	spoolLock     *os.File
	spools        map[uint64]*spoolEntry
	writeHandles  map[uint64]uint64
	handleSpools  map[uint64]*spoolEntry
	nextHandle    uint64
	spoolTotal    int64
	spoolReserved int64
	uploadSem     chan struct{}
	writeResults  map[uint64]syscall.Errno
	committed     map[string]committedSpool
	quotaAt       time.Time
	quotaRead     bool
	quotaLimited  bool
	quotaFree     int64
	spoolGrowthMu sync.Mutex

	lastPieceWait time.Duration // tests shorten lastPieceWaitMax

	undos    map[string]bool // upload IDs whose undo is running (undo.go)
	undoCap  time.Duration   // tests shorten undoCapMax
	undoWait time.Duration   // tests shorten undoBackoffMin
	undoSlow time.Duration   // tests shorten undoSlowEvery

	afterTargetSettle func() // tests only: Rename calls it after settling its target
	beforeRenameSave  func() // tests only: Rename calls it between retargeting a spool and saving its record
}

type committedSpool struct {
	ETag string
	Size int64
	At   time.Time
}

// New builds the tree, checks the cache directory, and starts nothing until it is first read.
func New(api API, o Options) (*FS, error) {
	if o.CacheDir == "" {
		return nil, errors.New("the mount needs a cache directory")
	}
	if !o.ReadOnly && o.Identity == "" {
		return nil, errors.New("a writable mount needs the account identity")
	}
	if o.SpoolMax < 0 || o.SpoolReserve < 0 {
		return nil, errors.New("spool limits must not be negative")
	}
	if o.Folder != "" && !id.Valid("fld", o.Folder) {
		return nil, errors.New("the mount's folder is named by its fld_ id")
	}
	if o.MetaTimeout <= 0 {
		o.MetaTimeout = 30 * time.Second
	}
	if o.ReadTimeout <= 0 {
		o.ReadTimeout = 60 * time.Second
	}
	if o.ListTTL <= 0 {
		o.ListTTL = 5 * time.Minute
	}
	if o.ShortTTL <= 0 {
		o.ShortTTL = 10 * time.Second
	}
	if o.FeedWait <= 0 {
		o.FeedWait = 25
	}
	if o.Notes == nil {
		o.Notes = io.Discard
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = sleepFor
	}
	if o.SpoolReserve == 0 {
		o.SpoolReserve = 1 << 30
	}
	if o.SpoolQuiet < 0 {
		o.SpoolQuiet = 0
	} else if o.SpoolQuiet == 0 {
		o.SpoolQuiet = 2 * time.Second
	}
	removed := cleanupLegacyBlockCache(o.CacheDir)
	if removed > 0 {
		fmt.Fprintf(o.Notes, "selfcloud: removed %d blocks from the old shared cache\n", removed)
	}
	blocksDir := filepath.Join(o.CacheDir, "blocks")
	var cache *blockCache
	var err error
	if o.CacheOff || o.Identity == "" {
		cache = disabledBlockCache()
	} else {
		if err := os.MkdirAll(blocksDir, 0o700); err != nil {
			return nil, fmt.Errorf("create the block cache directory: %w", err)
		}
		if err := os.Chmod(blocksDir, 0o700); err != nil {
			return nil, fmt.Errorf("protect the block cache directory: %w", err)
		}
		cache, err = newBlockCache(filepath.Join(blocksDir, identityDirectoryPart(o.Identity)), o.CacheMax)
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &FS{
		api:          api,
		o:            o,
		now:          o.Now,
		ctx:          ctx,
		cancel:       cancel,
		cache:        cache,
		nextIno:      inoRoot,
		inos:         map[inoKey]uint64{},
		recs:         map[uint64]*nodeRec{},
		spaces:       map[string]*space{},
		dirs:         map[dirKey]*dir{},
		dirByParent:  map[string]map[dirKey]bool{},
		noted:        map[string]bool{},
		fetches:      map[blockKey]*fetch{},
		sem:          make(chan struct{}, 4),
		cacheWrites:  make(chan struct{}, 4),
		spools:       map[uint64]*spoolEntry{},
		writeHandles: map[uint64]uint64{},
		handleSpools: map[uint64]*spoolEntry{},
		uploadSem:    make(chan struct{}, 1),
		writeResults: map[uint64]syscall.Errno{},
		committed:    map[string]committedSpool{},
	}
	if !o.ReadOnly {
		if err := f.initSpool(); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// Close stops the feeds and in-flight fetches, and waits for their goroutines. It cancels under f.mu so that no fetch
// or feed can be added to the wait group after the wait has begun.
func (f *FS) Close() {
	f.mu.Lock()
	f.cancel()
	for _, sp := range f.spaces {
		f.stopFeedLocked(sp)
	}
	f.mu.Unlock()
	f.wg.Wait()
	if f.spoolLock != nil {
		_ = fsutil.Unlock(f.spoolLock)
		_ = f.spoolLock.Close()
		f.spoolLock = nil
	}
}

// Root returns the root directory's attributes.
func (f *FS) Root() Attr { return Attr{Ino: inoRoot, Dir: true} }

// Statfs answers the caller's quota and free bytes. It never waits for the server: it serves the last answer, or large
// fixed numbers before the first, and reads a fresh answer in the background at most once a minute.
func (f *FS) Statfs() (total, free uint64) {
	f.mu.Lock()
	total, free, known := f.statTotal, f.statFree, f.statKnown
	now := f.now()
	start := !f.statBusy && f.ctx.Err() == nil && !now.Before(f.statBackoff) && (!known || now.Sub(f.statAt) >= statRefresh)
	if start {
		f.statBusy = true
		f.wg.Add(1)
		go f.refreshUsage()
	}
	f.mu.Unlock()
	if !known {
		return statFixedTotal, statFixedTotal
	}
	return total, free
}

// refreshUsage reads the caller's quota once. A refused or failed read leaves the last answer in place.
func (f *FS) refreshUsage() {
	defer f.wg.Done()
	ctx, cancel := context.WithTimeout(f.ctx, f.o.MetaTimeout)
	defer cancel()
	u, err := f.api.Usage(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statBusy = false
	f.statAt = f.now()
	if err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) || usageUnauthorized(err) {
			f.statBackoff = f.now().Add(statRefusalBackoff)
		}
		return
	}
	f.statBackoff = time.Time{}
	if !u.Limited || u.Total <= 0 {
		f.statKnown = false
		return
	}
	free := max(u.Free, 0)
	if free > u.Total {
		free = u.Total
	}
	f.statTotal = uint64(u.Total)
	f.statFree = uint64(free)
	f.statKnown = true
}

func usageUnauthorized(err error) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.Status == 401
}

// Getattr answers ino's attributes from what is known.
func (f *FS) Getattr(ctx context.Context, ino uint64) (Attr, syscall.Errno) {
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	if ino == inoRoot {
		return f.Root(), 0
	}
	if err := mctx.Err(); err != nil {
		f.noteEvent("file details not read: the request ended: " + err.Error())
		return Attr{}, syscall.EIO
	}
	f.mu.Lock()
	rec := f.recs[ino]
	var attr Attr
	if rec != nil {
		attr = rec.attr()
		if s := f.spools[ino]; s != nil {
			attr.Size = s.Size
		}
	}
	f.mu.Unlock()
	if rec == nil {
		return Attr{}, syscall.ENOENT
	}
	return attr, 0
}

// lookupAfterListing is a test hook, nil in production: it runs in Lookup between reading the listing and taking f.mu.
var lookupAfterListing func()

// Lookup finds name under the directory parent.
func (f *FS) Lookup(ctx context.Context, parent uint64, name string) (Attr, syscall.Errno) {
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	var ino uint64
	for attempt := 0; ; attempt++ {
		d, errno := f.listing(mctx, parent)
		if errno != 0 {
			return Attr{}, errno
		}
		if hook := lookupAfterListing; hook != nil {
			hook()
		}
		f.mu.Lock()
		// A commit by this mount drops the cached listing and the spool. A listing read before that commit may lack the
		// file, so one that is no longer the cached one for its key is read again (bounded, as getListing does).
		if attempt < 2 && f.dirs[d.key] != d {
			f.mu.Unlock()
			continue
		}
		ino = d.byName[name]
		if ino == 0 {
			for candidate, r := range f.recs {
				if r.parent == d.route && r.name == name && f.spools[candidate] != nil {
					ino = candidate
					break
				}
			}
		}
		f.mu.Unlock()
		break
	}
	if ino == 0 {
		return Attr{}, syscall.ENOENT
	}
	f.mu.Lock()
	rec := f.recs[ino]
	var attr Attr
	if rec != nil {
		attr = rec.attr()
	}
	f.mu.Unlock()
	if rec == nil {
		return Attr{}, syscall.ENOENT
	}
	return attr, 0
}

// Readdir lists the directory ino.
func (f *FS) Readdir(ctx context.Context, ino uint64) ([]Entry, syscall.Errno) {
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	d, errno := f.listing(mctx, ino)
	if errno != 0 {
		return nil, errno
	}
	f.mu.Lock()
	out := append([]Entry(nil), d.entries...)
	for ino, s := range f.spools {
		if s.ParentRoute != d.route {
			continue
		}
		found := false
		mtime := time.Time{}
		if rec, ok := f.recs[ino]; ok && rec != nil {
			mtime = rec.mtime
		}
		for i := range out {
			if out[i].Name == s.Name {
				out[i] = Entry{Name: s.Name, Attr: Attr{Ino: ino, Size: s.Size, Mtime: mtime}}
				found = true
				break
			}
		}
		if !found {
			out = append(out, Entry{Name: s.Name, Attr: Attr{Ino: ino, Size: s.Size}})
		}
	}
	f.mu.Unlock()
	return out, 0
}

// listing returns the fresh listing of ino, reading it from the server when the cache is stale.
func (f *FS) listing(ctx context.Context, ino uint64) (*dir, syscall.Errno) {
	if ino == inoRoot {
		if f.o.Folder != "" {
			return f.folderRoot(ctx)
		}
		return f.spacesRoot(ctx)
	}
	f.mu.Lock()
	rec := f.recs[ino]
	var dir bool
	var spaceKey, route string
	if rec != nil {
		dir, spaceKey, route = rec.dir, rec.space, rec.route
	}
	f.mu.Unlock()
	if rec == nil {
		return nil, syscall.ENOENT
	}
	if !dir {
		return nil, syscall.ENOTDIR
	}
	return f.getListing(ctx, dirKey{space: spaceKey, parent: route}, false)
}

// folderRoot reads the top level of Options.Folder.
func (f *FS) folderRoot(ctx context.Context) (*dir, syscall.Errno) {
	f.mu.Lock()
	sp := f.spaces[f.o.Folder]
	if sp == nil {
		sp = &space{key: f.o.Folder, folderID: f.o.Folder}
		f.spaces[f.o.Folder] = sp
	}
	sp.longPoll = true
	f.startFeedLocked(sp)
	f.mu.Unlock()
	return f.getListing(ctx, dirKey{space: f.o.Folder, parent: f.o.Folder}, true)
}

// spacesRoot builds the root listing: My files, the team spaces, and Shared with me.
func (f *FS) spacesRoot(ctx context.Context) (*dir, syscall.Errno) {
	f.mu.Lock()
	if d := f.dirs[dirKey{space: rootSpaceKey}]; d != nil && d.ok && f.freshLocked(d) {
		f.mu.Unlock()
		return d, 0
	}
	f.mu.Unlock()

	folders, err := f.api.Folders(ctx)
	if err != nil {
		return nil, errnoFrom(err)
	}
	sharedOK := true
	if _, err := f.api.Shared(ctx); err != nil {
		if errors.Is(err, ErrForbidden) {
			sharedOK = false
		} else {
			return nil, errnoFrom(err)
		}
	}

	f.mu.Lock()
	if d := f.dirs[dirKey{space: rootSpaceKey}]; d != nil && d.ok && f.freshLocked(d) {
		f.mu.Unlock()
		return d, 0
	}
	d := f.commitSpacesLocked(folders, sharedOK)
	f.mu.Unlock()
	f.flushNotes()
	return d, 0
}

// commitSpacesLocked builds the root from the folders and shared flag, starts and stops feeds, and keeps the spaces.
func (f *FS) commitSpacesLocked(folders []Folder, sharedOK bool) *dir {
	taken := map[string]bool{}
	if _, sharedNameKey, err := names.Clean(sharedFolderName); err == nil {
		taken[sharedNameKey] = true
	}
	type rootItem struct {
		folderID, name, kind string
		shared               bool
	}
	var items []rootItem
	byID := map[string]Folder{}
	var personalID, firstTeamID string
	for _, folder := range folders {
		if reason := folderLeftOutReason(folder); reason != "" {
			f.noteLocked("folder", folder.ID, fmt.Sprintf("%s is left out of the mount: %s", folder.ID, reason))
			continue
		}
		if folder.Hidden {
			continue
		}
		byID[folder.ID] = folder
		if folder.Kind == "personal" && personalID == "" {
			personalID = folder.ID
			items = append(items, rootItem{folder.ID, uniqueName(personalFolderName, taken), "personal", false})
		}
	}
	for _, folder := range folders {
		if folder.Kind != "team" || folder.Hidden {
			continue
		}
		if _, ok := byID[folder.ID]; !ok {
			continue
		}
		items = append(items, rootItem{folder.ID, uniqueName(folder.Name, taken), "team", false})
		if firstTeamID == "" {
			firstTeamID = folder.ID
		}
	}
	if sharedOK {
		items = append(items, rootItem{sharedKey, sharedFolderName, "shared", true})
	}

	visible := map[string]bool{}
	for _, it := range items {
		visible[it.folderID] = true
	}
	for key, sp := range f.spaces {
		if sp.shared || visible[key] {
			continue
		}
		f.stopFeedLocked(sp)
		f.dropSpaceListingsLocked(key)
	}
	for _, it := range items {
		sp := f.spaces[it.folderID]
		if sp == nil {
			sp = &space{key: it.folderID, folderID: it.folderID}
			f.spaces[it.folderID] = sp
		}
		sp.name, sp.kind = it.name, it.kind
		if it.shared {
			sp.shared = true
			sp.folderID = ""
			sp.longPoll = false
			f.startFeedLocked(sp)
			continue
		}
		sp.shared = false
		sp.rootNode = byID[it.folderID].RootNodeID
		sp.longPoll = it.folderID == personalID || it.folderID == firstTeamID
		f.startFeedLocked(sp)
	}

	d := f.dirs[dirKey{space: rootSpaceKey}]
	if d == nil {
		d = &dir{key: dirKey{space: rootSpaceKey}, space: rootSpaceKey, root: true}
		f.dirs[d.key] = d
	}
	d.entries = d.entries[:0]
	d.byName = map[string]uint64{}
	for _, it := range items {
		route := it.folderID
		if it.shared {
			route = sharedKey
		}
		ino := f.spaceInoLocked(it.folderID, it.name, it.kind, route)
		d.entries = append(d.entries, Entry{Name: it.name, Attr: Attr{Ino: ino, Dir: true}})
		d.byName[it.name] = ino
	}
	d.fetched = f.now()
	d.ok = true
	return d
}

// spaceInoLocked returns the inode of a top-level space entry, creating its record.
func (f *FS) spaceInoLocked(key, name, kind, route string) uint64 {
	ino := f.inoLocked(inoKey{space: key})
	rec := f.recs[ino]
	if rec == nil {
		rec = &nodeRec{ino: ino, space: key}
		f.recs[ino] = rec
	}
	rec.node, rec.route, rec.name, rec.dir, rec.file = "", route, name, true, false
	rec.size, rec.mtime, rec.etag, rec.parent = 0, time.Time{}, "", ""
	return ino
}

// rootRouteLocked gives the root of a --folder mount one route value. Listings and spools name it by the folder id, the
// server by its root node; both map to the folder id. Any other route is returned unchanged.
func (f *FS) rootRouteLocked(space, route string) string {
	if sp := f.spaces[space]; sp != nil && space == f.o.Folder && sp.rootNode != "" && route == sp.rootNode {
		return space
	}
	return route
}

// newKeyLocked is the key of a file that has no server node yet; every place that builds or deletes one must come through here.
func (f *FS) newKeyLocked(space, route, name string) inoKey {
	return inoKey{space: space, node: "new:" + f.rootRouteLocked(space, route) + ":" + name}
}

// dropNewKeyLocked forgets the not-yet-committed key of a record, if it still points at ino.
func (f *FS) dropNewKeyLocked(rec *nodeRec, ino uint64) {
	key := f.newKeyLocked(rec.space, rec.parent, rec.name)
	if f.inos[key] == ino {
		delete(f.inos, key)
	}
}

// inoLocked returns the inode first seen for key, assigning the next one when it is new.
func (f *FS) inoLocked(key inoKey) uint64 {
	if ino, ok := f.inos[key]; ok {
		return ino
	}
	f.nextIno++
	ino := f.nextIno
	f.inos[key] = ino
	return ino
}

// getListing returns the fresh listing at key, or reads it and caches it. A listing the server sent while a change
// touched the space is not served: the tree asks again, because the page may already be out of date.
func (f *FS) getListing(ctx context.Context, key dirKey, root bool) (*dir, syscall.Errno) {
	for attempt := 0; ; attempt++ {
		f.mu.Lock()
		if d := f.dirs[key]; d != nil && d.ok && f.freshLocked(d) {
			f.mu.Unlock()
			return d, 0
		}
		sp := f.spaces[key.space]
		var gen uint64
		var shared bool
		if sp != nil {
			gen, shared = sp.gen, sp.shared
		}
		f.mu.Unlock()
		if sp == nil {
			return nil, syscall.ENOENT
		}

		var nodes []Node
		var err error
		if shared && key.parent == sharedKey {
			// Only the virtual root lists Shared(); a directory inside it lists by its node id.
			nodes, err = f.api.Shared(ctx)
		} else {
			nodes, err = f.api.Children(ctx, key.parent)
		}
		if err != nil {
			return nil, errnoFrom(err)
		}

		f.mu.Lock()
		if d := f.dirs[key]; d != nil && d.ok && f.freshLocked(d) {
			f.mu.Unlock()
			return d, 0
		}
		if sp.gen != gen {
			if attempt < 2 {
				f.mu.Unlock()
				continue
			}
			// The space kept changing under every attempt. Serve the page that
			// was read rather than failing the caller, but do not keep it: it
			// may already be stale, so the next access asks again.
			d := &dir{key: key, space: key.space, route: key.parent, root: root}
			f.fillLocked(d, nodes, sp)
			d.ok = true
			d.fetched = f.now()
			f.mu.Unlock()
			f.flushNotes()
			return d, 0
		}
		d := f.dirs[key]
		if d == nil {
			d = &dir{key: key, space: key.space, route: key.parent, root: root}
			f.dirs[key] = d
		}
		d.root = root
		f.fillLocked(d, nodes, sp)
		d.ok = true
		d.fetched = f.now()
		f.mu.Unlock()
		f.flushNotes()
		return d, 0
	}
}

// fillLocked turns a listing's nodes into entries, assigning inodes and shown names.
func (f *FS) fillLocked(d *dir, nodes []Node, sp *space) {
	d.entries = d.entries[:0]
	d.byName = map[string]uint64{}
	var valid []Node
	for _, n := range nodes {
		if n.Kind != "dir" && n.Kind != "file" {
			continue
		}
		if reason := leftOutReason(n); reason != "" {
			f.noteLocked("leftout", n.ID, fmt.Sprintf("%s is left out of the mount: %s", n.ID, reason))
			continue
		}
		valid = append(valid, n)
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i].ID < valid[j].ID })
	shown := assignNames(valid)
	for _, n := range valid {
		key := inoKey{space: d.space, node: n.ID}
		ino := f.inoLocked(key)
		rec := f.recs[ino]
		if rec == nil {
			rec = &nodeRec{ino: ino, space: d.space}
			f.recs[ino] = rec
		}
		rec.node, rec.route, rec.name, rec.serverName, rec.parent = n.ID, n.ID, shown[n.ID], n.Name, n.ParentID
		rec.dir, rec.file = n.Kind == "dir", n.Kind == "file"
		rec.etag = n.ETag
		if rec.dir {
			rec.size, rec.mtime = 0, time.Time{}
		} else {
			rec.size, rec.mtime = n.Size, n.ModifiedAt
			rec.serverSize = n.Size
		}
		if spool := f.spools[ino]; spool != nil {
			rec.size = spool.Size
		}
		d.entries = append(d.entries, Entry{Name: shown[n.ID], Attr: rec.attr()})
		d.byName[shown[n.ID]] = ino
		if len(n.Name) > maxNameBytes {
			f.noteLocked("longname", n.ID, fmt.Sprintf("the name of %s is longer than %d bytes; it is shown as %s",
				n.ID, maxNameBytes, shown[n.ID]))
		}
	}

	actual := d.route
	if !sp.shared && d.route == sp.folderID {
		actual = sp.rootNode
		if actual == "" && len(nodes) > 0 {
			actual = nodes[0].ParentID
			sp.rootNode = actual
		}
	}
	f.aliasLocked(d.route, d.key)
	if actual != "" && actual != d.route {
		f.aliasLocked(actual, d.key)
	}
}

// aliasLocked records that a change whose parent is parent may drop the listing key.
func (f *FS) aliasLocked(parent string, key dirKey) {
	if parent == "" {
		return
	}
	set := f.dirByParent[parent]
	if set == nil {
		set = map[dirKey]bool{}
		f.dirByParent[parent] = set
	}
	set[key] = true
}

// freshLocked reports whether a listing may still be served.
func (f *FS) freshLocked(d *dir) bool {
	if d == nil || !d.ok {
		return false
	}
	now := f.now()
	ttl := f.o.ShortTTL
	switch {
	case d.root && f.o.Folder == "":
	case d.space == sharedKey:
	default:
		if sp := f.spaces[d.space]; sp != nil && !sp.lastOK.IsZero() &&
			now.Sub(sp.lastOK) < 2*time.Duration(f.o.FeedWait+5)*time.Second {
			ttl = f.o.ListTTL
		}
	}
	return now.Sub(d.fetched) < ttl
}

// dropSpaceListingsLocked forgets every listing of a space.
func (f *FS) dropSpaceListingsLocked(spaceKey string) {
	for key := range f.dirs {
		if key.space == spaceKey {
			delete(f.dirs, key)
		}
	}
}

// noteLocked queues a note for a node and kind once. It runs with f.mu held, so the writer, which may block, is fed
// later by flushNotes after the lock is released.
func (f *FS) noteLocked(kind, nodeID, msg string) {
	key := kind + "\x00" + nodeID
	if f.noted[key] {
		return
	}
	f.noted[key] = true
	f.pendingNote = append(f.pendingNote, msg)
}

// noteEventLocked queues a note about the mount itself.
func (f *FS) noteEventLocked(msg string) {
	f.pendingNote = append(f.pendingNote, msg)
}

// flushNotes writes the notes queued under f.mu. The caller must not hold f.mu, because the writer may block.
func (f *FS) flushNotes() {
	f.mu.Lock()
	notes := f.pendingNote
	f.pendingNote = nil
	f.mu.Unlock()
	for _, msg := range notes {
		_, _ = fmt.Fprintf(f.o.Notes, "selfcloud: %s\n", output.Clean(msg))
	}
}

// folderLeftOutReason says why a space cannot be shown at all, or "" when it can.
func folderLeftOutReason(folder Folder) string {
	if !id.Valid("fld", folder.ID) {
		return "its id is not valid"
	}
	if _, _, err := names.Clean(folder.Name); err != nil {
		return "its name cannot be shown"
	}
	return ""
}

// errnoFrom maps an API error to the errno the tree returns.
func errnoFrom(err error) syscall.Errno {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrNotFound):
		return syscall.ENOENT
	case errors.Is(err, ErrForbidden):
		return syscall.EACCES
	default:
		return syscall.EIO
	}
}

// sleepFor waits d, or until ctx ends.
func sleepFor(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
