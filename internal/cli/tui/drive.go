// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/profile"
)

type drive struct{ conn *conn.Conn }

func (d drive) Home(ctx context.Context) (string, error) {
	if d.conn.Kind != profile.KindDevice {
		return "", nil
	}
	return files.OwnFolderID(ctx, d.conn)
}

func (d drive) Spaces(ctx context.Context) ([]Space, error) {
	entries, err := files.Folders(ctx, d.conn)
	if err != nil {
		return nil, err
	}
	spaces := make([]Space, 0, len(entries))
	for _, e := range entries {
		spaces = append(spaces, Space{ID: e.ID, Name: e.Name, Kind: e.Kind, Role: e.Role})
	}
	return spaces, nil
}

func (d drive) List(ctx context.Context, spaceID, dir string) ([]Item, error) {
	entries, err := files.ReadDir(ctx, d.conn, spaceID, dir)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(entries))
	for _, e := range entries {
		modified, _ := time.Parse(time.RFC3339Nano, e.Modified)
		items = append(items, Item{ID: e.ID, Name: e.Name, Dir: e.Kind == "dir", Size: e.Size, Modified: modified})
	}
	return items, nil
}

// Mkdir makes the folder with the path form of mkdir; a name the dialog would refuse is refused here too, as path.Join
// would read ".." as the parent.
func (d drive) Mkdir(ctx context.Context, spaceID, dir, name string) error {
	if why := nameProblem(name); why != "" {
		return errors.New(why)
	}
	_, err := files.Drive{C: d.conn}.Mkdir(ctx, files.MkdirOptions{FolderID: spaceID, Path: path.Join(dir, name)})
	return err
}

// MkdirIn makes the folder name in the directory node parentID, in the drive folder folderID, for a folder opened by
// its node id.
func (d drive) MkdirIn(ctx context.Context, folderID, parentID, name string) error {
	if why := nameProblem(name); why != "" {
		return errors.New(why)
	}
	_, err := files.Drive{C: d.conn}.Mkdir(ctx, files.MkdirOptions{FolderID: folderID, ParentID: parentID, Name: name})
	return err
}

// ListNode reads every page of a directory node's children, as List does for a folder path.
func (d drive) ListNode(ctx context.Context, id string) ([]Item, error) {
	drive := files.Drive{C: d.conn}
	var items []Item
	cursor := ""
	for {
		page, err := drive.Children(ctx, id, cursor)
		if err != nil {
			return nil, err
		}
		for _, node := range page.Items {
			items = append(items, listItem(node))
		}
		if page.Next == "" {
			return items, nil
		}
		cursor = page.Next
	}
}

func (d drive) Rename(ctx context.Context, id, name string) error {
	_, err := files.Drive{C: d.conn}.Rename(ctx, id, name)
	return err
}

func (d drive) Trash(ctx context.Context, id string) error {
	return files.Drive{C: d.conn}.Trash(ctx, id)
}

// ListItems reads the pages of a drive list until max items or the end. more says the server had more.
func (d drive) ListItems(ctx context.Context, kind, query string, max int) ([]Item, bool, error) {
	drive := files.Drive{C: d.conn}
	var items []Item
	cursor := ""
	for {
		var page files.ListPage
		var err error
		switch kind {
		case "starred":
			page, err = drive.Starred(ctx, files.ListQuery{}, cursor)
		case "recent":
			page, err = drive.Recent(ctx, files.ListQuery{}, cursor)
		case "shared":
			page, err = drive.SharedWithMe(ctx, files.SharedQuery{}, cursor)
		case "search":
			page, err = drive.Search(ctx, files.SearchQuery{Query: query}, cursor)
		default:
			return nil, false, fmt.Errorf("unknown drive list %q", kind)
		}
		if err != nil {
			return nil, false, err
		}
		for _, node := range page.Items {
			if len(items) >= max {
				return items, true, nil
			}
			items = append(items, listItem(node))
		}
		if page.Next == "" {
			return items, false, nil
		}
		if len(items) >= max {
			return items, true, nil
		}
		cursor = page.Next
	}
}

