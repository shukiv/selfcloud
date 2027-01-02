// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/shukiv/selfcloud/internal/names"
)

// Mkdir creates a directory in parent.
func (f *FS) Mkdir(ctx context.Context, parent uint64, name string) (Attr, syscall.Errno) {
	if f.o.ReadOnly {
		return Attr{}, syscall.EROFS
	}
	if parent == inoRoot && f.o.Folder == "" {
		return Attr{}, syscall.EPERM
	}
	clean, _, err := names.Clean(name)
	if err != nil || clean != name {
		return Attr{}, syscall.EINVAL
	}
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	folder, parentID, route, errno := f.writeParent(mctx, parent)
	if errno != 0 {
		return Attr{}, beforeChange(ctx, errno)
	}
	if _, e := f.Lookup(mctx, parent, name); e == 0 {
		return Attr{}, syscall.EEXIST
	} else if e != syscall.ENOENT {
		return Attr{}, beforeChange(ctx, e)
	}
	n, err := f.api.CreateDirectory(mctx, folder, parentID, name)
	if err != nil {
		return Attr{}, writeErrno(err)
	}
	f.mu.Lock()
	ino := f.inoLocked(inoKey{space: folder, node: n.ID})
	r := &nodeRec{ino: ino, space: folder, node: n.ID, route: n.ID, name: name, serverName: name, dir: true, parent: route, etag: n.ETag}
	f.recs[ino] = r
	f.insertCachedLocked(folder, route, name, r.attr())
	f.mu.Unlock()
	return r.attr(), 0
}

// Unlink moves a file to the server's Trash.
func (f *FS) Unlink(ctx context.Context, parent uint64, name string) syscall.Errno {
	return f.remove(ctx, parent, name, false)
}

// Rmdir moves an empty directory to the server's Trash.
func (f *FS) Rmdir(ctx context.Context, parent uint64, name string) syscall.Errno {
	return f.remove(ctx, parent, name, true)
}

func (f *FS) remove(ctx context.Context, parent uint64, name string, wantDir bool) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	if parent == inoRoot && f.o.Folder == "" {
		return syscall.EPERM
	}
	clean, _, err := names.Clean(name)
	if err != nil || clean != name {
		return syscall.EINVAL
	}
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	a, errno := f.Lookup(mctx, parent, name)
	if errno != 0 {
		return beforeChange(ctx, errno)
	}
	f.mu.Lock()
	rec := f.recs[a.Ino]
	var copyRec nodeRec
	if rec != nil {
		copyRec = *rec
	}
	spool := f.spools[a.Ino]
	f.mu.Unlock()
	if rec == nil {
		return syscall.ENOENT
	}
	if wantDir && !copyRec.dir {
		return syscall.ENOTDIR
	}
	if !wantDir && copyRec.dir {
		return syscall.EISDIR
	}
	// Wait for a commit already sent and, as Rename does, for a last piece whose body is fully written: the server
	// completes it whatever we do, so deleting first would leave the file behind (a new file) or meet our own save
	// with a 412 (an existing one). If the bound runs out the spool is dropped anyway and discardSpool records an undo.
	gaveUp := false
	for {
		if errno := f.waitForSpoolCommit(mctx, spool); errno != 0 {
			return beforeChange(ctx, errno)
		}
		if spool != nil {
			giveUp, errno := f.settleLastPiece(mctx, a.Ino)
			if errno != 0 {
				return beforeChange(ctx, errno)
			}
			gaveUp = gaveUp || giveUp
		}
		// A commit may have completed while we waited, updating the record's node ID
		// and ETag. Use that fresh version for the trash request.
		f.mu.Lock()
		rec = f.recs[a.Ino]
		spool = f.spools[a.Ino]
		copyRec = nodeRec{}
		if rec != nil {
			copyRec = *rec
		}
		again := spool != nil && (spool.committing || (spool.answerPending && !gaveUp))
		f.mu.Unlock()
		if rec == nil {
			return syscall.ENOENT
		}
		if !again {
			break
		}
	}
	if spool != nil && copyRec.node == "" {
		f.discardSpool(mctx, a.Ino)
		f.removeCached(parent, name, a.Ino)
		f.forgetNode(a.Ino)
		return 0
	}
	if wantDir {
		children, e := f.api.Children(mctx, copyRec.node)
		if e != nil {
			return beforeChange(ctx, writeErrno(e))
		}
		if len(children) != 0 {
			return syscall.ENOTEMPTY
		}
		if f.hasPendingSpoolInFolder(copyRec.space, copyRec.route) {
			return syscall.ENOTEMPTY
		}
	}
	err = f.api.DeleteNode(mctx, copyRec.node, copyRec.etag)
	retried := false
	if errors.Is(err, ErrPrecondition) && gaveUp && spool != nil {
		// The wait for our own last piece's answer ran out and the server completed it meanwhile, so the ETag we hold
		// is the one it replaced. When the upload's own answer names this node, delete that version of it once; a
		// later change by someone else still answers 412 below.
		f.mu.Lock()
		uploadID := spool.UploadID
		f.mu.Unlock()
		if uploadID != "" {
			if st, e := f.api.CheckUpload(mctx, uploadID); e == nil && st.Completed && st.NodeID == copyRec.node && st.ETag != "" {
				err = f.api.DeleteNode(mctx, copyRec.node, st.ETag)
				retried = err == nil
			}
		}
	}
	if err != nil {
		if errors.Is(err, ErrPrecondition) {
			f.noteEvent("a file changed on the server; the delete was not applied")
		}
		return writeErrno(err)
	}
	if retried {
		// The node is deleted: an undo for this upload would find nothing and write a false note.
		f.discardSpoolNoUndo(mctx, a.Ino)
	} else {
		f.discardSpool(mctx, a.Ino)
	}
	f.removeCached(parent, name, a.Ino)
	f.forgetNode(a.Ino)
	return 0
}

