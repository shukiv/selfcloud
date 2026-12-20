// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"errors"
	"path"
	"path/filepath"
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

func (d drive) Rename(ctx context.Context, id, name string) error {
	_, err := files.Drive{C: d.conn}.Rename(ctx, id, name)
	return err
}

func (d drive) Trash(ctx context.Context, id string) error {
	return files.Drive{C: d.conn}.Trash(ctx, id)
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
	case t.Dir:
		res, err := files.Download(ctx, d.conn, files.DownloadJob{Folder: t.SpaceID, Source: t.Remote, Dest: t.Local,
			Overwrite: t.Replace, Jobs: transferJobs, Transfer: transferOptions}, ev)
		return ev.tree(res), treeStopped(ctx, res, err)
	}
	ev.Planned(1, t.Size)
	res, err := files.DownloadFile(ctx, d.conn, files.DownloadFileJob{Folder: t.SpaceID, Source: t.Remote, Dest: t.Local,
		Overwrite: t.Replace, Transfer: transferOptions}, ev.FileStarted(path.Base(t.Remote), t.Size))
	return ev.file(err, res.Rel, path.Base(t.Remote)), err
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
	mu     sync.Mutex
	report func(Progress)
	p      Progress
}

func (e *copyEvents) update(change func(*Progress)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	change(&e.p)
	if e.report != nil {
		e.report(e.p)
	}
}

func (e *copyEvents) Planned(_ int, bytes int64) { e.update(func(p *Progress) { p.Total = bytes }) }
func (e *copyEvents) DirMade(string)             {}
func (e *copyEvents) Skipped(string, string)     { e.update(func(p *Progress) { p.Skipped++ }) }
func (e *copyEvents) Failed(string, error)       { e.update(func(p *Progress) { p.Failed++ }) }
func (e *copyEvents) Renamed(string, string)     { e.update(func(p *Progress) { p.Renamed++ }) }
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
