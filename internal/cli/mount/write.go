// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/fsutil"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
)

type spoolRecord struct {
	ID            string `json:"id"`
	Folder        string `json:"folder"`
	Parent        string `json:"parent"`
	ParentRoute   string `json:"parent_route"`
	Name          string `json:"name"`
	TargetName    string `json:"target_name,omitempty"`
	ReplaceTarget bool   `json:"replace_target,omitempty"`
	ConflictName  string `json:"conflict_name,omitempty"`
	Size          int64  `json:"size"`
	IfMatch       string `json:"if_match"`
	UploadID      string `json:"upload_id,omitempty"`
	// CreatedName, CreatedFolder and CreatedParent are where UploadID was created. The server completes an upload under
	// the name it was created with, so a restore needs them to see that a rename moved the file since. They are saved
	// with UploadID and cleared with it; a record without them was written before they existed.
	CreatedName   string   `json:"created_name,omitempty"`
	CreatedFolder string   `json:"created_folder,omitempty"`
	CreatedParent string   `json:"created_parent,omitempty"`
	DeleteUploads []string `json:"delete_uploads,omitempty"`
	Sent          int64    `json:"sent"`
	State         string   `json:"state"`
	Reason        string   `json:"reason,omitempty"`
	Closed        bool     `json:"closed"`
	RecoveredOpen bool     `json:"recovered_open,omitempty"`
	RetryBlocked  bool     `json:"retry_blocked,omitempty"`
	Ino           uint64   `json:"ino"`
	NodeID        string   `json:"node_id,omitempty"`
	// Unchanged is true only for a spool seeded from the server's bytes by a non-truncating open. Anything that
	// changes the bytes or the target clears it (and saves the record) first; Release and restore drop such a spool.
	Unchanged bool `json:"unchanged,omitempty"`
}

// forgetUploadLocked drops the upload id and where it was created; the caller holds f.mu and queues the id for deletion
// itself when the server may still hold it.
func (s *spoolEntry) forgetUploadLocked() {
	s.UploadID, s.CreatedName, s.CreatedFolder, s.CreatedParent = "", "", "", ""
}

type spoolCreateError struct {
	step string
	err  error
}

func (e *spoolCreateError) Error() string { return e.step + ": " + e.err.Error() }
func (e *spoolCreateError) Unwrap() error { return e.err }

type spoolEntry struct {
	spoolRecord
	dataPath   string
	recordPath string
	handles    int
	busy       bool
	committing bool
	lastSent   bool // the last piece is on the wire; the server may complete the upload under its creation name
	// answerPending: the last piece's body is fully written, so the server may complete the upload whatever we do;
	// before that a cancel is safe, because the server cannot complete a piece it has not fully read.
	answerPending bool
	scheduled     bool
	held          bool
	lastRecord    time.Time
	generation    uint64
	cancel        context.CancelFunc
	mu            sync.Mutex
}

// initSpool creates the private identity-specific spool and restores its durable records.
func (f *FS) initSpool() error {
	f.spoolDir = spoolDirectory(f.o.CacheDir, f.o.Identity)
	if err := os.MkdirAll(f.spoolDir, 0o700); err != nil {
		return fmt.Errorf("create the write spool: %w", err)
	}
	if err := os.Chmod(f.spoolDir, 0o700); err != nil {
		return fmt.Errorf("protect the write spool: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(f.spoolDir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open the write spool lock: %w", err)
	}
	if err = fsutil.TryLock(lock); err != nil {
		_ = lock.Close()
		return fmt.Errorf("another selfcloud mount for this account is running; its pending files are in %s", f.spoolDir)
	}
	f.spoolLock = lock
	entries, err := os.ReadDir(f.spoolDir)
	if err != nil {
		return fmt.Errorf("read the write spool: %w", err)
	}
	usedData := map[string]bool{}
	var restored []*spoolEntry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rp := filepath.Join(f.spoolDir, e.Name())
		b, err := os.ReadFile(rp)
		if err != nil {
			continue
		}
		var rec spoolRecord
		if json.Unmarshal(b, &rec) != nil || !validSpoolID(rec.ID) || rec.Size < 0 {
			continue
		}
		dp := filepath.Join(f.spoolDir, rec.ID+".data")
		info, err := os.Stat(dp)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// A record whose data is gone has nothing to upload; an upload that ended while a late save ran
				// leaves it.
				_ = os.Remove(rp)
			}
			continue
		}
		if rec.Unchanged {
			// Nothing was written or retargeted (the record is saved before any change), so there is nothing to upload.
			_ = os.Remove(dp)
			_ = os.Remove(rp)
			continue
		}
		usedData[filepath.Base(dp)] = true
		rec.Size = info.Size()
		s := &spoolEntry{spoolRecord: rec, dataPath: dp, recordPath: rp}
		if !rec.Closed {
			s.State = "recovery"
			s.Reason = "the previous mount stopped before the file was closed"
			s.RecoveredOpen = true
			s.Closed = true
		}
		if s.NodeID != "" {
			s.Ino = f.inoLocked(inoKey{space: s.Folder, node: s.NodeID})
		} else {
			s.Ino = f.inoLocked(f.newKeyLocked(s.Folder, s.ParentRoute, s.Name))
		}
		restored = append(restored, s)
	}
	f.mu.Lock()
	for _, s := range restored {
		f.spools[s.Ino] = s
		f.recs[s.Ino] = &nodeRec{ino: s.Ino, space: s.Folder, node: s.NodeID, name: s.Name, file: true, parent: s.ParentRoute, size: s.Size, etag: s.IfMatch, route: s.NodeID}
		f.spoolTotal += s.Size
		if s.RetryBlocked {
			f.noteEventLocked(fmt.Sprintf("%s needs attention; its upload cannot be retried automatically", s.Name))
		}
	}
	f.mu.Unlock()
	for _, s := range restored {
		f.scheduleUpload(s)
	}
	for _, uploadID := range f.restoreUndos(entries) {
		f.startUndo(uploadID, true)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".seed-") || strings.HasPrefix(name, ".record-") || (strings.HasSuffix(name, ".data") && !usedData[name]) {
			_ = os.Remove(filepath.Join(f.spoolDir, name))
		}
	}
	f.flushNotes()
	return nil
}

func validSpoolID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (f *FS) checkSpoolGrowth(growth int64) syscall.Errno {
	if growth <= 0 {
		return 0
	}
	f.mu.Lock()
	total := f.spoolTotal + f.spoolReserved
	maxSize := f.o.SpoolMax
	dir := f.spoolDir
	reserve := f.o.SpoolReserve
	f.mu.Unlock()
	if maxSize > 0 && (total > maxSize || growth > maxSize-total) {
		return syscall.ENOSPC
	}
	freeFn := f.o.FreeBytes
	if freeFn == nil {
		freeFn = fsutil.FreeBytes
	}
	free, err := freeFn(dir)
	need := uint64(growth) + uint64(reserve)
	if err == nil && free < need {
		return syscall.ENOSPC
	}
	if err != nil {
		return syscall.ENOSPC
	}
	f.mu.Lock()
	limited := f.quotaLimited
	quota := f.quotaFree
	f.mu.Unlock()
	if limited && (total > quota || growth > quota-total) {
		return syscall.EDQUOT
	}
	return 0
}

func (f *FS) refreshSpoolQuota() {
	f.mu.Lock()
	stale := !f.quotaRead || f.now().Sub(f.quotaAt) >= 30*time.Second
	f.mu.Unlock()
	if !stale {
		return
	}
	ctx, cancel := context.WithTimeout(f.ctx, f.o.MetaTimeout)
	u, err := f.api.Usage(ctx)
	cancel()
	f.mu.Lock()
	f.quotaRead, f.quotaAt = true, f.now()
	if err == nil {
		f.quotaLimited, f.quotaFree = u.Limited, max(u.Free, 0)
	}
	f.mu.Unlock()
}

// reserveSpoolGrowth keeps concurrent seed downloads inside the spool limit without holding the growth lock while reading.
func (f *FS) reserveSpoolGrowth(growth int64) syscall.Errno {
	f.spoolGrowthMu.Lock()
	defer f.spoolGrowthMu.Unlock()
	if errno := f.checkSpoolGrowth(growth); errno != 0 {
		return errno
	}
	f.mu.Lock()
	f.spoolReserved += growth
	f.mu.Unlock()
	return 0
}