func (f *FS) waitForSpoolCommit(ctx context.Context, spool *spoolEntry) syscall.Errno {
	if spool == nil {
		return 0
	}
	for {
		f.mu.Lock()
		if f.spools[spool.Ino] != spool || !spool.committing {
			f.mu.Unlock()
			return 0
		}
		f.mu.Unlock()
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return syscall.EIO
		case <-timer.C:
		}
	}
}

// discardSpool removes a replaced or trashed spool and releases every server upload session it owns.
func (f *FS) discardSpool(ctx context.Context, ino uint64) { f.dropSpoolOf(ctx, ino, true) }

// discardSpoolNoUndo is discardSpool for a spool whose upload no longer concerns the node it would make: the node was
// deleted already, or another file took over its identity. An undo there could trash a node that is not the user's
// deleted file.
func (f *FS) discardSpoolNoUndo(ctx context.Context, ino uint64) { f.dropSpoolOf(ctx, ino, false) }

func (f *FS) dropSpoolOf(ctx context.Context, ino uint64, withUndo bool) {
	f.mu.Lock()
	spool := f.spools[ino]
	var uploads []string
	undo := ""
	if spool != nil {
		if spool.answerPending && spool.UploadID != "" && !withUndo {
			// No undo and no delete of the upload: the server completes it on its own.
		} else if spool.answerPending && spool.UploadID != "" {
			// The server completes this upload whatever we do, and deleting the upload would only race that. Undo it
			// once it has completed (undo.go); the record is written before the spool record goes.
			undo = spool.UploadID
		} else if spool.UploadID != "" {
			uploads = append(uploads, spool.UploadID)
		}
		uploads = append(uploads, spool.DeleteUploads...)
	}
	f.mu.Unlock()
	if spool == nil {
		return
	}
	if undo != "" {
		if err := f.saveUndo(undo); err != nil {
			f.noteEvent("could not record that a deleted file may come back: " + err.Error())
		}
	}
	f.dropSpool(spool)
	if undo != "" {
		f.startUndo(undo, false)
	}
	for _, uploadID := range uploads {
		_ = f.api.DeleteUpload(ctx, uploadID)
	}
}

// hasPendingSpoolInFolder reports local files the server listing cannot see yet.
func (f *FS) hasPendingSpoolInFolder(folder, route string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, spool := range f.spools {
		if spool.Folder == folder && spool.ParentRoute == route {
			return true
		}
	}
	return false
}