// listItem is a list node as a pane shows it, with the drive folder it is in and its owner's name.
func listItem(node files.Node) Item {
	modified, _ := time.Parse(time.RFC3339Nano, node.Modified)
	item := Item{ID: node.ID, SpaceID: node.FolderID, Name: node.Name, Dir: node.Kind == "dir", Size: node.Size,
		Modified: modified}
	var raw struct {
		OwnerName string `json:"owner_name"`
	}
	if len(node.Raw) > 0 && json.Unmarshal(node.Raw, &raw) == nil {
		item.OwnerName = raw.OwnerName
	}
	return item
}

// Locate reads the item's ancestors: the topmost is the drive folder's root, and the ones below it name the path from
// that root down to the item's parent directory. A topmost ancestor with a parent is a folder the caller cannot reach.
func (d drive) Locate(ctx context.Context, id string) (spaceID, parentPath string, reachable bool, err error) {
	nodes, err := files.Drive{C: d.conn}.Ancestors(ctx, id)
	if err != nil {
		return "", "", false, err
	}
	if len(nodes) == 0 {
		return "", "", false, nil
	}
	top := nodes[0]
	if top.ParentID != "" {
		// The item's directory is still named, so a folder opened by its id can make folders in it.
		return top.FolderID, "", false, nil
	}
	parts := make([]string, 0, len(nodes)-1)
	for _, node := range nodes[1:] {
		parts = append(parts, node.Name)
	}
	return top.FolderID, "/" + strings.Join(parts, "/"), true, nil
}

// Move moves one drive node into a folder's absolute path with the server's own move.
func (d drive) Move(ctx context.Context, id, spaceID, dir string, on files.Conflict) error {
	_, err := files.Drive{C: d.conn}.Move(ctx, id, files.Dest{FolderID: spaceID, Path: dir}, "", on)
	return err
}

// transferJobs and transferOptions are the CLI's defaults: three files at once, a piece's stall limit of a minute, and
// the default piece size (fitted to the server's limit).
const transferJobs = 3

var transferOptions = files.TransferOptions{Stall: time.Minute}

// Copy runs one transfer with the CLI's transfer code: put and put -r for an upload, get and get -r for a download.
func (d drive) Copy(ctx context.Context, t Transfer, report func(Progress)) (Progress, error) {
	ev := &copyEvents{report: report}
	switch {
	case t.Upload && t.Dir:
		res, err := files.Upload(ctx, d.conn, files.UploadJob{Local: t.Local, Folder: t.SpaceID, Dest: t.Remote,
			Replace: t.Replace, Rename: t.Rename, Jobs: transferJobs, Transfer: transferOptions}, ev)
		return ev.tree(res), treeStopped(ctx, res, err)
	case t.Upload:
		ev.Planned(1, t.Size)
		res, err := files.UploadFile(ctx, d.conn, files.UploadFileJob{Local: t.Local, Folder: t.SpaceID, Dest: t.Remote,
			Replace: t.Replace, Rename: t.Rename, Transfer: transferOptions}, ev.FileStarted(filepath.Base(t.Local), t.Size))
		return ev.file(err, res.Rel, filepath.Base(t.Local)), err
	case t.ID != "" && t.Remote == "":
		// A list row has no path: read the node by its id.
		if t.Dir {
			res, err := files.Download(ctx, d.conn, files.DownloadJob{Source: t.ID, Dest: t.Local,
				Overwrite: t.Replace, ExpectName: t.Name, Jobs: transferJobs, Transfer: transferOptions}, ev)
			return ev.tree(res), treeStopped(ctx, res, err)
		}
		ev.Planned(1, t.Size)
		res, err := files.DownloadFile(ctx, d.conn, files.DownloadFileJob{Source: t.ID, Dest: t.Local,
			Overwrite: t.Replace, ExpectName: t.Name, Transfer: transferOptions}, ev.FileStarted("", t.Size))
		return ev.file(err, res.Rel, res.Rel), err
	case t.Dir:
		res, err := files.Download(ctx, d.conn, files.DownloadJob{Folder: t.SpaceID, Source: t.Remote, Dest: t.Local,
			Overwrite: t.Replace, ExpectName: t.Name, Jobs: transferJobs, Transfer: transferOptions}, ev)
		return ev.tree(res), treeStopped(ctx, res, err)
	}
	ev.Planned(1, t.Size)
	res, err := files.DownloadFile(ctx, d.conn, files.DownloadFileJob{Folder: t.SpaceID, Source: t.Remote, Dest: t.Local,
		Overwrite: t.Replace, ExpectName: t.Name, Transfer: transferOptions}, ev.FileStarted(path.Base(t.Remote), t.Size))
	return ev.file(err, res.Rel, path.Base(t.Remote)), err
}