func (f *FS) newSpoolLocked(ino uint64, parentRoute, folder, parent, name, etag string, initial int64) (*spoolEntry, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	key := hex.EncodeToString(raw[:])
	s := &spoolEntry{spoolRecord: spoolRecord{ID: key, Folder: folder, Parent: parent, ParentRoute: parentRoute, Name: name, Size: initial, IfMatch: etag, State: "writing", Ino: ino}, dataPath: filepath.Join(f.spoolDir, key+".data"), recordPath: filepath.Join(f.spoolDir, key+".json"), handles: 1}
	if rec := f.recs[ino]; rec != nil {
		s.NodeID = rec.node
	}
	file, err := os.OpenFile(s.dataPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, &spoolCreateError{step: "creating spool data file", err: err}
	}
	if err = file.Truncate(initial); err != nil {
		file.Close()
		return nil, &spoolCreateError{step: "sizing spool data file", err: err}
	}
	_ = file.Close()
	f.spools[ino] = s
	f.spoolTotal += initial
	delete(f.writeResults, ino)
	if err = f.saveSpoolLocked(s); err != nil {
		delete(f.spools, ino)
		f.spoolTotal -= initial
		_ = os.Remove(s.dataPath)
		_ = os.Remove(s.recordPath)
		return nil, &spoolCreateError{step: "saving write record", err: err}
	}
	return s, nil
}

func (f *FS) saveSpool(s *spoolEntry) error {
	f.mu.Lock()
	err := f.saveSpoolLocked(s)
	f.mu.Unlock()
	return err
}

// saveSpoolLocked snapshots the record while f.mu protects its fields. A spool that is no longer the live one for its
// file (its upload ended, or another spool took its place) is not written: its files are already gone.
func (f *FS) saveSpoolLocked(s *spoolEntry) error {
	if f.spools[s.Ino] != s {
		return nil
	}
	rec := s.spoolRecord
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.spoolDir, ".record-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err = tmp.Write(b); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, s.recordPath); err != nil {
		return err
	}
	ok = true
	s.lastRecord = time.Now()
	d, err := os.Open(f.spoolDir)
	if err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func (f *FS) parentTargetLocked(parent uint64) (string, string, string, syscall.Errno) {
	if parent == inoRoot {
		if f.o.Folder == "" {
			return "", "", "", syscall.EACCES
		}
		sp := f.spaces[f.o.Folder]
		if sp == nil {
			sp = &space{key: f.o.Folder, folderID: f.o.Folder}
			f.spaces[f.o.Folder] = sp
		}
		return f.o.Folder, "", f.o.Folder, 0
	}
	r := f.recs[parent]
	if r == nil || !r.dir {
		return "", "", "", syscall.ENOTDIR
	}
	if r.space == sharedKey || r.space == rootSpaceKey || r.space == "" {
		return "", "", "", syscall.EACCES
	}
	sp := f.spaces[r.space]
	if sp == nil || sp.folderID == "" {
		return "", "", "", syscall.EACCES
	}
	parentID := r.node
	if parentID == "" {
		parentID = sp.rootNode
		if parentID == "" {
			return "", "", "", syscall.EIO
		}
	}
	return sp.folderID, parentID, r.route, 0
}

// Create creates an empty spooled file, or opens an existing file with the same shown name for writing.
func (f *FS) Create(ctx context.Context, parent uint64, name string) (Attr, uint64, syscall.Errno) {
	return f.CreateFlags(ctx, parent, name, 0)
}