// Rename moves a node, preserving its inode. Flags use the Linux RENAME_* values.
func (f *FS) Rename(ctx context.Context, oldParent uint64, oldName string, newParent uint64, newName string, flags uint32) syscall.Errno {
	if f.o.ReadOnly {
		return syscall.EROFS
	}
	if oldParent == inoRoot && f.o.Folder == "" || newParent == inoRoot && f.o.Folder == "" {
		return syscall.EPERM
	}
	if flags&2 != 0 || flags&^uint32(3) != 0 {
		return syscall.EINVAL
	}
	clean, _, err := names.Clean(newName)
	if err != nil || clean != newName {
		return syscall.EINVAL
	}
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	if oldParent == newParent && oldName == newName {
		return 0
	}
	oldFolder, oldParentID, oldRoute, errno := f.writeParent(mctx, oldParent)
	if errno != 0 {
		return beforeChange(ctx, errno)
	}
	newFolder, newParentID, newRoute, errno := f.writeParent(mctx, newParent)
	if errno != 0 {
		return beforeChange(ctx, errno)
	}
	sourceAttr, errno := f.Lookup(mctx, oldParent, oldName)
	if errno != 0 {
		return beforeChange(ctx, errno)
	}
	f.mu.Lock()
	src := f.recs[sourceAttr.Ino]
	var source nodeRec
	if src != nil {
		source = *src
	}
	spool := f.spools[sourceAttr.Ino]
	f.mu.Unlock()
	if src == nil {
		return syscall.ENOENT
	}
	if source.dir && oldFolder != newFolder && f.hasPendingSpoolInSubtree(sourceAttr.Ino, oldFolder) {
		return syscall.EXDEV
	}
	// Wait for an already-sent commit request, and, for any file with a spool, for a last piece whose body is fully
	// written (answerPending): the server completes it whatever we do, so cancelling would leave the old version.
sourceLoop:
	var heldSource *spoolEntry
	gaveUp := false
	for {
		if errno := f.waitForSpoolCommit(mctx, spool); errno != 0 {
			return beforeChange(ctx, errno)
		}
		if spool != nil {
			// Hold and restart both cancel the upload; one whose last piece is fully written is as good as finished
			// server-side, so wait for its answer first. That holds for a never-committed source too: the answer
			// commits it, and the re-read below then moves a committed node instead of restarting a created one.
			giveUp, errno := f.settleLastPiece(mctx, sourceAttr.Ino)
			if errno != 0 {
				return beforeChange(ctx, errno)
			}
			gaveUp = gaveUp || giveUp
		}
		f.mu.Lock()
		src = f.recs[sourceAttr.Ino]
		if src != nil {
			source = *src
		}
		spool = f.spools[sourceAttr.Ino]
		if src == nil {
			f.mu.Unlock()
			return syscall.ENOENT
		}
		if spool != nil && (spool.committing || (spool.answerPending && !gaveUp)) {
			f.mu.Unlock()
			continue
		}
		if source.node != "" && spool != nil {
			f.holdSpoolLocked(spool)
			heldSource = spool
		}
		f.mu.Unlock()
		break
	}
	if src == nil {
		return syscall.ENOENT
	}
	if heldSource != nil {
		defer f.resumeHeldSpool(heldSource)
		if err := f.saveSpool(heldSource); err != nil {
			f.resumeHeldSpool(heldSource)
			return syscall.EIO
		}
	}
	if source.dir && f.isDescendant(newParent, sourceAttr.Ino) {
		return syscall.EINVAL
	}
	var target Attr
	var targetRec nodeRec
	var targetSpool *spoolEntry
	targetErr := syscall.ENOENT
	if target, targetErr = f.Lookup(mctx, newParent, newName); targetErr == 0 {
		if flags&1 != 0 {
			return syscall.EEXIST
		}
		if target.Ino == sourceAttr.Ino {
			return 0
		}
	} else if targetErr != syscall.ENOENT {
		return beforeChange(ctx, targetErr)
	}
	if targetErr == 0 {
		f.mu.Lock()
		tr := f.recs[target.Ino]
		if tr != nil {
			targetRec = *tr
		}
		targetSpool = f.spools[target.Ino]
		f.mu.Unlock()
		if errno := f.waitForSpoolCommit(mctx, targetSpool); errno != 0 {
			return beforeChange(ctx, errno)
		}
		if targetSpool != nil {
			// A target whose last piece is on the wire is completed server-side by the time it answers, new or not;
			// settle first so the rest sees the committed node and its fresh ETag, not the local file. If the bound
			// runs out the spool is dropped anyway and discardSpool records an undo for it.
			if _, errno := f.settleLastPiece(mctx, target.Ino); errno != 0 {
				return beforeChange(ctx, errno)
			}
			if f.afterTargetSettle != nil { // for tests: runs once the target has settled
				f.afterTargetSettle()
			}
		}
		if targetSpool != nil {
			f.mu.Lock()
			tr = f.recs[target.Ino]
			targetSpool = f.spools[target.Ino]
			targetRec = nodeRec{}
			if tr != nil {
				targetRec = *tr
			}
			f.mu.Unlock()
			if tr == nil {
				return syscall.ENOENT
			}
		}
		if source.dir != targetRec.dir {
			if source.dir {
				return syscall.ENOTDIR
			}
			return syscall.EISDIR
		}
		if source.dir && targetRec.dir {
			kids, e := f.api.Children(mctx, targetRec.node)
			if e != nil {
				return beforeChange(ctx, writeErrno(e))
			}
			if len(kids) != 0 {
				return syscall.ENOTEMPTY
			}
			if f.hasPendingSpoolInFolder(targetRec.space, targetRec.route) {
				return syscall.ENOTEMPTY
			}
			if targetRec.node != "" {
				if e := f.api.DeleteNode(mctx, targetRec.node, targetRec.etag); e != nil {
					return writeErrno(e)
				}
			}
			f.removeCached(newParent, newName, target.Ino)
			f.discardSpool(mctx, target.Ino)
			f.forgetNode(target.Ino)
			targetErr = syscall.ENOENT
		} else if spool != nil && source.node == "" {
			// Retarget the pending commit to replace the existing node, keeping its identity.
			f.mu.Lock()
			if f.staleSourceLocked(sourceAttr.Ino, spool, gaveUp) {
				f.mu.Unlock()
				goto sourceLoop
			}
			if targetRec.node != "" {
				spool.NodeID, spool.IfMatch = targetRec.node, targetRec.etag
			}
			uploadParent := f.uploadParentLocked(newFolder, newParentID)
			// A started upload was created under the old name; only a new one carries the new name. Once the last piece
			// is on the wire the server may have completed it already: a same-folder rename then only records the
			// target, and the upload moves the node when the reply comes.
			restart := spool.Folder != newFolder || spool.Parent != uploadParent || (!spool.lastSent && spool.UploadID != "")
			if restart {
				f.restartSpoolLocked(spool, newFolder, uploadParent, newRoute, newName, targetRec.node, targetRec.etag)
			} else {
				spool.Folder, spool.Parent, spool.ParentRoute, spool.Name = newFolder, newParentID, newRoute, newName
				spool.TargetName = newName
			}
			spool.Unchanged = false
			spool.ReplaceTarget = targetRec.node != ""
			sourceRec := f.recs[sourceAttr.Ino]
			if sourceRec != nil {
				if targetRec.node != "" {
					sourceRec.node, sourceRec.route = targetRec.node, targetRec.node
					sourceRec.etag, sourceRec.serverSize = targetRec.etag, targetRec.serverSize
				}
				sourceRec.name, sourceRec.parent = newName, newRoute
				delete(f.inos, f.newKeyLocked(oldFolder, source.parent, source.name))
			}
			f.mu.Unlock()
			if f.beforeRenameSave != nil { // for tests
				f.beforeRenameSave()
			}
			if e := f.saveSpool(spool); e != nil {
				return syscall.EIO
			}
			f.removeCached(newParent, newName, target.Ino)
			// With a target node the source took it over, so an undo of the target's upload could trash the node the
			// rename writes into. A new target has no node: its upload still makes one on the server, and the undo
			// (which deletes that node's ID at its commit's ETag only) removes it again.
			if targetRec.node != "" {
				f.discardSpoolNoUndo(mctx, target.Ino)
			} else {
				f.discardSpool(mctx, target.Ino)
			}
			f.forgetNode(target.Ino)
			f.mu.Lock()
			if sourceRec := f.recs[sourceAttr.Ino]; sourceRec != nil {
				key := inoKey{space: newFolder, node: sourceRec.node}
				if sourceRec.node == "" {
					key = f.newKeyLocked(newFolder, sourceRec.parent, sourceRec.name)
				}
				f.inos[key] = sourceAttr.Ino
			}
			f.mu.Unlock()
			f.removeCached(oldParent, oldName, sourceAttr.Ino)
			f.moveCached(oldFolder, oldRoute, oldName, newFolder, newRoute, newName, sourceAttr.Ino)
			if restart {
				f.scheduleUpload(spool)
			}
			return 0
		}
	}
	if spool != nil && source.node == "" {
		f.mu.Lock()
		if f.staleSourceLocked(sourceAttr.Ino, spool, gaveUp) {
			f.mu.Unlock()
			goto sourceLoop
		}
		uploadParent := f.uploadParentLocked(newFolder, newParentID)
		restart := spool.Folder != newFolder || spool.Parent != uploadParent || (!spool.lastSent && spool.UploadID != "")
		if restart {
			f.restartSpoolLocked(spool, newFolder, uploadParent, newRoute, newName, spool.NodeID, spool.IfMatch)
		} else {
			spool.Folder, spool.Parent, spool.ParentRoute, spool.Name, spool.TargetName = newFolder, newParentID, newRoute, newName, newName
		}
		spool.Unchanged = false
		if r := f.recs[sourceAttr.Ino]; r != nil {
			r.name, r.parent = newName, newRoute
		}
		f.mu.Unlock()
		if f.beforeRenameSave != nil { // for tests
			f.beforeRenameSave()
		}
		if err := f.saveSpool(spool); err != nil {
			return syscall.EIO
		}
		f.removeCached(oldParent, oldName, sourceAttr.Ino)
		f.moveCached(oldFolder, oldRoute, oldName, newFolder, newRoute, newName, sourceAttr.Ino)
		if targetErr == 0 {
			f.removeCached(newParent, newName, target.Ino)
			f.discardSpool(mctx, target.Ino)
			f.forgetNode(target.Ino)
		}
		if restart {
			f.scheduleUpload(spool)
		}
		return 0
	}
	if source.node == "" {
		return syscall.EIO
	}
	localOnlyTarget := targetErr == 0 && targetRec.node == ""
	var heldTarget *spoolEntry
	if localOnlyTarget && targetSpool != nil {
		// Pause the never-committed target while the move claims its name. Keep
		// its local bytes until the move succeeds so a failed rename can resume it.
		f.mu.Lock()
		if f.spools[target.Ino] == targetSpool {
			f.holdSpoolLocked(targetSpool)
			heldTarget = targetSpool
		}
		f.mu.Unlock()
		if heldTarget != nil {
			if err := f.saveSpool(heldTarget); err != nil {
				f.resumeHeldSpool(heldTarget)
				return syscall.EIO
			}
		}
	}
	policy := "fail"
	if targetErr == 0 && targetRec.node != "" {
		policy = "replace"
		// The move route's If-Match protects the source. Confirm the destination
		// version independently before asking the server to replace it.
		listParent := newRoute
		if newParent == inoRoot {
			listParent = newParentID // the --folder root route is the folder id; the server lists it by its root node
		}
		current, e := f.api.Children(mctx, listParent)
		if e != nil {
			return beforeChange(ctx, writeErrno(e))
		}
		matched := false
		for _, node := range current {
			if node.ID == targetRec.node && node.ETag == targetRec.etag {
				matched = true
				break
			}
		}
		if !matched {
			return syscall.EIO
		}
	}
	// The held edit's base version, before the move bumps the node's version.
	editBase := ""
	if heldSource != nil {
		f.mu.Lock()
		editBase = heldSource.IfMatch
		f.mu.Unlock()
	}
	mt := MoveTarget{Folder: newFolder, Parent: newParentID, Name: newName, OnConflict: policy}
	n, err := f.api.MoveNode(mctx, source.node, source.etag, mt)
	if errors.Is(err, ErrPrecondition) && gaveUp && heldSource != nil {
		// We gave up waiting for a last piece's answer, and the server completed it meanwhile, so the node has a
		// version we have not heard of. Moving the node changes no bytes; the held edit keeps its own base
		// (editBase), so a real change by someone else still ends in a conflict copy, and our own is adopted by size
		// and SHA-256 when the upload resumes.
		listParent := oldRoute
		if oldParent == inoRoot {
			listParent = oldParentID
		}
		if current, e := f.api.Children(mctx, listParent); e == nil {
			for _, node := range current {
				if node.ID == source.node && node.ETag != source.etag {
					source.etag, source.serverSize = node.ETag, node.Size
					n, err = f.api.MoveNode(mctx, source.node, source.etag, mt)
					break
				}
			}
		}
	}
	if err != nil {
		if heldTarget != nil {
			f.resumeHeldSpool(heldTarget)
		}
		return writeErrno(err)
	}
	if heldTarget != nil {
		f.discardSpool(mctx, heldTarget.Ino)
	}
	var sourceUploadParent string
	if heldSource != nil {
		sourceUploadParent = f.uploadParentID(newFolder, newParentID)
	}
	f.mu.Lock()
	if r := f.recs[sourceAttr.Ino]; r != nil {
		r.node, r.route, r.name, r.serverName, r.parent = n.ID, n.ID, newName, newName, newRoute
		r.etag, r.serverSize = n.ETag, n.Size
	}
	if heldSource != nil && f.spools[sourceAttr.Ino] == heldSource {
		// Only re-base on the move's version when nothing else changed the node since the edit began; otherwise
		// keep the old base so the upload meets the version change and makes a conflict copy.
		base := n.ETag
		if editBase != "" && source.etag != editBase {
			base = editBase
		}
		f.restartSpoolLocked(heldSource, newFolder, sourceUploadParent, newRoute, newName, n.ID, base)
		heldSource.ReplaceTarget = true
		heldSource.Unchanged = false
		heldSource.held = false
	}
	if oldFolder != newFolder {
		f.moveSubtreeSpaceLocked(sourceAttr.Ino, oldFolder, newFolder)
	}
	f.mu.Unlock()
	f.removeCached(oldParent, oldName, sourceAttr.Ino)
	if targetErr == 0 {
		f.removeCached(newParent, newName, target.Ino)
		if heldTarget == nil {
			f.discardSpool(mctx, target.Ino)
		}
		f.forgetNode(target.Ino)
	}
	f.moveCached(oldFolder, oldRoute, oldName, newFolder, newRoute, newName, sourceAttr.Ino)
	if heldSource != nil {
		if err := f.saveSpool(heldSource); err != nil {
			return syscall.EIO
		}
		f.scheduleUpload(heldSource)
	}
	return 0
}

