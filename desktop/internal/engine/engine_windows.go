//go:build windows

// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/internal/cli/client"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/winfsp/cgofuse/fuse"
	"golang.org/x/sys/windows/registry"
)

const winfspMissing = "winfspMissing"

type Windows struct{ logger *log.Logger }

func ForThisOS(logger *log.Logger) Engine { return Windows{logger: logger} }

func (Windows) Available() (bool, string) {
	for _, keyPath := range []string{`SOFTWARE\WOW6432Node\WinFsp`, `SOFTWARE\WinFsp`} {
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		installDir, _, err := key.GetStringValue("InstallDir")
		_ = key.Close()
		if err == nil {
			if info, statErr := os.Stat(filepath.Join(installDir, "bin", "winfsp-x64.dll")); statErr == nil && !info.IsDir() {
				return true, ""
			}
		}
	}
	return false, winfspMissing
}

func (w Windows) Start(ctx context.Context, m config.Mount, server, token string) (Running, error) {
	cache, err := mountCacheDir(m.ID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return nil, fmt.Errorf("create mount cache: %w", err)
	}
	cl, err := client.New(client.Options{BaseURL: server, Credential: token})
	if err != nil {
		return nil, fmt.Errorf("create mount client: %w", err)
	}
	folder := ""
	if m.What == "folder" {
		folder = m.FolderID
	}
	logger := w.logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	identity, identityErr := climount.MountIdentityWithRetry(ctx, cl)
	readOnly, startErr := identityMode(identityErr)
	if startErr != nil {
		return nil, startErr
	}
	if readOnly {
		logger.Printf("mount identity unavailable; mounting read-only: %v", identityErr)
	} else if err := climount.AdoptLegacySpool(cache, identity, func(message string) { logger.Print(message) }); err != nil {
		return nil, fmt.Errorf("adopt pending mount writes: %w", err)
	}
	notes := &noteRing{logger: logger}
	fs, err := climount.New(climount.NewAPI(cl), climount.Options{
		Folder: folder, CacheDir: cache, CacheMax: int64(m.CacheGiB) << 30, ReadOnly: readOnly, Identity: identity, CacheOff: identityErr != nil, Notes: notes,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize mount: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	adapter := &windowsFuseFS{WinFS: NewWinFS(fs), ctx: ctx, ready: make(chan struct{})}
	host := fuse.NewFileSystemHost(adapter)
	r := &windowsRunning{host: host, fs: fs, notes: notes, readOnly: readOnly, cancel: cancel, done: make(chan struct{})}
	letter := strings.ToUpper(m.Letter)
	if letter == "" {
		letter = "R:"
	}
	go func() {
		mounted := host.Mount(letter, []string{"-o", "uid=-1", "-o", "gid=-1", "-o", "volname=Selfcloud", "-o", "FileSystemName=Selfcloud"})
		r.mu.Lock()
		r.mountFailed = !mounted
		r.mu.Unlock()
		close(r.done)
	}()
	go fs.Run(ctx)
	select {
	case <-adapter.ready:
		return r, nil
	case <-r.done:
		cancel()
		fs.Close()
		return nil, errors.New("WinFsp mount returned false")
	case <-ctx.Done():
		_ = host.Unmount()
		cancel()
		fs.Close()
		return nil, ctx.Err()
	}
}

type windowsFuseFS struct {
	fuse.FileSystemBase
	*WinFS
	ctx   context.Context
	ready chan struct{}
	once  sync.Once
}

func (f *windowsFuseFS) signalReady() { f.once.Do(func() { close(f.ready) }) }
func (f *windowsFuseFS) Init()        { f.signalReady() }
func (f *windowsFuseFS) Getattr(path string, stat *fuse.Stat_t, _ uint64) int {
	a, errno := f.WinFS.Getattr(f.ctx, path)
	if errno != 0 {
		return toFuse(errno)
	}
	fillWinStat(stat, a)
	return 0
}
func (f *windowsFuseFS) Readdir(path string, fill func(string, *fuse.Stat_t, int64) bool, _ int64, _ uint64) int {
	entries, errno := f.WinFS.Readdir(f.ctx, path)
	if errno != 0 {
		return toFuse(errno)
	}
	for _, entry := range entries {
		stat := &fuse.Stat_t{}
		fillWinStat(stat, entry.Attr)
		if !fill(entry.Name, stat, 0) {
			break
		}
	}
	return 0
}
func (f *windowsFuseFS) Open(path string, flags int) (int, uint64) {
	if flags&fuse.O_ACCMODE == fuse.O_WRONLY || flags&fuse.O_ACCMODE == fuse.O_RDWR {
		h, errno := f.WinFS.OpenWrite(f.ctx, path, flags&fuse.O_TRUNC != 0)
		return toFuse(errno), h
	}
	h, errno := f.WinFS.Open(f.ctx, path)
	return toFuse(errno), h
}
func (f *windowsFuseFS) Create(path string, flags int, _ uint32) (int, uint64) {
	_, h, errno := f.WinFS.CreateFlags(f.ctx, path, sysFlags(flags))
	return toFuse(errno), h
}

// sysFlags turns cgofuse's open flags into the syscall flags the mount core checks: on Windows the two sets differ (fuse.O_EXCL is syscall.O_APPEND there).
func sysFlags(flags int) uint32 {
	var out int
	switch flags & fuse.O_ACCMODE {
	case fuse.O_WRONLY:
		out = syscall.O_WRONLY
	case fuse.O_RDWR:
		out = syscall.O_RDWR
	}
	for _, m := range [][2]int{{fuse.O_CREAT, syscall.O_CREAT}, {fuse.O_EXCL, syscall.O_EXCL}, {fuse.O_TRUNC, syscall.O_TRUNC}, {fuse.O_APPEND, syscall.O_APPEND}} {
		if flags&m[0] != 0 {
			out |= m[1]
		}
	}
	return uint32(out)
}
func (f *windowsFuseFS) Read(_ string, buff []byte, offset int64, fh uint64) int {
	data, errno := f.WinFS.Read(f.ctx, fh, offset, len(buff))
	if errno != 0 {
		return toFuse(errno)
	}
	return copy(buff, data)
}
func (f *windowsFuseFS) Write(_ string, buff []byte, offset int64, fh uint64) int {
	n, errno := f.WinFS.Write(fh, offset, buff)
	if errno != 0 {
		return toFuse(errno)
	}
	return n
}
func (f *windowsFuseFS) Truncate(path string, size int64, fh uint64) int {
	var errno syscall.Errno
	if fh != ^uint64(0) {
		errno = f.WinFS.TruncateHandle(fh, size)
	} else {
		errno = f.WinFS.TruncateIno(f.ctx, path, size)
	}
	return toFuse(errno)
}
func (f *windowsFuseFS) Flush(_ string, fh uint64) int         { return toFuse(f.WinFS.Flush(fh)) }
func (f *windowsFuseFS) Fsync(_ string, _ bool, fh uint64) int { return toFuse(f.WinFS.Fsync(fh)) }
func (f *windowsFuseFS) Release(_ string, fh uint64) int       { return toFuse(f.WinFS.Release(fh)) }
func (f *windowsFuseFS) Mkdir(path string, _ uint32) int {
	_, errno := f.WinFS.Mkdir(f.ctx, path)
	return toFuse(errno)
}
func (f *windowsFuseFS) Unlink(path string) int { return toFuse(f.WinFS.Unlink(f.ctx, path)) }
func (f *windowsFuseFS) Rmdir(path string) int  { return toFuse(f.WinFS.Rmdir(f.ctx, path)) }
func (f *windowsFuseFS) Rename(oldpath, newpath string) int {
	return toFuse(f.WinFS.Rename(f.ctx, oldpath, newpath))
}
func (*windowsFuseFS) Chmod(string, uint32) int            { return 0 }
func (*windowsFuseFS) Chown(string, uint32, uint32) int    { return 0 }
func (*windowsFuseFS) Utimens(string, []fuse.Timespec) int { return 0 }
func (f *windowsFuseFS) Statfs(_ string, stat *fuse.Statfs_t) int {
	total, free := f.WinFS.Statfs()
	stat.Bsize, stat.Frsize = 4096, 4096
	stat.Blocks, stat.Bfree, stat.Bavail = total/4096, free/4096, free/4096
	stat.Namemax = 255
	return 0
}

// fillWinStat gives owner-only modes: WinFsp turns the "other" bits into access for Everyone, and nothing else
// keeps other local accounts out. The server refuses what the user may not change.
func fillWinStat(stat *fuse.Stat_t, attr climount.Attr) {
	if attr.Dir {
		stat.Mode = fuse.S_IFDIR | 0700
	} else {
		stat.Mode = fuse.S_IFREG | 0600
	}
	stat.Size, stat.Nlink = attr.Size, 1
	if !attr.Mtime.IsZero() {
		stamp := fuse.NewTimespec(attr.Mtime)
		stat.Atim, stat.Mtim, stat.Ctim = stamp, stamp, stamp
	}
}

type windowsRunning struct {
	mu          sync.Mutex
	host        *fuse.FileSystemHost
	fs          *climount.FS
	notes       *noteRing
	readOnly    bool
	cancel      context.CancelFunc
	done        chan struct{}
	stopped     bool
	stopErr     error
	mountFailed bool
}

func (Windows) Spooled(mountID string) (int, error) { return spooledIn(mountID) }

func (r *windowsRunning) State() State   { return r.mounted(stateFor(r.fs, r.notes)) }
func (r *windowsRunning) Summary() State { return r.mounted(summaryFor(r.fs, r.notes)) }

func (r *windowsRunning) mounted(st State) State {
	st.ReadOnly = r.readOnly
	select {
	case <-r.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		st.Err = "mountEnded"
		if r.mountFailed {
			st.Err = "mountFailed"
		}
	default:
		st.Mounted = true
	}
	return st
}
func (r *windowsRunning) Done() <-chan struct{} { return r.done }
func (r *windowsRunning) Stop(ctx context.Context) error {
	r.mu.Lock()
	if r.stopped {
		err := r.stopErr
		r.mu.Unlock()
		return err
	}
	r.stopped = true
	r.mu.Unlock()
	if !r.host.Unmount() {
		select {
		case <-r.done:
		default:
			r.mu.Lock()
			r.stopped = false
			r.mu.Unlock()
			return errors.New("unmount drive: WinFsp rejected unmount")
		}
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		r.mu.Lock()
		r.stopped = false
		r.mu.Unlock()
		return ctx.Err()
	}
	r.cancel()
	r.fs.Close()
	r.mu.Lock()
	r.stopErr = nil
	r.mu.Unlock()
	return nil
}

var _ fuse.FileSystemInterface = (*windowsFuseFS)(nil)
var _ Running = (*windowsRunning)(nil)