func (f *FS) CreateFlags(ctx context.Context, parent uint64, name string, flags uint32) (Attr, uint64, syscall.Errno) {
	if f.o.ReadOnly {
		return Attr{}, 0, syscall.EROFS
	}
	clean, _, err := names.Clean(name)
	if err != nil || clean != name {
		return Attr{}, 0, syscall.EINVAL
	}
	f.mu.Lock()
	folder, parentID, route, errno := f.parentTargetLocked(parent)
	f.mu.Unlock()
	if errno != 0 {
		return Attr{}, 0, errno
	}
	if attr, e := f.Lookup(ctx, parent, name); e == 0 {
		if flags&uint32(syscall.O_EXCL) != 0 {
			return Attr{}, 0, syscall.EEXIST
		}
		f.mu.Lock()
		r := f.recs[attr.Ino]
		file := r != nil && r.file
		f.mu.Unlock()
		if !file {
			return Attr{}, 0, syscall.EISDIR
		}
		trunc := flags&uint32(syscall.O_TRUNC) != 0
		h, e := f.OpenWrite(ctx, attr.Ino, trunc)
		if trunc {
			attr.Size = 0
		}
		return attr, h, beforeChange(ctx, e)
	} else if e != syscall.ENOENT && ctx.Err() != nil {
		return Attr{}, 0, beforeChange(ctx, e) // the lookup was cut off, so nothing says the name is free
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Lookup said the name is free, so a key left from an earlier file (renamed, committed or unlinked) is stale.
	key := f.newKeyLocked(folder, route, name)
	delete(f.inos, key)
	ino := f.inoLocked(key)
	r := &nodeRec{ino: ino, space: folder, name: name, file: true, parent: route, route: ""}
	f.recs[ino] = r
	s, err := f.newSpoolLocked(ino, route, folder, parentID, name, "", 0)
	if err != nil {
		delete(f.recs, ino)
		return Attr{}, 0, spoolErrno(err)
	}
	return Attr{Ino: ino, Size: s.Size}, f.newWriteHandleLocked(s), 0
}

// errSpoolOnWire tells OpenWrite that an upload put its last piece on the wire after it settled: wait again.
const errSpoolOnWire = syscall.Errno(0x7ffe)

// OpenWrite opens an existing file into the spool. A non-truncating open first copies the pinned server bytes. When
// the file's spool has its last piece on the wire it waits for the answer without any lock (settleLastPiece), so the
// join never cancels a request the server completes anyway; after the bound runs out it goes on and cancels.
func (f *FS) OpenWrite(ctx context.Context, ino uint64, trunc bool) (uint64, syscall.Errno) {
	gaveUp := false
	for {
		if !gaveUp {
			giveUp, errno := f.settleLastPiece(ctx, ino)
			if errno != 0 {
				return 0, errno
			}
			gaveUp = giveUp
		}
		if h, errno := f.openWrite(ctx, ino, trunc, gaveUp); errno != errSpoolOnWire {
			return h, errno
		}
	}
}

func (f *FS) openWrite(ctx context.Context, ino uint64, trunc, gaveUp bool) (uint64, syscall.Errno) {
	if f.o.ReadOnly {
		return 0, syscall.EROFS
	}
	f.refreshSpoolQuota()
	if trunc {
		f.spoolGrowthMu.Lock()
		defer f.spoolGrowthMu.Unlock()
	}
	f.mu.Lock()
	r := f.recs[ino]
	if r == nil {
		f.mu.Unlock()
		return 0, syscall.ENOENT
	}
	if !r.file {
		f.mu.Unlock()
		return 0, syscall.EISDIR
	}
	if s := f.spools[ino]; s != nil {
		if !gaveUp && s.answerPending {
			f.mu.Unlock()
			return 0, errSpoolOnWire
		}
		h, oldSize := f.joinSpoolLocked(ino, s)
		f.mu.Unlock()
		return f.finishSpoolOpen(ino, s, h, oldSize, trunc)
	}
	folder := r.space
	route := r.parent
	if route == "" {
		route = folder
	}
	parent := r.parent
	if parent == folder {
		parent = ""
	}
	sp := f.spaces[folder]
	if sp == nil || sp.shared || sp.folderID == "" {
		f.mu.Unlock()
		return 0, syscall.EACCES
	}
	name := r.name
	serverName := r.serverName
	if serverName == "" {
		serverName = r.name
	}
	etag := r.etag
	size := r.size
	oldHandle := Handle{ETag: etag, Size: size}
	f.mu.Unlock()
	initial := int64(0)
	if !trunc {
		initial = size
	}
	if !trunc {
		if errno := f.reserveSpoolGrowth(initial); errno != 0 {
			return 0, errno
		}
	}
	seed := ""
	if initial > 0 {
		tmp, err := os.CreateTemp(f.spoolDir, ".seed-")
		if err != nil {
			f.mu.Lock()
			f.spoolReserved -= initial
			f.mu.Unlock()
			f.noteEvent(openWriteFailureNote("creating seed file", syscall.ENOSPC, err))
			return 0, syscall.ENOSPC
		}
		seed = tmp.Name()
		_ = tmp.Chmod(0o600)
		for off := int64(0); off < initial; {
			n := min(int64(blockSize), initial-off)
			b, e := f.Read(ctx, ino, oldHandle, off, int(n))
			if e != 0 {
				_ = tmp.Close()
				_ = os.Remove(seed)
				f.mu.Lock()
				f.spoolReserved -= initial
				f.mu.Unlock()
				f.noteEvent(openWriteFailureNote("reading seed data", e, e))
				return 0, e
			}
			if len(b) == 0 {
				// Another open truncated the file under the seed: this open joins that open's spool. With no spool left to
				// join, ending is better than spinning.
				_ = tmp.Close()
				_ = os.Remove(seed)
				f.mu.Lock()
				f.spoolReserved -= initial
				if s := f.spools[ino]; s != nil {
					h, oldSize, onWire := f.joinWinningSpoolLocked(ino, s, gaveUp)
					f.mu.Unlock()
					if onWire {
						return 0, errSpoolOnWire
					}
					return f.finishSpoolOpen(ino, s, h, oldSize, trunc)
				}
				f.mu.Unlock()
				f.noteEvent(openWriteFailureNote("reading seed data", syscall.EIO, errors.New("file ended before its size")))
				return 0, syscall.EIO
			}
			if _, e := tmp.Write(b); e != nil {
				_ = tmp.Close()
				_ = os.Remove(seed)
				f.mu.Lock()
				f.spoolReserved -= initial
				f.mu.Unlock()
				f.noteEvent(openWriteFailureNote("writing seed file", syscall.EIO, e))
				return 0, syscall.EIO
			}
			off += int64(len(b))
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(seed)
			f.mu.Lock()
			f.spoolReserved -= initial
			f.mu.Unlock()
			f.noteEvent(openWriteFailureNote("syncing seed file", syscall.EIO, err))
			return 0, syscall.EIO
		}
		_ = tmp.Close()
	}
	if !trunc {
		f.spoolGrowthMu.Lock()
	}
	f.mu.Lock()
	if s := f.spools[ino]; s != nil {
		if !trunc {
			f.spoolReserved -= initial
		}
		h, oldSize, onWire := f.joinWinningSpoolLocked(ino, s, gaveUp)
		f.mu.Unlock()
		if seed != "" {
			_ = os.Remove(seed)
		}
		if !trunc {
			f.spoolGrowthMu.Unlock()
		}
		if onWire {
			return 0, errSpoolOnWire
		}
		return f.finishSpoolOpen(ino, s, h, oldSize, trunc)
	}
	if !trunc {
		f.spoolReserved -= initial
	}
	s, err := f.newSpoolLocked(ino, route, folder, parent, name, etag, func() int64 {
		if trunc {
			return 0
		}
		return size
	}())
	if err != nil {
		f.mu.Unlock()
		if !trunc {
			f.spoolGrowthMu.Unlock()
		}
		if seed != "" {
			_ = os.Remove(seed)
		}
		step := "creating write spool"
		var createErr *spoolCreateError
		if errors.As(err, &createErr) {
			step = createErr.step
		}
		f.noteEvent(openWriteFailureNote(step, spoolErrno(err), err))
		return 0, spoolErrno(err)
	}
	if trunc {
		if rec := f.recs[ino]; rec != nil {
			rec.size = 0
		}
	}
	if seed != "" {
		_ = os.Remove(s.dataPath)
		if err = os.Rename(seed, s.dataPath); err != nil {
			delete(f.spools, ino)
			f.spoolTotal -= s.Size
			_ = os.Remove(s.recordPath)
			_ = os.Remove(s.dataPath)
			f.noteEventLocked(openWriteFailureNote("replacing spool data with seed file", syscall.EIO, err))
			f.mu.Unlock()
			if !trunc {
				f.spoolGrowthMu.Unlock()
			}
			return 0, syscall.EIO
		}
	}
	s.TargetName = serverName
	s.Unchanged = !trunc
	if err := f.saveSpoolLocked(s); err != nil {
		f.noteEventLocked(openWriteFailureNote("saving write record", syscall.EIO, err))
		f.mu.Unlock()
		if !trunc {
			f.spoolGrowthMu.Unlock()
		}
		_ = os.Remove(s.dataPath)
		_ = os.Remove(s.recordPath)
		f.mu.Lock()
		delete(f.spools, ino)
		f.spoolTotal -= s.Size
		f.mu.Unlock()
		return 0, syscall.EIO
	}
	h := f.newWriteHandleLocked(s)
	f.mu.Unlock()
	if !trunc {
		f.spoolGrowthMu.Unlock()
	}
	return h, 0
}

// lastPieceWaitMax bounds how long an open or a rename waits for the answer to a last piece already on the wire.
const lastPieceWaitMax = 30 * time.Second

// settleLastPiece waits, without holding f.mu, while the spool of ino has the whole body of its last piece written and
// no answer yet (answerPending): from then on the server completes the upload whatever we do, so cancelling would leave
// the spool holding the version the server has just replaced. While the body is still being written a cancel is safe
// and nothing waits. A commit in flight is not waited for here: the reopen's own caller can be inside the commit call
// (the stale-commit test does that), so joinSpoolLocked leaves the commit running instead, and upload's conflict-copy
// loop stops a stale generation. It returns when the answer has been handled (the spool may be gone or re-based). When
// the bound runs out it returns gaveUp: the caller goes on as before, the spool is kept, and the retry settles a lost
// answer by size and SHA-256 (see upload). The bound is cut to half the time left on ctx, so a caller whose own
// deadline is near still gets to give up and act. ctx or the unmount ending the wait is an EIO.
func (f *FS) settleLastPiece(ctx context.Context, ino uint64) (gaveUp bool, errno syscall.Errno) {
	limit := f.lastPieceWait
	if limit <= 0 {
		limit = lastPieceWaitMax
	}
	if dl, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(dl)/2)
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		f.mu.Lock()
		s := f.spools[ino]
		onWire := s != nil && s.answerPending
		f.mu.Unlock()
		if !onWire {
			return false, 0
		}
		tick := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			tick.Stop()
			return false, syscall.EIO
		case <-f.ctx.Done():
			tick.Stop()
			return false, syscall.EIO
		case <-deadline.C:
			tick.Stop()
			return true, 0
		case <-tick.C:
		}
	}
}

// joinWinningSpoolLocked joins the spool another open made while this one read its seed. onWire means it did not join:
// the spool's last piece waits for its answer and the caller must return errSpoolOnWire. The caller holds f.mu.
func (f *FS) joinWinningSpoolLocked(ino uint64, s *spoolEntry, gaveUp bool) (h uint64, oldSize int64, onWire bool) {
	if !gaveUp && s.answerPending {
		return 0, 0, true
	}
	h, oldSize = f.joinSpoolLocked(ino, s)
	return h, oldSize, false
}

// joinSpoolLocked adds a handle and resets any stale upload state; the caller holds f.mu.
func (f *FS) joinSpoolLocked(ino uint64, s *spoolEntry) (uint64, int64) {
	oldSize := s.Size
	s.handles++
	s.Closed = false
	s.generation++
	s.State = "writing"
	if s.cancel != nil && !s.committing {
		s.cancel() // a commit already sent is left to answer: cancelling it would lose the version it stores
	}
	if s.UploadID != "" {
		s.DeleteUploads = append(s.DeleteUploads, s.UploadID)
	}
	s.forgetUploadLocked()
	s.Sent = 0
	s.RetryBlocked = false
	delete(f.writeResults, ino)
	return f.newWriteHandleLocked(s), oldSize
}

// finishSpoolOpen saves the joined state and applies O_TRUNC after the caller drops f.mu.
func (f *FS) finishSpoolOpen(ino uint64, s *spoolEntry, h uint64, oldSize int64, trunc bool) (uint64, syscall.Errno) {
	if err := f.saveSpool(s); err != nil {
		f.noteEvent(openWriteFailureNote("saving write record", syscall.EIO, err))
		_ = f.Release(h)
		return 0, syscall.EIO
	}
	if trunc {
		// Clear and save the flag before the data shrinks, or a close would drop the truncate.
		f.mu.Lock()
		changing := s.Unchanged && s.Size > 0
		if changing {
			s.Unchanged = false
		}
		f.mu.Unlock()
		if changing {
			if err := f.saveSpool(s); err != nil {
				f.noteEvent(openWriteFailureNote("saving write record", syscall.EIO, err))
				_ = f.Release(h)
				return 0, syscall.EIO
			}
		}
		s.mu.Lock()
		err := os.Truncate(s.dataPath, 0)
		s.mu.Unlock()
		if err != nil {
			f.noteEvent(openWriteFailureNote("truncating spool data file", syscall.EIO, err))
			_ = f.Release(h)
			return 0, syscall.EIO
		}
		f.mu.Lock()
		s.Size = 0
		f.spoolTotal -= oldSize
		if f.spoolTotal < 0 {
			f.spoolTotal = 0
		}
		if rec := f.recs[ino]; rec != nil {
			rec.size = 0
		}
		f.mu.Unlock()
		if err := f.saveSpool(s); err != nil {
			f.noteEvent(openWriteFailureNote("saving write record", syscall.EIO, err))
			_ = f.Release(h)
			return 0, syscall.EIO
		}
	}
	return h, 0
}