// Fetch downloads a move's item by its node id, verifies the files on the disk, and checks that the drive still holds
// that same node, as a file or a folder, under the path the move read. It returns nil only then, and Progress.VerifiedID
// names the node it verified.
func (d drive) Fetch(ctx context.Context, t Transfer, report func(Progress)) (Progress, error) {
	before, err := d.snapshot(ctx, t)
	if err != nil {
		return Progress{}, err
	}
	ev := &copyEvents{report: report}
	var p Progress
	if t.Dir {
		// Read the tree under the node id too, so the folder walked is the one the runner trashes.
		tree, err := files.Download(ctx, d.conn, files.DownloadJob{Source: t.ID, Dest: t.Local,
			Overwrite: t.Replace, ExpectName: t.Name, Jobs: transferJobs, Transfer: transferOptions}, ev)
		p = ev.tree(tree)
		if err := treeStopped(ctx, tree, err); err != nil {
			return p, err
		}
		if err := movedTree(tree, ev.plannedFiles(), t.Local); err != nil {
			return p, err
		}
		if afterVerify != nil {
			afterVerify()
		}
		after, err := d.snapshot(ctx, t)
		if err != nil {
			return p, err
		}
		if !sameSnapshot(before, after) || !gotMatches(tree.Got, before) {
			return p, changedOnDrive(t)
		}
		p.VerifiedID = before[0].id
		return p, nil
	}
	ev.Planned(1, t.Size)
	// Download by node id, not by path: the bytes must come from exactly the node the runner trashes, even if another
	// file now has the old name.
	res, err := files.DownloadFile(ctx, d.conn, files.DownloadFileJob{Source: t.ID, Dest: t.Local,
		Overwrite: t.Replace, ExpectName: t.Name, Transfer: transferOptions}, ev.FileStarted(path.Base(t.Remote), t.Size))
	p = ev.file(err, res.Rel, path.Base(t.Remote))
	if err != nil {
		return p, err
	}
	if err := movedFile(res, filepath.Join(t.Local, res.Rel)); err != nil {
		return p, err
	}
	if afterVerify != nil {
		afterVerify()
	}
	after, err := d.snapshot(ctx, t)
	if err != nil {
		return p, err
	}
	if !sameSnapshot(before, after) {
		return p, changedOnDrive(t)
	}
	p.VerifiedID = before[0].id
	return p, nil
}

// errChangedOnDrive is the sentinel of a move whose item changed on the drive while it was downloaded.
var errChangedOnDrive = errors.New("changed on the drive during the move")

// changedOnDrive is the error of a move whose item changed on the drive while it was downloaded.
func changedOnDrive(t Transfer) error {
	return fmt.Errorf("%s %w, so it stays on the drive", path.Base(t.Remote), errChangedOnDrive)
}