// staleSourceLocked reports that a source Rename read earlier has moved on. A never-committed source is not held, so
// its upload keeps running while Rename waits for anything else (the target's answer, a lookup that goes to the server):
// it can finish, commit the file and drop its spool, and the spool and record Rename holds are then dead. Rename must
// check again before it changes them, and start over from the source loop when this reports true. The caller holds f.mu.
func (f *FS) staleSourceLocked(ino uint64, spool *spoolEntry, gaveUp bool) bool {
	cur := f.recs[ino]
	return f.spools[ino] != spool || cur == nil || cur.node != "" || spool.committing || (spool.answerPending && !gaveUp)
}

// holdSpoolLocked invalidates any active upload and blocks a new one until the namespace move resolves. Callers first
// settle a last piece whose answer is pending (settleLastPiece).
func (f *FS) holdSpoolLocked(spool *spoolEntry) {
	spool.held = true
	spool.generation++
	if spool.cancel != nil {
		spool.cancel()
	}
	if spool.UploadID != "" {
		spool.DeleteUploads = append(spool.DeleteUploads, spool.UploadID)
		spool.forgetUploadLocked()
	}
}

// resumeHeldSpool restarts a held target after its rename failed.
func (f *FS) resumeHeldSpool(spool *spoolEntry) {
	f.mu.Lock()
	resume := f.spools[spool.Ino] == spool && spool.held
	if resume {
		spool.held = false
	}
	f.mu.Unlock()
	if resume {
		f.scheduleUpload(spool)
	}
}