func (f *FS) newWriteHandleLocked(s *spoolEntry) uint64 {
	f.nextHandle++
	h := f.nextHandle
	f.writeHandles[h] = s.Ino
	f.handleSpools[h] = s
	return h
}

// Write writes bytes to a spool file, preserving holes as zero-filled bytes.
func (f *FS) Write(handle uint64, off int64, data []byte) (int, syscall.Errno) {
	if f.o.ReadOnly {
		return 0, syscall.EROFS
	}
	if off < 0 {
		return 0, syscall.EINVAL
	}
	f.mu.Lock()
	ino := f.writeHandles[handle]
	s := f.spools[ino]
	f.mu.Unlock()
	if s == nil {
		return 0, syscall.EBADF
	}
	end := off + int64(len(data))
	if end < off {
		return 0, syscall.EFBIG
	}
	f.refreshSpoolQuota()
	f.spoolGrowthMu.Lock()
	defer f.spoolGrowthMu.Unlock()
	f.mu.Lock()
	oldSize := s.Size
	f.mu.Unlock()
	growth := max(int64(0), end-oldSize)
	if errno := f.checkSpoolGrowth(growth); errno != 0 {
		return 0, errno
	}
	if errno := f.clearUnchanged(s); errno != 0 {
		return 0, errno
	}
	s.mu.Lock()
	file, err := os.OpenFile(s.dataPath, os.O_WRONLY, 0)
	if err != nil {
		s.mu.Unlock()
		return 0, syscall.EIO
	}
	n, err := file.WriteAt(data, off)
	_ = file.Close()
	s.mu.Unlock()
	if err != nil {
		return n, syscall.EIO
	}
	if end > oldSize {
		delta := end - oldSize
		f.mu.Lock()
		s.Size = end
		f.spoolTotal += delta
		if r := f.recs[ino]; r != nil {
			r.size = end
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	saveSize := time.Since(s.lastRecord) >= time.Second
	f.mu.Unlock()
	if saveSize {
		if err = f.saveSpool(s); err != nil {
			return n, syscall.EIO
		}
	}
	return n, 0
}

// clearUnchanged saves the record as changed before the first change reaches the spool data.
func (f *FS) clearUnchanged(s *spoolEntry) syscall.Errno {
	f.mu.Lock()
	if !s.Unchanged {
		f.mu.Unlock()
		return 0
	}
	s.Unchanged = false
	err := f.saveSpoolLocked(s)
	if err != nil {
		s.Unchanged = true
	}
	f.mu.Unlock()
	if err != nil {
		return syscall.EIO
	}
	return 0
}

// Truncate changes the size of a spooled file.
func (f *FS) TruncateHandle(handle uint64, size int64) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	if size < 0 {
		return syscall.EINVAL
	}
	f.mu.Lock()
	ino, ok := f.writeHandles[handle]
	if !ok {
		f.mu.Unlock()
		return syscall.EBADF
	}
	s := f.spools[ino]
	f.mu.Unlock()
	if s == nil {
		return syscall.EBADF
	}
	f.refreshSpoolQuota()
	f.spoolGrowthMu.Lock()
	defer f.spoolGrowthMu.Unlock()
	f.mu.Lock()
	old := s.Size
	f.mu.Unlock()
	if size > old {
		if errno := f.checkSpoolGrowth(size - old); errno != 0 {
			return errno
		}
	}
	if size != old {
		if errno := f.clearUnchanged(s); errno != 0 {
			return errno
		}
	}
	s.mu.Lock()
	if err := os.Truncate(s.dataPath, size); err != nil {
		s.mu.Unlock()
		f.noteEvent(eioStepNote("file size not changed", "truncating spool data file", err))
		return syscall.EIO
	}
	s.mu.Unlock()
	f.mu.Lock()
	s.Size = size
	f.spoolTotal += size - old
	if r := f.recs[ino]; r != nil {
		r.size = size
	}
	f.mu.Unlock()
	if err := f.saveSpool(s); err != nil {
		f.noteEvent(eioStepNote("file size not changed", "saving write record", err))
		return syscall.EIO
	}
	return 0
}

// TruncateIno opens and releases the file so size changes use the normal write path.
func (f *FS) TruncateIno(ctx context.Context, ino uint64, size int64) syscall.Errno {
	// Cutting a non-empty file to nothing with no open spool opens it truncated, so the old bytes are never copied
	// from the server first. An empty file or a live spool keeps the plain open: nothing to skip, or one to join.
	f.mu.Lock()
	r := f.recs[ino]
	fresh := size == 0 && r != nil && r.file && r.size > 0 && f.spools[ino] == nil
	f.mu.Unlock()
	h, e := f.OpenWrite(ctx, ino, fresh)
	if e != 0 {
		return e
	}
	e = f.TruncateHandle(h, size)
	re := f.Release(h)
	if e != 0 {
		return e
	}
	return re
}

func (f *FS) Fsync(handle uint64) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	f.mu.Lock()
	ino := f.writeHandles[handle]
	s := f.spools[ino]
	f.mu.Unlock()
	if s == nil {
		return syscall.EBADF
	}
	file, err := os.OpenFile(s.dataPath, os.O_RDWR, 0)
	if err != nil {
		return syscall.EIO
	}
	err = file.Sync()
	_ = file.Close()
	if err != nil {
		return syscall.EIO
	}
	if f.saveSpool(s) != nil {
		return syscall.EIO
	}
	return 0
}
func (f *FS) Flush(handle uint64) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	return 0
}
func (f *FS) Release(handle uint64) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	f.mu.Lock()
	ino, ok := f.writeHandles[handle]
	if !ok {
		f.mu.Unlock()
		return 0
	}
	delete(f.writeHandles, handle)
	opened := f.handleSpools[handle]
	delete(f.handleSpools, handle)
	s := f.spools[ino]
	if s == nil || s != opened {
		// The inode's spool was dropped or replaced after this handle opened; it belongs to someone else now.
		f.mu.Unlock()
		return 0
	}
	s.handles--
	last := s.handles == 0
	if last && s.Unchanged {
		// Decided under the same hold as the last handle, so a joining open can never find a spool about to go.
		f.dropSpoolLocked(s)
		f.keepUnchangedReadersLocked(s)
		f.mu.Unlock()
		f.dropSpoolFiles(s)
		return 0
	}
	if last {
		s.Closed = true
		s.State = "queued"
	}
	f.mu.Unlock()
	if last {
		file, err := os.OpenFile(s.dataPath, os.O_RDWR, 0)
		if err == nil {
			err = file.Sync()
			_ = file.Close()
		}
		if err != nil {
			f.noteEvent(eioStepNote("file not closed cleanly", "syncing spool data file", err))
			return syscall.EIO
		}
		if err := f.saveSpool(s); err != nil {
			f.noteEvent(eioStepNote("file not closed cleanly", "saving write record", err))
			return syscall.EIO
		}
		f.scheduleUpload(s)
	}
	return 0
}