// snapshot records the drive item's listing now, for the move's before-and-after compare. A folder's whole tree is
// walked, subfolders included; a file is its own entry in its parent's listing, found by its id. The item is the one
// the move trashes only when its id is still in the listing under the name the move read, so anything else is a
// changed item, not an empty snapshot.
func (d drive) snapshot(ctx context.Context, t Transfer) ([]snapEntry, error) {
	entries, err := files.ReadDir(ctx, d.conn, t.SpaceID, path.Dir(t.Remote))
	if err != nil {
		return nil, err
	}
	var found *files.Entry
	for i := range entries {
		if entries[i].ID == t.ID {
			found = &entries[i]
			break
		}
	}
	if found == nil || found.Name != path.Base(t.Remote) || (t.Dir && found.Kind != "dir") {
		return nil, changedOnDrive(t)
	}
	if !t.Dir {
		return []snapEntry{{rel: found.Name, id: found.ID, dir: found.Kind == "dir", size: found.Size,
			modified: found.Modified}}, nil
	}
	out := []snapEntry{{rel: found.Name, id: found.ID, dir: true, size: found.Size, modified: found.Modified}}
	if err := d.walkSnapshot(ctx, t.SpaceID, t.Remote, found.Name, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// walkSnapshot adds a folder's entries, and those of every subfolder, to a move's snapshot.
func (d drive) walkSnapshot(ctx context.Context, spaceID, dir, rel string, out *[]snapEntry) error {
	entries, err := files.ReadDir(ctx, d.conn, spaceID, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		childRel := rel + "/" + e.Name
		*out = append(*out, snapEntry{rel: childRel, id: e.ID, dir: e.Kind == "dir", size: e.Size, modified: e.Modified})
		if e.Kind == "dir" {
			if err := d.walkSnapshot(ctx, spaceID, path.Join(dir, e.Name), childRel, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// treeStopped is the error of a directory transfer that its context stopped: the directory transfers report a stop
// as their exit code, the one-file transfers as the context's error, and the TUI reads the error.
func treeStopped(ctx context.Context, res files.TreeResult, err error) error {
	code := res.ExitCode
	if err != nil {
		code, _, _ = exitcode.Of(err)
	}
	if code == exitcode.Interrupted && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// copyEvents turns a transfer's events, which may come from several goroutines, into Progress reports.
type copyEvents struct {
	mu      sync.Mutex
	report  func(Progress)
	p       Progress
	planned int
}

func (e *copyEvents) update(change func(*Progress)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	change(&e.p)
	if e.report != nil {
		e.report(e.p)
	}
}

// plannedFiles is the file count the transfer's Planned event gave.
func (e *copyEvents) plannedFiles() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.planned
}

func (e *copyEvents) Planned(files int, bytes int64) {
	e.update(func(p *Progress) {
		p.Total = bytes
		e.planned = files
	})
}
func (e *copyEvents) DirMade(string)         {}
func (e *copyEvents) Skipped(string, string) { e.update(func(p *Progress) { p.Skipped++ }) }
func (e *copyEvents) Failed(string, error)   { e.update(func(p *Progress) { p.Failed++ }) }
func (e *copyEvents) Renamed(string, string) { e.update(func(p *Progress) { p.Renamed++ }) }
func (e *copyEvents) FileStarted(string, int64) files.FileEvents {
	return &copyFile{events: e}
}

// tree is the final Progress of a directory transfer, with the counts its result gives.
func (e *copyEvents) tree(res files.TreeResult) Progress {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.p
	p.Files = len(res.Sent) + len(res.Got)
	p.Failed = len(res.Failed) + len(res.NotStarted)
	p.Skipped = len(res.Skipped)
	p.Renamed = len(res.Renamed)
	return p
}

// file is the final Progress of a one-file transfer: when the copy's name is not the item's, the name it has.
func (e *copyEvents) file(err error, name, was string) Progress {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.p
	if err == nil && name != "" && name != was {
		p.Name, p.Renamed = name, 1
	}
	return p
}

// copyFile follows one file: its bytes add to the transfer's. Its first report is where a resumed file starts, so it
// counts as done but not as moved.
type copyFile struct {
	events  *copyEvents
	last    int64
	started bool
}

func (f *copyFile) Progress(done int64) {
	f.events.update(func(p *Progress) {
		if delta := done - f.last; f.started && delta > 0 {
			p.Moved += delta
		}
		p.Done += done - f.last
		f.last, f.started = done, true
	})
}
func (f *copyFile) Finished() { f.events.update(func(p *Progress) { p.Files++ }) }
func (f *copyFile) Stopped()  {}
