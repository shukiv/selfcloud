//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/internal/cli/client"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

const fuseUnavailable = "fuseUnavailable"

var mountFUSE = climount.MountFUSE
var lookupHelper = exec.LookPath
var statMount = os.Stat
var renameMount = unix.Renameat2
var currentUID = os.Getuid
var checkFuseDevice = func() error { _, err := statMount("/dev/fuse"); return err }
var runHelper = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
var newMountFS = climount.New

type fuseServer interface {
	Wait()
	Unmount() error
}

var startFuse = func(f *climount.FS, dir string) (fuseServer, error) { return mountFUSE(f, dir) }

type Linux struct{ logger *log.Logger }

func ForThisOS(logger *log.Logger) Engine { return Linux{logger: logger} }

func (Linux) Available() (bool, string) {
	if err := checkFuseDevice(); err != nil {
		return false, fuseUnavailable
	}
	if _, err := helper(); err != nil {
		return false, fuseUnavailable
	}
	return true, ""
}

func helper() (string, error) {
	if path, err := lookupHelper("fusermount3"); err == nil {
		return path, nil
	}
	return lookupHelper("fusermount")
}

func (l Linux) Start(ctx context.Context, m config.Mount, server, token string) (Running, error) {
	if m.Path == "" {
		return nil, errors.New("mount path is required")
	}
	if err := prepareMountPath(m.Path); err != nil {
		if errors.Is(err, syscall.ENOTCONN) {
			return nil, fmt.Errorf("%w: %s", ErrStaleMount, m.Path)
		}
		return nil, err
	}
	cache, err := mountCacheDir(m.ID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return nil, fmt.Errorf("create mount cache: %w", err)
	}
	if err := os.Chmod(cache, 0700); err != nil {
		return nil, fmt.Errorf("secure mount cache: %w", err)
	}
	cl, err := client.New(client.Options{BaseURL: server, Credential: token})
	if err != nil {
		return nil, fmt.Errorf("create mount client: %w", err)
	}
	folder := ""
	if m.What == "folder" {
		folder = m.FolderID
	}
	logger := l.logger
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
	fs, err := newMountFS(climount.NewAPI(cl), climount.Options{Folder: folder, CacheDir: cache, CacheMax: int64(m.CacheGiB) << 30, ReadOnly: readOnly, Identity: identity, CacheOff: identityErr != nil, Notes: notes})
	if err != nil {
		return nil, fmt.Errorf("initialize mount: %w", err)
	}
	serverHandle, err := startFuse(fs, m.Path)
	if errors.Is(err, syscall.ENOTCONN) {
		err = fmt.Errorf("%w: %s", ErrStaleMount, m.Path)
	}
	if err != nil {
		fs.Close()
		return nil, fmt.Errorf("mount folder: %w", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	go fs.Run(runCtx)
	r := &linuxRunning{server: serverHandle, fs: fs, notes: notes, readOnly: readOnly, path: m.Path, cancel: cancel, done: make(chan struct{})}
	go func() { serverHandle.Wait(); close(r.done) }()
	return r, nil
}

// CleanupStale removes a stale mountpoint after an explicit user request.
func (Linux) CleanupStale(path string) error { return unmountPath(path) }

func (Linux) Spooled(mountID string) (int, error) { return spooledIn(mountID) }

func prepareMountPath(path string) error {
	st, err := statMount(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := createMountPath(path); err != nil {
			return fmt.Errorf("create mount path: %w", err)
		}
		st, err = statMount(path)
	}
	if err != nil {
		return fmt.Errorf("inspect mount path: %w", err)
	}
	if !st.IsDir() {
		return errors.New("mount path is not a directory")
	}
	// Files saved here while the drive is not mounted would land in the other user's folder.
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid != uint32(currentUID()) {
		return errors.New("mount path is owned by another user")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("inspect mount path: %w", err)
	}
	if len(entries) != 0 {
		return errors.New("mount directory is not empty")
	}
	return nil
}

// Prepare the directory under a private name before it appears at the mount
// path. Opening the mount path after mkdir would let a replacement receive
// the chmod. Keep both names relative to the same open parent throughout.
func createMountPath(path string) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	dir, err := unix.Open(parent, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open mount parent: %w", err)
	}
	defer unix.Close(dir)
	tmp := ".selfcloud-" + rand.Text()
	if err := unix.Mkdirat(dir, tmp, 0700); err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer func() {
		if tmp != "" {
			_ = unix.Unlinkat(dir, tmp, unix.AT_REMOVEDIR)
		}
	}()
	fd, err := unix.Openat(dir, tmp, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open temporary directory: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.Fchmod(fd, 0700); err != nil {
		return fmt.Errorf("secure mount path: %w", err)
	}
	// If another creator won, validate its directory just like any existing one.
	base := filepath.Base(path)
	err = renameMount(dir, tmp, dir, base, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		// Some filesystems and kernels do not support renaming with RENAME_NOREPLACE.
		if unix.Unlinkat(dir, tmp, unix.AT_REMOVEDIR) == nil {
			tmp = ""
		}
		if err := unix.Mkdirat(dir, base, 0700); err != nil {
			if errors.Is(err, os.ErrExist) {
				return nil
			}
			return fmt.Errorf("create mount directory: %w", err)
		}
		mountFD, err := unix.Openat(dir, base, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open mount directory: %w", err)
		}
		defer unix.Close(mountFD)
		if err := unix.Fchmod(mountFD, 0700); err != nil {
			return fmt.Errorf("secure mount path: %w", err)
		}
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("rename mount directory: %w", err)
	}
	tmp = ""
	return nil
}

func unmountPath(path string) error {
	tool, err := helper()
	if err != nil {
		return err
	}
	if err := runHelper(tool, "-u", path); err != nil {
		return fmt.Errorf("run %s -u: %w", tool, err)
	}
	return nil
}

type linuxRunning struct {
	mu       sync.Mutex
	server   fuseServer
	fs       *climount.FS
	notes    *noteRing
	readOnly bool
	path     string
	cancel   context.CancelFunc
	done     chan struct{}
	stopped  bool
	stopErr  error
}

func (r *linuxRunning) State() State   { return r.mounted(stateFor(r.fs, r.notes)) }
func (r *linuxRunning) Summary() State { return r.mounted(summaryFor(r.fs, r.notes)) }

func (r *linuxRunning) mounted(st State) State {
	st.ReadOnly = r.readOnly
	select {
	case <-r.done:
		st.Err = "mountEnded"
	default:
		st.Mounted = true
	}
	return st
}

func (r *linuxRunning) Done() <-chan struct{} { return r.done }
func (r *linuxRunning) Stop(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return r.stopErr
	}
	r.stopped = true
	var err error
	select {
	case <-r.done:
	default:
		err = r.server.Unmount()
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		r.stopped = false
		return err
	}
	r.cancel()
	r.fs.Close()
	r.stopErr = err
	return err
}