func (f *FS) uploadAfterQuiet(s *spoolEntry) {
	for f.o.SpoolQuiet > 0 {
		f.mu.Lock()
		last := s.lastRecord
		open := !s.Closed || s.handles != 0 || s.held
		f.mu.Unlock()
		if open {
			return
		}
		remaining := f.o.SpoolQuiet
		if !last.IsZero() {
			left := f.o.SpoolQuiet - time.Since(last)
			if left > 0 {
				remaining = left
			} else {
				break
			}
		}
		if f.o.Sleep(f.ctx, remaining) != nil {
			return
		}
		f.mu.Lock()
		current := s.lastRecord
		open = !s.Closed || s.handles != 0 || s.held
		f.mu.Unlock()
		if open {
			return
		}
		if current.Equal(last) {
			break
		}
	}
	backoff := time.Second
	for f.ctx.Err() == nil {
		f.mu.Lock()
		if f.spools[s.Ino] != s || !s.Closed || s.RetryBlocked || s.held {
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
		f.upload(s)
		f.mu.Lock()
		if f.spools[s.Ino] != s {
			f.mu.Unlock()
			return
		}
		state := s.State
		blocked := s.RetryBlocked || s.held
		f.mu.Unlock()
		if blocked {
			return
		}
		delay := backoff
		if state == "quota" {
			delay = 5 * time.Minute
		} else if state == "pending" {
			delay = 5 * time.Minute
		}
		if f.o.Sleep(f.ctx, delay) != nil {
			return
		}
		if state != "quota" && state != "pending" {
			backoff = min(backoff*2, 5*time.Minute)
		}
	}
}

func (f *FS) scheduleUpload(s *spoolEntry) {
	f.mu.Lock()
	if f.ctx.Err() != nil || s.scheduled || s.held {
		f.mu.Unlock()
		return
	}
	s.scheduled = true
	f.wg.Add(1)
	f.mu.Unlock()
	go func() {
		defer f.wg.Done()
		defer func() {
			f.mu.Lock()
			s.scheduled = false
			retry := f.spools[s.Ino] == s && s.Closed && !s.RetryBlocked && !s.held && f.ctx.Err() == nil
			f.mu.Unlock()
			if retry {
				f.scheduleUpload(s)
			}
		}()
		f.uploadAfterQuiet(s)
	}()
}
func (f *FS) upload(s *spoolEntry) {
	select {
	case f.uploadSem <- struct{}{}:
	case <-f.ctx.Done():
		return
	}
	defer func() { <-f.uploadSem }()
	f.mu.Lock()
	if f.ctx.Err() != nil || f.spools[s.Ino] != s || s.busy || s.held {
		f.mu.Unlock()
		return
	}
	s.busy = true
	generation := s.generation
	size := s.Size
	uploadID := s.UploadID
	deleteUploads := append([]string(nil), s.DeleteUploads...)
	ifMatch := s.IfMatch
	spoolName, folder, parent, savedConflictName := s.Name, s.Folder, s.Parent, s.ConflictName
	conflictRecovery := s.RecoveredOpen
	targetName := s.TargetName
	createdName, createdFolder, createdParent := s.CreatedName, s.CreatedFolder, s.CreatedParent
	ctx, cancel := context.WithCancel(f.ctx)
	s.cancel = cancel
	f.mu.Unlock()
	defer func() { cancel(); f.mu.Lock(); s.busy = false; f.mu.Unlock() }()
	valid := func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.spools[s.Ino] == s && s.Closed && s.handles == 0 && s.generation == generation && !s.held
	}
	if !valid() {
		return
	}
	fail := func(state, reason string) {
		f.mu.Lock()
		if f.spools[s.Ino] != s || s.generation != generation || s.handles != 0 {
			f.mu.Unlock()
			return
		}
		s.committing = false
		changed := s.State != state || s.Reason != reason
		s.State = state
		s.Reason = reason
		f.mu.Unlock()
		_ = f.saveSpool(s)
		if changed && state == "pending" {
			f.noteEvent(fmt.Sprintf("%s remains in the write spool at %s: %s", spoolName, s.dataPath, reason))
		}
	}
	oldGone := false // an upload this spool dropped is already gone: the server may have completed it
	if len(deleteUploads) > 0 {
		for _, oldID := range deleteUploads {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), f.o.MetaTimeout)
			err := f.api.DeleteUpload(cleanupCtx, oldID)
			cleanupCancel()
			if err != nil && !errors.Is(err, ErrGone) {
				fail("pending", "could not remove the previous server upload: "+err.Error())
				return
			}
			oldGone = oldGone || err != nil
			f.mu.Lock()
			for i, id := range s.DeleteUploads {
				if id == oldID {
					s.DeleteUploads = append(s.DeleteUploads[:i], s.DeleteUploads[i+1:]...)
					break
				}
			}
			f.mu.Unlock()
			if f.saveSpool(s) != nil {
				fail("pending", "could not save upload cleanup state")
				return
			}
		}
	}
	if oldGone && uploadID == "" && !conflictRecovery {
		// The dropped upload was gone before we deleted it: a last piece we cancelled may have completed on the
		// server. If the server already holds these exact bytes, adopt that version instead of replacing it again.
		matched, matchErr := f.spoolMatchesServer(ctx, s, generation)
		if matched {
			return
		}
		if matchErr != nil {
			if ctx.Err() == nil {
				fail("transient", matchErr.Error())
			}
			return
		}
	}
	if uploadID != "" && createdName == "" && !conflictRecovery {
		// An older version saved this upload without the name it was created under: ask the server how it stands.
		stop, err := f.settleLegacyUpload(ctx, s, generation, uploadID, spoolName)
		if err != nil {
			if ctx.Err() == nil {
				fail("transient", err.Error())
			}
			return
		}
		if stop {
			return
		}
	}
	if targetName == "" {
		targetName = spoolName
	}
	if conflictRecovery {
		if savedConflictName != "" {
			targetName = savedConflictName
		} else {
			targetName = conflictName(spoolName, f.now())
		}
	}
	f.mu.Lock()
	if f.spools[s.Ino] != s || s.generation != generation || !s.Closed || s.handles != 0 || s.held {
		f.mu.Unlock()
		return
	}
	if conflictRecovery {
		s.ConflictName = targetName
	} else if targetName == spoolName {
		s.TargetName = ""
	} else {
		s.TargetName = targetName
	}
	f.mu.Unlock()
	if f.saveSpool(s) != nil {
		fail("pending", "could not save upload target")
		return
	}
	fresh := false // this call made the upload, so its offset is 0 and a HEAD would only repeat that
	if uploadID == "" {
		upl, createdNode, createETag, err := f.api.CreateUpload(ctx, UploadTarget{Folder: folder, Parent: parent, Name: targetName, OnConflict: func() string {
			if ifMatch != "" && !conflictRecovery {
				return "replace"
			}
			if conflictRecovery {
				return "rename"
			}
			return "fail"
		}(), IfMatch: func() string {
			if conflictRecovery {
				return ""
			}
			return ifMatch
		}()}, size)
		if errors.Is(err, ErrNameTaken) && !awaitingCommit(err) && !conflictRecovery {
			targetName = conflictName(spoolName, f.now())
			f.mu.Lock()
			if f.spools[s.Ino] == s && s.generation == generation {
				s.ConflictName = targetName
			}
			f.mu.Unlock()
			if f.saveSpool(s) != nil {
				fail("pending", "could not save upload target")
				return
			}
			upl, createdNode, createETag, err = f.api.CreateUpload(ctx, UploadTarget{Folder: folder, Parent: parent, Name: targetName, OnConflict: "rename"}, size)
			if err == nil || awaitingCommit(err) {
				f.mu.Lock()
				f.noteLocked("conflictname", fmt.Sprintf("%d.%d", s.Ino, generation),
					fmt.Sprintf("%s was saved as %s because %s already exists on the server", spoolName, targetName, spoolName))
				f.mu.Unlock()
				f.flushNotes()
			}
		}
		if err != nil {
			if awaitingCommit(err) {
				if ae := apiError(err); ae != nil {
					if uplID, ok := ae.Details["upload_id"].(string); ok && id.Valid("upl", uplID) {
						upl = uplID
					}
				}
				if upl != "" {
					uploadID = upl
				} else {
					fail("pending", err.Error())
					return
				}
			} else {
				fail(uploadFailureState(err), err.Error())
				return
			}
		}
		if createdNode != "" {
			f.finishSpoolWithETag(s, 0, createdNode, createETag, generation)
			return
		}
		fresh = err == nil // an awaiting-commit answer (err set, upload id taken from it) still asks for its offset
		f.mu.Lock()
		if f.spools[s.Ino] != s || s.generation != generation || !s.Closed || s.handles != 0 {
			retained := f.spools[s.Ino] == s
			if retained {
				s.DeleteUploads = append(s.DeleteUploads, upl)
			}
			f.mu.Unlock()
			if retained {
				_ = f.saveSpool(s)
			}
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), f.o.MetaTimeout)
			cleanupErr := f.api.DeleteUpload(cleanupCtx, upl)
			cleanupCancel()
			if retained && (cleanupErr == nil || errors.Is(cleanupErr, ErrGone)) {
				f.mu.Lock()
				for i, id := range s.DeleteUploads {
					if id == upl {
						s.DeleteUploads = append(s.DeleteUploads[:i], s.DeleteUploads[i+1:]...)
						break
					}
				}
				f.mu.Unlock()
				_ = f.saveSpool(s)
			}
			return
		} else {
			s.UploadID = upl
			s.CreatedName, s.CreatedFolder, s.CreatedParent = targetName, folder, parent
			f.mu.Unlock()
		}
		uploadID = upl
		createdName, createdFolder, createdParent = targetName, folder, parent
		if f.saveSpool(s) != nil {
			fail("pending", "could not save upload state")
			return
		}
	}
	if createdName == "" {
		// No creation record survived (an old record that did not settle): the target now is the best there is.
		createdName, createdFolder, createdParent = targetName, folder, parent
	}
	var off int64
	var err error
	if !fresh {
		off, err = f.api.UploadOffset(ctx, uploadID)
	}
	if errors.Is(err, ErrGone) {
		// The server may have completed the upload under its creation name before this run saw the answer.
		moved, moveErr := f.settleRenamedGone(ctx, s, generation, uploadID, conflictRecovery, createdFolder, createdParent, createdName, spoolName)
		if moved {
			return
		}
		if moveErr != nil {
			if ctx.Err() == nil {
				fail("transient", moveErr.Error())
			}
			return
		}
		matched, matchErr := f.spoolMatchesServer(ctx, s, generation)
		if matched {
			return
		}
		if matchErr != nil {
			if ctx.Err() == nil {
				fail("transient", matchErr.Error())
			}
			return
		}
		f.mu.Lock()
		if f.spools[s.Ino] != s || s.generation != generation || s.handles != 0 || s.held {
			f.mu.Unlock()
			return
		}
		s.forgetUploadLocked()
		s.Sent = 0
		s.State = "queued"
		f.mu.Unlock()
		_ = f.saveSpool(s)
		return
	}
	if err != nil {
		fail(uploadFailureState(err), err.Error())
		return
	}
	maxPiece, err := f.api.MaxPiece(ctx)
	if err != nil {
		fail(uploadFailureState(err), err.Error())
		return
	}
	piece := min(maxPiece, int64(64<<20))
	if piece <= 0 {
		piece = 1 << 20
	}
	for off < size {
		if !valid() {
			return
		}
		n := min(piece, size-off)
		f.mu.Lock()
		if f.spools[s.Ino] != s || s.generation != generation || !s.Closed || s.handles != 0 {
			f.mu.Unlock()
			return
		}
		s.mu.Lock()
		f.mu.Unlock()
		file, e := os.Open(s.dataPath)
		if e != nil {
			s.mu.Unlock()
			fail("pending", "could not read the local spool: "+e.Error())
			return
		}
		piece, e := io.ReadAll(io.NewSectionReader(file, off, n))
		_ = file.Close()
		s.mu.Unlock()
		if e != nil || int64(len(piece)) != n {
			reason := "short read"
			if e != nil {
				reason = e.Error()
			}
			fail("pending", "could not read the local spool: "+reason)
			return
		}
		// A rename that arrives while the last piece is on the wire cannot restart the upload; it records the target and
		// this loop moves the finished node when the reply comes.
		f.mu.Lock()
		s.lastSent = off+n == size && f.spools[s.Ino] == s && s.generation == generation
		f.mu.Unlock()
		pieceCtx := ctx
		pieceDone := false
		if off+n == size {
			// Every attempt of the request writes its body afresh; only a complete write (no error) arms the flag.
			pieceCtx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err != nil {
					return
				}
				f.mu.Lock()
				if !pieceDone && f.spools[s.Ino] == s && s.generation == generation {
					s.answerPending = true
				}
				f.mu.Unlock()
			}})
		}
		next, pieceNode, pieceETag, e := f.api.UploadPiece(pieceCtx, uploadID, off, piece)
		f.mu.Lock()
		pieceDone = true
		s.lastSent = false
		s.answerPending = false
		movedTo, moved := f.pieceRenamedLocked(s, generation, conflictRecovery, createdFolder, createdParent, createdName)
		if moved && e != nil && !awaitingCommit(e) {
			// The upload did not finish: start again under the recorded target.
			replace := s.ReplaceTarget
			f.restartSpoolLocked(s, s.Folder, f.uploadParentLocked(s.Folder, s.Parent), s.ParentRoute, movedTo.Name, s.NodeID, s.IfMatch)
			s.ReplaceTarget = replace
		}
		f.mu.Unlock()
		if e == nil && pieceNode != "" && moved {
			if err := f.finishRenamedUpload(ctx, s, generation, pieceNode, pieceETag, movedTo, spoolName); err != nil {
				// The record keeps the upload id and where it was created: the next run settles it from there.
				if ctx.Err() == nil {
					fail("transient", err.Error())
				}
			}
			return
		}
		if e != nil {
			if awaitingCommit(e) {
				break
			}
			if errors.Is(e, ErrTransient) {
				fail("transient", e.Error())
				return
			}
			if errors.Is(e, ErrQuota) {
				fail("quota", e.Error())
				return
			}
			fail("pending", e.Error())
			return
		}
		if pieceNode != "" {
			f.finishSpoolWithETag(s, 0, pieceNode, pieceETag, generation)
			return
		}
		off = next
		f.mu.Lock()
		if f.spools[s.Ino] != s || s.generation != generation || s.handles != 0 {
			f.mu.Unlock()
			return
		}
		s.Sent = off
		f.mu.Unlock()
		_ = f.saveSpool(s)
	}
	if !valid() {
		return
	}
	// A namespace change may retarget the commit while bytes are in flight. Read its latest
	// destination immediately before committing; rename never waits for byte transfer.
	f.mu.Lock()
	if f.spools[s.Ino] != s || s.generation != generation || s.handles != 0 || s.held {
		f.mu.Unlock()
		return
	}
	if !conflictRecovery && s.TargetName != "" {
		targetName = s.TargetName
	}
	ifMatch = s.IfMatch
	retargetReplace := !conflictRecovery && s.ReplaceTarget && s.NodeID != ""
	match := (*string)(nil)
	if conflictRecovery {
		match = ptrString("")
	} else if retargetReplace && ifMatch != "" {
		match = &ifMatch
	}
	s.committing = true
	f.mu.Unlock()
	committedNode, committedETag, err := commitUpload(ctx, f.api, uploadID, targetName, func() string {
		if conflictRecovery {
			return "rename"
		}
		if retargetReplace {
			return "replace"
		}
		return ""
	}(), match)
	if err != nil && !errors.Is(err, ErrPrecondition) && !errors.Is(err, ErrConflict) {
		f.mu.Lock()
		s.committing = false
		f.mu.Unlock()
	}
	if errors.Is(err, ErrPrecondition) || errors.Is(err, ErrConflict) {
		copyBase := conflictName(spoolName, f.now())
		copyName := copyBase
		for counter := 1; counter <= 100; counter++ {
			if counter > 1 {
				copyName = numberedConflictName(copyBase, counter)
			}
			f.mu.Lock()
			if f.spools[s.Ino] != s || s.generation != generation {
				// A reopen left this commit running (joinSpoolLocked does not cancel one in flight). It must not
				// make a conflict copy of bytes the newer generation still owns: that generation uploads and
				// handles its own conflict.
				if f.spools[s.Ino] == s {
					s.committing = false
				}
				f.mu.Unlock()
				return
			}
			s.ConflictName = copyName
			f.mu.Unlock()
			if f.saveSpool(s) != nil {
				fail("pending", "could not save conflict copy target")
				return
			}
			copyNode, copyETag, e := f.api.CommitUpload(ctx, uploadID, copyName, "fail", ptrString(""))
			if e == nil {
				f.noteEvent(fmt.Sprintf("%s was saved as %s because the server copy changed", spoolName, copyName))
				f.finishSpoolWithETag(s, syscall.EIO, copyNode, copyETag, generation)
				return
			}
			if errors.Is(e, ErrGone) {
				f.mu.Lock()
				if f.spools[s.Ino] == s && s.generation == generation && s.handles == 0 {
					s.RetryBlocked = true
				}
				f.mu.Unlock()
				fail("pending", "the upload disappeared before its conflict copy was committed")
				return
			}
			if !errors.Is(e, ErrNameTaken) {
				if errors.Is(e, ErrConflict) {
					f.mu.Lock()
					if f.spools[s.Ino] == s && s.generation == generation {
						s.RetryBlocked = true
					}
					f.mu.Unlock()
				}
				fail("pending", "conflict copy could not be saved: "+e.Error())
				return
			}
		}
		f.mu.Lock()
		if f.spools[s.Ino] == s && s.generation == generation {
			s.RetryBlocked = true
		}
		f.mu.Unlock()
		fail("pending", "conflict copy name is still unavailable after 100 attempts")
		return
	}
	if err != nil {
		fail(uploadFailureState(err), err.Error())
		return
	}
	f.finishSpoolWithETag(s, 0, committedNode, committedETag, generation)
}