// hasPendingSpoolInSubtree follows the same cached parent chain as a cross-space rekey.
func (f *FS) hasPendingSpoolInSubtree(rootIno uint64, folder string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	root := f.recs[rootIno]
	if root == nil {
		return false
	}
	parents := map[string]struct{}{root.node: {}}
	changed := map[uint64]bool{rootIno: true}
	for progress := true; progress; {
		progress = false
		for ino, rec := range f.recs {
			if changed[ino] || rec.space != folder {
				continue
			}
			if _, ok := parents[rec.parent]; !ok {
				continue
			}
			changed[ino] = true
			parents[rec.node] = struct{}{}
			progress = true
		}
	}
	for _, spool := range f.spools {
		if spool.Folder != folder {
			continue
		}
		if _, ok := parents[spool.ParentRoute]; ok {
			return true
		}
	}
	return false
}

// uploadParentID uses an empty parent for a folder's root, matching the upload API's folder-root form.
func (f *FS) uploadParentID(folder, parentID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sp := f.spaces[folder]; sp != nil && parentID != "" && parentID == sp.rootNode {
		return ""
	}
	return parentID
}

// restartSpoolLocked invalidates any upload bound to the prior server parent.
func (f *FS) restartSpoolLocked(spool *spoolEntry, folder, parent, parentRoute, name, nodeID, ifMatch string) {
	spool.generation++
	if spool.cancel != nil {
		spool.cancel()
	}
	if spool.UploadID != "" {
		spool.DeleteUploads = append(spool.DeleteUploads, spool.UploadID)
		spool.forgetUploadLocked()
	}
	spool.Folder, spool.Parent, spool.ParentRoute = folder, parent, parentRoute
	spool.Name, spool.TargetName = name, name
	spool.NodeID, spool.IfMatch = nodeID, ifMatch
	spool.ReplaceTarget = false
	spool.Unchanged = false
	spool.Sent = 0
	spool.State, spool.Reason = "queued", ""
	spool.RetryBlocked = false
}

