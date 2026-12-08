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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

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
	Size          int64  `json:"size"`
	IfMatch       string `json:"if_match"`
	UploadID      string `json:"upload_id,omitempty"`
	Sent          int64  `json:"sent"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	Closed        bool   `json:"closed"`
	RecoveredOpen bool   `json:"recovered_open,omitempty"`
	RetryBlocked  bool   `json:"retry_blocked,omitempty"`
	Ino           uint64 `json:"ino"`
	NodeID        string `json:"node_id,omitempty"`
}

type spoolEntry struct {
	spoolRecord
	dataPath   string
	recordPath string
	handles    int
	busy       bool
	cancel     context.CancelFunc
	mu         sync.Mutex
}

// initSpool creates the private identity-specific spool and restores its durable records.
func (f *FS) initSpool() error {
	if f.o.Identity == "" {
		f.o.Identity = f.apiIdentity()
	}
	sum := sha256.Sum256([]byte(f.o.Identity))
	f.spoolDir = filepath.Join(f.o.CacheDir, "spool", hex.EncodeToString(sum[:])[:16])
	if err := os.MkdirAll(f.spoolDir, 0o700); err != nil {
		return fmt.Errorf("create the write spool: %w", err)
	}
	if err := os.Chmod(f.spoolDir, 0o700); err != nil {
		return fmt.Errorf("protect the write spool: %w", err)
	}
	entries, err := os.ReadDir(f.spoolDir)
	if err != nil {
		return fmt.Errorf("read the write spool: %w", err)
	}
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
		if json.Unmarshal(b, &rec) != nil || rec.ID == "" || rec.Size < 0 {
			continue
		}
		dp := filepath.Join(f.spoolDir, rec.ID+".data")
		info, err := os.Stat(dp)
		if err != nil {
			continue
		}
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
			s.Ino = f.inoLocked(inoKey{space: s.Folder, node: "new:" + s.ParentRoute + ":" + s.Name})
		}
		f.spools[s.Ino] = s
		f.recs[s.Ino] = &nodeRec{ino: s.Ino, space: s.Folder, node: s.NodeID, name: s.Name, file: true, parent: s.ParentRoute, size: s.Size, etag: s.IfMatch, route: s.NodeID}
		f.spoolTotal += s.Size
		f.scheduleUpload(s)
	}
	return nil
}

func (f *FS) apiIdentity() string { return "selfcloud-mount-local" }

func (f *FS) checkSpoolGrowth(growth int64) syscall.Errno {
	if growth <= 0 {
		return 0
	}
	f.mu.Lock()
	total := f.spoolTotal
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
	ctx, cancel := context.WithTimeout(f.ctx, f.o.MetaTimeout)
	defer cancel()
	f.mu.Lock()
	stale := !f.quotaRead || f.now().Sub(f.quotaAt) >= 30*time.Second
	f.mu.Unlock()
	if stale {
		u, e := f.api.Usage(ctx)
		f.mu.Lock()
		f.quotaRead = true
		f.quotaAt = f.now()
		if e == nil {
			f.quotaLimited = u.Limited
			f.quotaFree = max(u.Free, 0)
		}
		f.mu.Unlock()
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
		return nil, err
	}
	if err = file.Truncate(initial); err != nil {
		file.Close()
		return nil, err
	}
	_ = file.Close()
	f.spools[ino] = s
	f.spoolTotal += initial
	delete(f.writeResults, ino)
	if err = f.saveSpool(s); err != nil {
		delete(f.spools, ino)
		f.spoolTotal -= initial
		_ = os.Remove(s.dataPath)
		return nil, err
	}
	return s, nil
}

func (f *FS) saveSpool(s *spoolEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(s.spoolRecord)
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
	d, err := os.Open(s.recordPath)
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
		parentID = ""
	}
	return sp.folderID, parentID, r.route, 0
}

// Create creates an empty spooled file, or opens an existing file with the same shown name for writing.
func (f *FS) Create(ctx context.Context, parent uint64, name string) (Attr, uint64, syscall.Errno) {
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
		f.mu.Lock()
		r := f.recs[attr.Ino]
		file := r != nil && r.file
		f.mu.Unlock()
		if !file {
			return Attr{}, 0, syscall.EISDIR
		}
		h, e := f.OpenWrite(ctx, attr.Ino, true)
		attr.Size = 0
		return attr, h, e
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ino := f.inoLocked(inoKey{space: folder, node: "new:" + route + ":" + name})
	r := &nodeRec{ino: ino, space: folder, name: name, file: true, parent: route, route: ""}
	f.recs[ino] = r
	s, err := f.newSpoolLocked(ino, route, folder, parentID, name, "", 0)
	if err != nil {
		delete(f.recs, ino)
		return Attr{}, 0, spoolErrno(err)
	}
	return Attr{Ino: ino, Size: s.Size}, f.newWriteHandleLocked(s), 0
}

// OpenWrite opens an existing file into the spool. A non-truncating open first copies the pinned server bytes.
func (f *FS) OpenWrite(ctx context.Context, ino uint64, trunc bool) (uint64, syscall.Errno) {
	if f.o.ReadOnly {
		return 0, syscall.EROFS
	}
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
		oldUpload := s.UploadID
		oldSize := s.Size
		s.handles++
		s.Closed = false
		s.State = "writing"
		if s.cancel != nil {
			s.cancel()
		}
		s.UploadID = ""
		s.Sent = 0
		s.RetryBlocked = false
		delete(f.writeResults, ino)
		h := f.newWriteHandleLocked(s)
		f.mu.Unlock()
		if trunc {
			s.mu.Lock()
			err := os.Truncate(s.dataPath, 0)
			s.mu.Unlock()
			if err != nil {
				return h, syscall.EIO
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
			if f.saveSpool(s) != nil {
				return h, syscall.EIO
			}
		}
		if oldUpload != "" {
			ctx, cancel := context.WithTimeout(context.Background(), f.o.MetaTimeout)
			_ = f.api.DeleteUpload(ctx, oldUpload)
			cancel()
		}
		return h, 0
	}
	folder := r.space
	parent := r.parent
	route := parent
	if route == "" {
		route = folder
	}
	sp := f.spaces[folder]
	if sp == nil || sp.shared || sp.folderID == "" {
		f.mu.Unlock()
		return 0, syscall.EACCES
	}
	name := r.name
	etag := r.etag
	size := r.size
	oldHandle := Handle{ETag: etag, Size: size}
	f.mu.Unlock()
	initial := int64(0)
	if !trunc {
		initial = size
	}
	seed := ""
	if initial > 0 {
		tmp, err := os.CreateTemp(f.spoolDir, ".seed-")
		if err != nil {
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
				return 0, e
			}
			if _, e := tmp.Write(b); e != nil {
				_ = tmp.Close()
				_ = os.Remove(seed)
				return 0, syscall.EIO
			}
			off += int64(len(b))
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(seed)
			return 0, syscall.EIO
		}
		_ = tmp.Close()
	}
	if !trunc {
		f.spoolGrowthMu.Lock()
	}
	if errno := f.checkSpoolGrowth(initial); errno != 0 {
		if !trunc {
			f.spoolGrowthMu.Unlock()
		}
		if seed != "" {
			_ = os.Remove(seed)
		}
		return 0, errno
	}
	f.mu.Lock()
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
		return 0, spoolErrno(err)
	}
	if seed != "" {
		_ = os.Remove(s.dataPath)
		if err = os.Rename(seed, s.dataPath); err != nil {
			f.mu.Unlock()
			if !trunc {
				f.spoolGrowthMu.Unlock()
			}
			return 0, syscall.EIO
		}
	}
	h := f.newWriteHandleLocked(s)
	f.mu.Unlock()
	if !trunc {
		f.spoolGrowthMu.Unlock()
	}
	if !trunc && size > 0 {
		old, errno := f.Open(ctx, ino)
		if errno != 0 {
			return 0, errno
		}
		for off := int64(0); off < size; {
			n := min(int64(blockSize), size-off)
			b, e := f.Read(ctx, ino, old, off, int(n))
			if e != 0 {
				return 0, e
			}
			if _, e = f.Write(h, off, b); e != 0 {
				return 0, e
			}
			off += n
		}
	}
	return h, 0
}

func (f *FS) newWriteHandleLocked(s *spoolEntry) uint64 {
	f.nextHandle++
	h := f.nextHandle
	f.writeHandles[h] = s.Ino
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
	f.spoolGrowthMu.Lock()
	defer f.spoolGrowthMu.Unlock()
	f.mu.Lock()
	oldSize := s.Size
	f.mu.Unlock()
	growth := max(int64(0), end-oldSize)
	if errno := f.checkSpoolGrowth(growth); errno != 0 {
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
	if err = f.saveSpool(s); err != nil {
		return n, syscall.EIO
	}
	return n, 0
}

// Truncate changes the size of a spooled file.
func (f *FS) Truncate(handle uint64, size int64) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	if size < 0 {
		return syscall.EINVAL
	}
	f.mu.Lock()
	ino := handle
	if hino, ok := f.writeHandles[handle]; ok {
		ino = hino
	}
	s := f.spools[ino]
	f.mu.Unlock()
	if s == nil {
		return syscall.EBADF
	}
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
	s.mu.Lock()
	if err := os.Truncate(s.dataPath, size); err != nil {
		s.mu.Unlock()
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
	if f.saveSpool(s) != nil {
		return syscall.EIO
	}
	return 0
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
	f.mu.Lock()
	s.Closed = true
	s.State = "queued"
	f.writeResults[ino] = syscall.EIO
	f.mu.Unlock()
	if f.saveSpool(s) != nil {
		return syscall.EIO
	}
	f.scheduleUpload(s)
	for {
		f.mu.Lock()
		alive := f.spools[ino] == s
		state := s.State
		result, done := f.writeResults[ino]
		f.mu.Unlock()
		if done && !alive {
			return result
		}
		if state == "quota" {
			return syscall.EDQUOT
		}
		if state == "pending" {
			return syscall.EIO
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	s := f.spools[ino]
	if s == nil {
		f.mu.Unlock()
		return 0
	}
	s.handles--
	last := s.handles == 0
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
			return syscall.EIO
		}
		if f.saveSpool(s) != nil {
			return syscall.EIO
		}
		f.scheduleUpload(s)
	}
	return 0
}

func (f *FS) uploadAfterQuiet(s *spoolEntry) {
	if f.o.SpoolQuiet > 0 {
		if f.o.Sleep(f.ctx, f.o.SpoolQuiet) != nil {
			return
		}
	}
	backoff := time.Second
	for f.ctx.Err() == nil {
		f.mu.Lock()
		if f.spools[s.Ino] != s || !s.Closed || s.RetryBlocked {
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
		blocked := s.RetryBlocked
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
	if f.ctx.Err() != nil {
		f.mu.Unlock()
		return
	}
	f.wg.Add(1)
	f.mu.Unlock()
	go func() { defer f.wg.Done(); f.uploadAfterQuiet(s) }()
}
func (f *FS) upload(s *spoolEntry) {
	select {
	case f.uploadSem <- struct{}{}:
	case <-f.ctx.Done():
		return
	}
	defer func() { <-f.uploadSem }()
	f.mu.Lock()
	if f.ctx.Err() != nil || f.spools[s.Ino] != s || s.busy {
		f.mu.Unlock()
		return
	}
	s.busy = true
	ctx, cancel := context.WithCancel(f.ctx)
	s.cancel = cancel
	f.mu.Unlock()
	defer func() { cancel(); f.mu.Lock(); s.busy = false; f.mu.Unlock() }()
	fail := func(state, reason string) {
		f.mu.Lock()
		changed := s.State != state || s.Reason != reason
		s.State = state
		s.Reason = reason
		f.mu.Unlock()
		_ = f.saveSpool(s)
		if changed && state == "pending" {
			f.noteEvent(fmt.Sprintf("%s remains in the write spool at %s: %s", s.Name, s.dataPath, reason))
		}
	}
	conflictRecovery := s.RecoveredOpen
	targetName := s.Name
	if conflictRecovery {
		targetName = conflictName(s.Name, f.now())
	}
	if s.UploadID == "" {
		upl, err := f.api.CreateUpload(ctx, UploadTarget{Folder: s.Folder, Parent: s.Parent, Name: targetName, OnConflict: func() string {
			if s.IfMatch != "" && !conflictRecovery {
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
			return s.IfMatch
		}()}, s.Size)
		if err != nil {
			fail(uploadFailureState(err), err.Error())
			return
		}
		if strings.HasPrefix(upl, "node:") {
			f.finishSpool(s, 0, strings.TrimPrefix(upl, "node:"))
			return
		}
		s.UploadID = upl
		if f.saveSpool(s) != nil {
			fail("pending", "could not save upload state")
			return
		}
	}
	off, err := f.api.UploadOffset(ctx, s.UploadID)
	if errors.Is(err, ErrGone) {
		s.UploadID = ""
		s.Sent = 0
		s.State = "queued"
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
	var completedNode string
	for off < s.Size {
		n := min(piece, s.Size-off)
		file, e := os.Open(s.dataPath)
		if e != nil {
			fail("pending", e.Error())
			return
		}
		next, pieceNode, e := f.api.UploadPiece(ctx, s.UploadID, off, io.NewSectionReader(file, off, n), n)
		_ = file.Close()
		if e != nil {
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
		off = next
		f.mu.Lock()
		s.Sent = off
		f.mu.Unlock()
		_ = f.saveSpool(s)
		if pieceNode != "" {
			completedNode = pieceNode
		}
	}
	match := (*string)(nil)
	if conflictRecovery {
		match = ptrString("")
	}
	committedNode, err := f.api.CommitUpload(ctx, s.UploadID, targetName, func() string {
		if conflictRecovery {
			return "rename"
		}
		return ""
	}(), match)
	if errors.Is(err, ErrPrecondition) || errors.Is(err, ErrConflict) {
		copyBase := conflictName(s.Name, f.now())
		copyName := copyBase
		for counter := 1; ; counter++ {
			if counter > 1 {
				copyName = numberedConflictName(copyBase, counter)
			}
			copyNode, e := f.api.CommitUpload(ctx, s.UploadID, copyName, "rename", ptrString(""))
			if e == nil {
				f.noteEvent(fmt.Sprintf("%s was saved as %s because the server copy changed", s.Name, copyName))
				f.finishSpool(s, syscall.EIO, copyNode)
				return
			}
			if errors.Is(e, ErrGone) {
				s.RetryBlocked = true
				fail("pending", "the upload disappeared before its conflict copy was committed")
				return
			}
			if !errors.Is(e, ErrConflict) {
				fail("pending", "conflict copy could not be saved: "+e.Error())
				return
			}
		}
	}
	if err != nil {
		fail(uploadFailureState(err), err.Error())
		return
	}
	if committedNode == "" {
		committedNode = completedNode
	}
	f.finishSpool(s, 0, committedNode)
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
	return candidate
}
func (f *FS) finishSpool(s *spoolEntry, result syscall.Errno, committedNode string) {
	f.mu.Lock()
	if f.spools[s.Ino] == s {
		delete(f.spools, s.Ino)
		f.spoolTotal -= s.Size
	}
	if result == 0 && committedNode != "" {
		if rec := f.recs[s.Ino]; rec != nil {
			if rec.node != "" && rec.node != committedNode {
				delete(f.inos, inoKey{space: rec.space, node: rec.node})
			}
			rec.node = committedNode
			rec.route = committedNode
			rec.etag = ""
			f.inos[inoKey{space: rec.space, node: committedNode}] = s.Ino
		}
	}
	f.writeResults[s.Ino] = result
	for _, d := range f.dirs {
		if d.route == s.ParentRoute {
			d.ok = false
		}
	}
	f.mu.Unlock()
	_ = os.Remove(s.dataPath)
	_ = os.Remove(s.recordPath)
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

type PendingWrite struct {
	Path          string
	Size, Sent    int64
	State, Reason string
}

func (f *FS) Pending() []PendingWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]PendingWrite, 0, len(f.spools))
	for _, s := range f.spools {
		path := f.pendingPathLocked(s)
		out = append(out, PendingWrite{Path: path, Size: s.Size, Sent: s.Sent, State: s.State, Reason: s.Reason})
	}
	return out
}

func (f *FS) pendingPathLocked(s *spoolEntry) string {
	parts := []string{s.Name}
	parent := s.ParentRoute
	for parent != "" && parent != s.Folder {
		var found *nodeRec
		for _, r := range f.recs {
			if r.node == parent {
				found = r
				break
			}
		}
		if found == nil {
			break
		}
		parts = append([]string{found.name}, parts...)
		parent = found.parent
	}
	if f.o.Folder == "" {
		if sp := f.spaces[s.Folder]; sp != nil && sp.name != "" {
			parts = append([]string{sp.name}, parts...)
		}
	}
	return strings.Join(parts, "/")
}

func (f *FS) WaitPending(ctx context.Context) {
	for {
		f.mu.Lock()
		pending := len(f.spools)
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

var _ = id.Valid