func commitUpload(ctx context.Context, api API, uploadID, name, onConflict string, ifMatch *string) (string, string, error) {
	return api.CommitUpload(ctx, uploadID, name, onConflict, ifMatch)
}
func awaitingCommit(err error) bool {
	if errors.Is(err, ErrAwaitingCommit) {
		return true
	}
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Details["state"] == "awaiting_commit"
}
func apiError(err error) *client.APIError {
	var ae *client.APIError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

func (f *FS) spoolMatchesServer(parent context.Context, s *spoolEntry, generation uint64) (bool, error) {
	f.mu.Lock()
	if f.spools[s.Ino] != s || s.generation != generation {
		f.mu.Unlock()
		return false, context.Canceled
	}
	parentRoute, nodeID, size := s.ParentRoute, s.NodeID, s.Size
	conflictNameSet := s.ConflictName != ""
	name := s.ConflictName
	if name == "" {
		name = s.TargetName
	}
	if name == "" {
		name = s.Name
	}
	ctx, cancel := context.WithTimeout(parent, f.o.MetaTimeout)
	f.mu.Unlock()
	defer cancel()
	nodes, err := f.api.Children(ctx, parentRoute)
	if err != nil {
		return false, err
	}
	var candidates []Node
	for _, n := range nodes {
		if (conflictNameSet || nodeID == "" || n.ID == nodeID) && n.Name == name && n.Size == size && n.SHA256 != "" {
			candidates = append(candidates, n)
		}
	}
	if len(candidates) == 0 {
		return false, nil
	}
	cancel()
	s.mu.Lock()
	file, err := os.Open(s.dataPath)
	if err != nil {
		s.mu.Unlock()
		return false, fmt.Errorf("open local spool for recovery hash: %w", err)
	}
	h := sha256.New()
	buf := make([]byte, 256<<10)
	for {
		if err = parent.Err(); err != nil {
			break
		}
		var n int
		n, err = file.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			err = nil
			break
		}
		if err != nil {
			break
		}
	}
	_ = file.Close()
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	want := hex.EncodeToString(h.Sum(nil))
	for _, n := range candidates {
		if !strings.EqualFold(n.SHA256, want) {
			continue
		}
		f.finishSpoolWithETag(s, 0, n.ID, acceptedETag(n.ETag), generation)
		return true, nil
	}
	return false, nil
}
func ptrString(s string) *string { return &s }
func uploadFailureState(err error) string {
	if errors.Is(err, ErrQuota) {
		return "quota"
	}
	if errors.Is(err, ErrTransient) {
		return "transient"
	}
	return "pending"
}
func conflictName(name string, now time.Time) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	suffix := " (conflict " + now.Local().Format("2006-01-02 1504") + ")"
	candidate := base + suffix + ext
	clean, _, err := names.Clean(candidate)
	if err == nil {
		return clean
	}
	return "conflict" + ext
}
func numberedConflictName(name string, n int) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	candidate := fmt.Sprintf("%s %d%s", base, n, ext)
	clean, _, err := names.Clean(candidate)
	if err == nil {
		return clean
	}
	fallback := fmt.Sprintf("conflict %d%s", n, ext)
	if clean, _, fallbackErr := names.Clean(fallback); fallbackErr == nil {
		return clean
	}
	return "conflict"
}