func (f *FS) writeParent(ctx context.Context, parent uint64) (folder, parentID, route string, errno syscall.Errno) {
	if parent == inoRoot && f.o.Folder != "" {
		f.mu.Lock()
		sp := f.spaces[f.o.Folder]
		rootNode := ""
		if sp != nil {
			rootNode = sp.rootNode
		}
		f.mu.Unlock()
		if rootNode == "" {
			folders, err := f.api.Folders(ctx)
			if err != nil {
				return "", "", "", writeErrno(err)
			}
			for _, item := range folders {
				if item.ID == f.o.Folder {
					rootNode = item.RootNodeID
					break
				}
			}
			if rootNode == "" {
				return "", "", "", syscall.EIO
			}
			f.mu.Lock()
			sp = f.spaces[f.o.Folder]
			if sp == nil {
				sp = &space{key: f.o.Folder, folderID: f.o.Folder}
				f.spaces[f.o.Folder] = sp
			}
			sp.rootNode = rootNode
			f.mu.Unlock()
		}
		return f.o.Folder, rootNode, f.o.Folder, 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if parent == inoRoot {
		if f.o.Folder == "" {
			return "", "", "", syscall.EPERM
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
	parentID = r.node
	if parentID == "" {
		parentID = sp.rootNode
		if parentID == "" {
			return "", "", "", syscall.EIO
		}
	}
	return sp.folderID, parentID, r.route, 0
}

func (f *FS) isDescendant(parent uint64, ancestor uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.recs[ancestor]
	if a == nil {
		return false
	}
	for r := f.recs[parent]; r != nil; {
		if r.ino == ancestor || r.node == a.node {
			return true
		}
		if r.parent == "" {
			return false
		}
		var next *nodeRec
		for _, candidate := range f.recs {
			if candidate.node == r.parent && candidate.space == r.space {
				next = candidate
				break
			}
		}
		r = next
	}
	return false
}

func (f *FS) insertCachedLocked(space, parent, name string, attr Attr) {
	for key := range f.dirByParent[parent] {
		if key.space == space {
			d := f.dirs[key]
			if d != nil && d.ok {
				d.byName[name] = attr.Ino
				d.entries = append(d.entries, Entry{Name: name, Attr: attr})
			}
		}
	}
}

func (f *FS) removeCached(parent uint64, name string, ino uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var space, route string
	if parent == inoRoot {
		space = f.o.Folder
		if sp := f.spaces[space]; sp != nil {
			route = f.rootRouteLocked(space, sp.rootNode)
		}
	} else if p := f.recs[parent]; p != nil {
		space, route = p.space, p.route
	}
	for key := range f.dirByParent[route] {
		if key.space == space {
			if d := f.dirs[key]; d != nil {
				if d.byName[name] == ino {
					delete(d.byName, name)
				}
				for i, e := range d.entries {
					if e.Name == name && e.Attr.Ino == ino {
						d.entries = append(d.entries[:i], d.entries[i+1:]...)
						break
					}
				}
			}
		}
	}
}

func (f *FS) forgetNode(ino uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.recs[ino]
	if r != nil && r.node != "" {
		delete(f.inos, inoKey{space: r.space, node: r.node})
	}
	delete(f.recs, ino)
	if s := f.spools[ino]; s != nil {
		delete(f.spools, ino)
		f.spoolTotal -= s.Size
	}
}

func (f *FS) moveCached(oldSpace, oldParent, oldName, newSpace, newParent, name string, ino uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.recs[ino]
	if r == nil {
		return
	}
	if r.node == "" {
		delete(f.inos, f.newKeyLocked(oldSpace, oldParent, oldName))
		f.inos[f.newKeyLocked(newSpace, newParent, name)] = ino
	} else if r.space == oldSpace && oldSpace != newSpace {
		oldKey := r.node
		newKey := r.node
		delete(f.inos, inoKey{space: oldSpace, node: oldKey})
		f.inos[inoKey{space: newSpace, node: newKey}] = ino
	}
	r.space, r.parent, r.name, r.serverName = newSpace, newParent, name, name
	for key := range f.dirByParent[newParent] {
		if key.space == newSpace {
			if d := f.dirs[key]; d != nil && d.ok {
				d.byName[name] = ino
				d.entries = append(d.entries, Entry{Name: name, Attr: r.attr()})
			}
		}
	}
}

// moveSubtreeSpaceLocked rekeys every cached inode below a folder while keeping its inode number.
func (f *FS) moveSubtreeSpaceLocked(rootIno uint64, oldSpace, newSpace string) {
	root := f.recs[rootIno]
	if root == nil {
		return
	}
	parents := map[string]bool{root.node: true}
	changed := map[uint64]bool{rootIno: true}
	for progress := true; progress; {
		progress = false
		for ino, rec := range f.recs {
			if changed[ino] || rec.space != oldSpace || !parents[rec.parent] {
				continue
			}
			changed[ino], parents[rec.node], progress = true, true, true
		}
	}
	for ino := range changed {
		rec := f.recs[ino]
		if rec == nil {
			continue
		}
		delete(f.inos, inoKey{space: oldSpace, node: rec.node})
		rec.space = newSpace
		f.inos[inoKey{space: newSpace, node: rec.node}] = ino
	}
	for key := range f.dirs {
		if key.space == oldSpace && parents[key.parent] {
			delete(f.dirs, key)
			if keys := f.dirByParent[key.parent]; keys != nil {
				delete(keys, key)
			}
		}
	}
}

func (f *FS) dropSpool(s *spoolEntry) {
	f.mu.Lock()
	f.dropSpoolLocked(s)
	f.mu.Unlock()
	f.dropSpoolFiles(s)
}

// dropSpoolLocked takes the spool out of the maps; the caller holds f.mu and then calls dropSpoolFiles.
func (f *FS) dropSpoolLocked(s *spoolEntry) {
	delete(f.spools, s.Ino)
	f.spoolTotal -= s.Size
	delete(f.writeResults, s.Ino)
}

func (f *FS) dropSpoolFiles(s *spoolEntry) {
	if s.cancel != nil {
		s.cancel()
	}
	_ = os.Remove(s.dataPath)
	_ = os.Remove(s.recordPath)
}

// beforeChange is the errno of a step that failed before the operation asked the server to change anything: EINTR when
// ctx, the request's own context, has ended, because a retry is then safe. Never pass it the errno of the call that
// makes the change: the server may have made it before ctx ended, and a retried mkdir would say EEXIST for a folder it
// made itself. A step that only ran out of our own time limit leaves ctx alive and stays as it is.
func beforeChange(ctx context.Context, e syscall.Errno) syscall.Errno {
	if e != 0 && ctx.Err() != nil {
		return syscall.EINTR
	}
	return e
}

func writeErrno(err error) syscall.Errno {
	if errors.Is(err, ErrForbidden) {
		return syscall.EACCES
	}
	if errors.Is(err, ErrNameTaken) || errors.Is(err, ErrConflict) {
		return syscall.EEXIST
	}
	if errors.Is(err, ErrPrecondition) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return syscall.EIO
	}
	return errnoFrom(err)
}