func (f *FS) finishSpoolWithETag(s *spoolEntry, result syscall.Errno, committedNode, responseETag string, generation uint64) {
	f.mu.Lock()
	s.committing = false
	committedETag := responseETag
	if f.spools[s.Ino] != s || s.generation != generation || s.handles != 0 {
		if result == 0 && committedNode != "" && f.spools[s.Ino] == s && s.generation != generation {
			if rec := f.recs[s.Ino]; rec != nil {
				rec.node, rec.route = committedNode, committedNode
				// shortcut: s.Size is the newer generation's length, not the committed one; serverSize
				// is read only after rec.etag moves past s.IfMatch, and each such move sets it. Pass
				// the committed size from upload() if anything reads it sooner.
				rec.etag, rec.serverSize = committedETag, s.Size
				s.NodeID, s.IfMatch = committedNode, committedETag
				f.dropNewKeyLocked(rec, s.Ino)
				f.inos[inoKey{space: rec.space, node: committedNode}] = s.Ino
				f.mu.Unlock()
				_ = f.saveSpool(s)
				return
			}
		}
		f.mu.Unlock()
		return
	}
	delete(f.spools, s.Ino)
	f.spoolTotal -= s.Size
	rec := f.recs[s.Ino]
	if result == 0 && committedNode != "" {
		// shortcut: a read handle kept open over an hour after its commit gets EIO; track read handles if that matters
		f.recordCommittedLocked(s, committedETag)
		if rec != nil {
			if rec.node != "" && rec.node != committedNode {
				delete(f.inos, inoKey{space: rec.space, node: rec.node})
			}
			f.dropNewKeyLocked(rec, s.Ino)
			rec.node = committedNode
			rec.route = committedNode
			rec.etag, rec.serverSize = committedETag, s.Size
			s.IfMatch = committedETag
			s.NodeID = committedNode
			f.inos[inoKey{space: rec.space, node: committedNode}] = s.Ino
		}
	}
	if rec != nil && committedNode != "" {
		f.invalidateParentLocked(rec.space, s.ParentRoute)
	}
	f.writeResults[s.Ino] = result
	f.mu.Unlock()
	_ = os.Remove(s.dataPath)
	_ = os.Remove(s.recordPath)
}

// recordCommittedLocked lets read handles that pinned the spool keep reading its bytes after the spool files go.
func (f *FS) recordCommittedLocked(s *spoolEntry, etag string) {
	now := f.now()
	cutoff := now.Add(-time.Hour)
	for path, committed := range f.committed {
		if committed.At.Before(cutoff) {
			delete(f.committed, path)
		}
	}
	f.committed[s.dataPath] = committedSpool{ETag: etag, Size: s.Size, At: now}
}

// keepUnchangedReadersLocked is what the last close of an unchanged open does besides dropping the spool: readers
// that pinned it keep reading, and a parent listing that is out of date is read again. The spool's size stood in for
// the record's, so when the server's version moved on meanwhile, the size the server gave takes its place.
func (f *FS) keepUnchangedReadersLocked(s *spoolEntry) {
	f.recordCommittedLocked(s, s.IfMatch)
	rec := f.recs[s.Ino]
	if rec == nil {
		return
	}
	if rec.etag != s.IfMatch {
		rec.size = rec.serverSize
	}
	if rec.etag != s.IfMatch || f.listedAtOtherSizeLocked(rec, s) {
		f.invalidateParentLocked(rec.space, s.ParentRoute)
	}
}

// listedAtOtherSizeLocked spares a close that changed nothing a listing request: only a wrong size needs a new listing.
func (f *FS) listedAtOtherSizeLocked(rec *nodeRec, s *spoolEntry) bool {
	for key := range f.dirByParent[s.ParentRoute] {
		d := f.dirs[key]
		if key.space != rec.space || d == nil {
			continue
		}
		for _, e := range d.entries {
			if e.Attr.Ino == s.Ino && e.Attr.Size != rec.size {
				return true
			}
		}
	}
	return false
}

func (f *FS) noteEvent(msg string) {
	f.mu.Lock()
	f.noteEventLocked(msg)
	f.mu.Unlock()
	f.flushNotes()
}
func spoolErrno(err error) syscall.Errno {
	var en syscall.Errno
	if errors.As(err, &en) {
		return en
	}
	return syscall.EIO
}

func openWriteFailureNote(step string, errno syscall.Errno, err error) string {
	var osErr syscall.Errno
	if errors.As(err, &osErr) {
		return fmt.Sprintf("file cannot be opened for writing: %s: %s: %s", step, errno, osErr)
	}
	return fmt.Sprintf("file cannot be opened for writing: %s: %s: %s", step, errno, "operation failed")
}

// eioStepNote names the step behind an EIO answer and the OS error text, never a path or file contents.
func eioStepNote(what, step string, err error) string {
	var osErr syscall.Errno
	if errors.As(err, &osErr) {
		return fmt.Sprintf("%s: %s: %s", what, step, osErr)
	}
	return fmt.Sprintf("%s: %s: operation failed", what, step)
}

type PendingWrite struct {
	Path          string
	Size, Sent    int64
	State, Reason string
	RetryBlocked  bool
}

// PendingCounts counts what Pending lists, without building any path: waiting files, and the ones that need the user.
func (f *FS) PendingCounts() (pending, blocked int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.spools {
		if s.Unchanged {
			continue
		}
		pending++
		if s.RetryBlocked {
			blocked++
		}
	}
	return pending, blocked
}

func (f *FS) Pending() []PendingWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]PendingWrite, 0, len(f.spools))
	var byNode map[string]*nodeRec
	for _, s := range f.spools {
		if s.Unchanged { // a read-write open that changed nothing never uploads: its last close drops it
			continue
		}
		if byNode == nil {
			byNode = make(map[string]*nodeRec, len(f.recs))
			for _, r := range f.recs {
				if r.node != "" {
					byNode[r.node] = r
				}
			}
		}
		path := f.pendingPathLocked(s, byNode)
		out = append(out, PendingWrite{Path: path, Size: s.Size, Sent: s.Sent, State: s.State, Reason: s.Reason, RetryBlocked: s.RetryBlocked})
	}
	return out
}

func (f *FS) pendingPathLocked(s *spoolEntry, byNode map[string]*nodeRec) string {
	parts := []string{s.Name}
	parent := s.ParentRoute
	for parent != "" && parent != s.Folder {
		found := byNode[parent]
		if found == nil {
			break
		}
		parts = append(parts, found.name)
		parent = found.parent
	}
	if f.o.Folder == "" {
		if sp := f.spaces[s.Folder]; sp != nil && sp.name != "" {
			parts = append(parts, sp.name)
		}
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, "/")
}

func (f *FS) WaitPending(ctx context.Context) {
	for {
		f.mu.Lock()
		pending := 0
		for _, s := range f.spools {
			if !s.RetryBlocked {
				pending++
			}
		}
		f.mu.Unlock()
		if pending == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// uploadParentLocked is uploadParentID for a caller that holds f.mu.
func (f *FS) uploadParentLocked(folder, parentID string) string {
	if sp := f.spaces[folder]; sp != nil && parentID != "" && parentID == sp.rootNode {
		return ""
	}
	return parentID
}

// pieceRenamedLocked reports where a rename moved the file after its upload was created, when it did.
func (f *FS) pieceRenamedLocked(s *spoolEntry, generation uint64, conflictRecovery bool, folder, parent, createdName string) (MoveTarget, bool) {
	if conflictRecovery || f.spools[s.Ino] != s || s.generation != generation {
		return MoveTarget{}, false
	}
	to := f.recordedTargetLocked(s)
	if to.Name == createdName && f.uploadParentLocked(s.Folder, s.Parent) == f.uploadParentLocked(folder, parent) && s.Folder == folder {
		return MoveTarget{}, false
	}
	return to, true
}

// recordedTargetLocked is where the spool's file belongs now: the name, folder and parent its record holds.
func (f *FS) recordedTargetLocked(s *spoolEntry) MoveTarget {
	name := s.TargetName
	if name == "" {
		name = s.Name
	}
	policy := "fail"
	if s.ReplaceTarget && s.NodeID != "" {
		policy = "replace"
	}
	return MoveTarget{Folder: s.Folder, Parent: s.Parent, Name: name, OnConflict: policy}
}

// settleRenamedGone is for an upload the server no longer holds open. When a rename moved the file since the upload was
// created and the server completed the upload, the node sits under the creation name: it is moved to the recorded one.
// It reports true when it finished the spool; false with no error means nothing to move, and the caller goes on.
func (f *FS) settleRenamedGone(ctx context.Context, s *spoolEntry, generation uint64, uploadID string, conflictRecovery bool,
	createdFolder, createdParent, createdName, spoolName string) (bool, error) {
	f.mu.Lock()
	to, renamed := f.pieceRenamedLocked(s, generation, conflictRecovery, createdFolder, createdParent, createdName)
	f.mu.Unlock()
	if !renamed {
		return false, nil
	}
	st, err := f.api.CheckUpload(ctx, uploadID)
	if errors.Is(err, ErrGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Completed || st.NodeID == "" {
		return false, nil
	}
	if done, err := f.finishIfNamed(ctx, s, generation, st.NodeID, to.Name); done || err != nil {
		return done, err
	}
	if err := f.finishRenamedUpload(ctx, s, generation, st.NodeID, st.ETag, to, spoolName); err != nil {
		return false, err
	}
	return true, nil
}

// finishIfNamed finishes the spool when node already sits in its folder under name: a move that landed before the
// last run ended must not be repeated (a repeated rename-over would find its target gone and make a conflict copy).
func (f *FS) finishIfNamed(ctx context.Context, s *spoolEntry, generation uint64, node, name string) (bool, error) {
	f.mu.Lock()
	parentRoute := s.ParentRoute
	f.mu.Unlock()
	kids, err := f.api.Children(ctx, parentRoute)
	if err != nil {
		return false, fmt.Errorf("list the folder of the finished upload: %w", err)
	}
	for _, k := range kids {
		if k.ID == node && k.Name == name {
			f.finishSpoolWithETag(s, 0, k.ID, acceptedETag(k.ETag), generation)
			return true, nil
		}
	}
	return false, nil
}

// settleLegacyUpload settles a restored upload whose record has no creation name (an older version wrote it), so the
// rename cannot be told from the name. A finished upload is moved by id to the recorded target; an open one is dropped
// and the upload starts again under that target. An upload the server has lost is left to the caller. An answer that is
// no answer is an error and nothing changes. It reports true when it dealt with the record.
func (f *FS) settleLegacyUpload(ctx context.Context, s *spoolEntry, generation uint64, uploadID, spoolName string) (bool, error) {
	st, err := f.api.CheckUpload(ctx, uploadID)
	if errors.Is(err, ErrGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f.mu.Lock()
	if f.spools[s.Ino] != s || s.generation != generation || !s.Closed || s.handles != 0 || s.held {
		f.mu.Unlock()
		return true, nil
	}
	if !st.Completed {
		s.DeleteUploads = append(s.DeleteUploads, uploadID)
		s.forgetUploadLocked()
		s.Sent = 0
		s.State, s.Reason = "queued", ""
		f.mu.Unlock()
		if err := f.saveSpool(s); err != nil {
			return false, fmt.Errorf("save the restarted upload: %w", err)
		}
		return true, nil
	}
	to := f.recordedTargetLocked(s)
	f.mu.Unlock()
	if st.NodeID == "" {
		return false, nil // the caller may not read the file: go on as for any upload the server lost
	}
	if done, err := f.finishIfNamed(ctx, s, generation, st.NodeID, to.Name); done || err != nil {
		return done, err
	}
	if err := f.finishRenamedUpload(ctx, s, generation, st.NodeID, st.ETag, to, spoolName); err != nil {
		return false, err
	}
	return true, nil
}

// retryMayFix reports whether a failed call may succeed on a later run. It is an allow-list: a cancelled context (the
// mount stopped, the record must survive), a transient error, or an API answer of 401 (the token is not working now) or
// 5xx. Anything else (a quota, a refused target, not found, forbidden, a conflict, any other 4xx, an error that is not
// the server's) is final: the caller notes it and finishes, so the user hears of it and no retry loops in silence.
func retryMayFix(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, ErrTransient) {
		return true
	}
	if errors.Is(err, ErrQuota) {
		return false
	}
	var ae *client.APIError
	return errors.As(err, &ae) && (ae.Status >= 500 || ae.Status == http.StatusUnauthorized)
}

// finishRenamedUpload moves a node the server completed under the name the upload was created with to the name a
// rename gave it meanwhile. A name that is taken or changed gets a conflict copy, as a failed replace does. It returns
// an error, and leaves the spool and its record untouched, when a retry may fix the failure; nil means it finished.
func (f *FS) finishRenamedUpload(ctx context.Context, s *spoolEntry, generation uint64, node, etag string, to MoveTarget, spoolName string) error {
	var n Node
	var err error
	conflict := false
	if to.OnConflict == "replace" {
		// Replace only the version the edit was based on, as Rename does: the move's If-Match guards the new node only.
		f.mu.Lock()
		target, base := s.NodeID, s.IfMatch
		f.mu.Unlock()
		kids, listErr := f.api.Children(ctx, to.Parent)
		if listErr != nil && retryMayFix(ctx, listErr) {
			return fmt.Errorf("list the folder to replace in: %w", listErr)
		}
		found := false
		for _, k := range kids {
			if k.ID == target && k.ETag == base {
				found = true
			}
		}
		conflict = listErr != nil || !found
	}
	if !conflict {
		n, err = f.api.MoveNode(ctx, node, etag, to)
	}
	result := syscall.Errno(0)
	if conflict || errors.Is(err, ErrPrecondition) || errors.Is(err, ErrConflict) || errors.Is(err, ErrNameTaken) {
		copyBase := conflictName(spoolName, f.now())
		for counter := 1; counter <= 100; counter++ {
			copyName := copyBase
			if counter > 1 {
				copyName = numberedConflictName(copyBase, counter)
			}
			to.Name, to.OnConflict = copyName, "fail"
			if n, err = f.api.MoveNode(ctx, node, etag, to); err == nil {
				f.noteEvent(fmt.Sprintf("%s was saved as %s because the server copy changed", spoolName, copyName))
				result = syscall.EIO
				break
			}
			if !errors.Is(err, ErrNameTaken) {
				break
			}
		}
	}
	if err != nil {
		if retryMayFix(ctx, err) {
			return fmt.Errorf("move the finished upload to its name: %w", err)
		}
		// The bytes are on the server under the old name; keep that node rather than lose the file.
		f.noteEvent(fmt.Sprintf("%s could not be renamed on the server: %v", spoolName, err))
		n = Node{ID: node, ETag: etag}
	}
	f.finishSpoolWithETag(s, result, n.ID, n.ETag, generation)
	return nil
}
