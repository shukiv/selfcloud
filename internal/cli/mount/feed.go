// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"fmt"
	"time"
)

// feedRun is one space's changes feed goroutine.
type feedRun struct {
	cancel context.CancelFunc
}

// Run keeps the mount's changes feeds running while ctx is live, then stops them. The feeds use ctx as their parent:
// none is started before Run or after it returns, even when a listing creates a space.
func (f *FS) Run(ctx context.Context) {
	f.mu.Lock()
	f.runCtx = ctx
	for _, sp := range f.spaces {
		f.startFeedLocked(sp)
	}
	f.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-f.ctx.Done():
	}
	f.mu.Lock()
	for _, sp := range f.spaces {
		f.stopFeedLocked(sp)
	}
	f.runCtx = nil
	f.mu.Unlock()
}

// startFeedLocked starts a space's feed when it has none and Run's context is live. The shared space has no feed.
func (f *FS) startFeedLocked(sp *space) {
	if sp.shared || sp.folderID == "" || sp.feed != nil {
		return
	}
	if f.ctx.Err() != nil || f.runCtx == nil || f.runCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(f.runCtx)
	sp.feed = &feedRun{cancel: cancel}
	f.wg.Add(1)
	go f.runFeed(ctx, sp)
}

// stopFeedLocked stops a space's feed. Its listings are dropped by the caller.
func (f *FS) stopFeedLocked(sp *space) {
	if sp.feed != nil {
		sp.feed.cancel()
		sp.feed = nil
	}
}

// longPolling reports whether this feed may hold the wait.
func (f *FS) longPolling(sp *space) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sp.longPoll
}

// runFeed reads a space's feed until its context ends, restarting from a fresh cursor after a reset.
func (f *FS) runFeed(ctx context.Context, sp *space) {
	defer f.wg.Done()
	f.mu.Lock()
	if sp2 := f.spaces[sp.key]; sp2 != nil {
		sp2.feedNeedsRelist = true
	}
	f.mu.Unlock()
	for ctx.Err() == nil {
		cursor, err := f.api.ChangesStart(ctx, sp.folderID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			f.feedReset(sp, "the changes feed could not start")
			if f.o.Sleep(ctx, 5*time.Second) != nil {
				return
			}
			continue
		}
		f.mu.Lock()
		if sp2 := f.spaces[sp.key]; sp2 != nil && sp2.feedNeedsRelist {
			sp2.feedNeedsRelist = false
			f.dropSpaceListingsLocked(sp.key)
			sp2.gen++
		}
		f.mu.Unlock()
		hasMore := false
		for {
			wait := 0
			if !hasMore && f.longPolling(sp) {
				wait = f.o.FeedWait
			}
			start := f.now()
			feed, err := f.api.Changes(ctx, sp.folderID, cursor, wait)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				f.feedReset(sp, "the changes feed stopped")
				if f.o.Sleep(ctx, 5*time.Second) != nil {
					return
				}
				break
			}
			f.mu.Lock()
			sp.lastOK = f.now()
			f.mu.Unlock()
			if f.applyFeed(sp, feed) {
				f.feedReset(sp, "the server asked for a relist")
				if f.o.Sleep(ctx, 5*time.Second) != nil {
					return
				}
				break
			}
			cursor = feed.Cursor
			hasMore = feed.HasMore
			switch {
			case feed.RetryAfter > 0:
				// A refused long poll is a healthy answer: apply it, then wait as asked.
				if f.o.Sleep(ctx, feed.RetryAfter) != nil {
					return
				}
			case wait == 0 && !hasMore:
				if f.o.Sleep(ctx, time.Duration(f.o.FeedWait+5)*time.Second) != nil {
					return
				}
			case f.now().Sub(start) < 100*time.Millisecond:
				// A server that did not hold the wait at all must not make the loop spin.
				if f.o.Sleep(ctx, 100*time.Millisecond) != nil {
					return
				}
			}
		}
	}
}

// feedReset drops every listing of the space, notes it, and lets the feed start again from a fresh cursor.
func (f *FS) feedReset(sp *space, why string) {
	f.mu.Lock()
	f.dropSpaceListingsLocked(sp.key)
	if sp2 := f.spaces[sp.key]; sp2 != nil {
		sp2.gen++
		sp2.feedNeedsRelist = true
	}
	name := sp.name
	if name == "" {
		name = sp.folderID
	}
	f.noteEventLocked(fmt.Sprintf("the changes feed for %s restarted (%s)", name, why))
	f.mu.Unlock()
	f.flushNotes()
}

// applyFeed applies a page's changes. It reports true when the server asked for a relist, which restarts the feed.
func (f *FS) applyFeed(sp *space, feed Feed) bool {
	for _, ch := range feed.Changes {
		if ch.Relist {
			return true
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range feed.Changes {
		f.applyChangeLocked(sp, ch)
	}
	return false
}

// applyChangeLocked drops the listings a change touches, forgets a removed node, and updates a live one.
func (f *FS) applyChangeLocked(sp *space, ch Change) {
	key := inoKey{space: sp.key, node: ch.NodeID}
	ino, known := f.inos[key]
	var rec *nodeRec
	if known {
		rec = f.recs[ino]
	}
	if ch.Removed {
		if rec != nil {
			f.invalidateParentLocked(sp.key, rec.parent)
			delete(f.recs, ino)
		}
		delete(f.inos, key)
		return
	}
	if ch.Node == nil {
		return
	}
	n := ch.Node
	prevParent := ""
	if rec != nil {
		prevParent = rec.parent
	}
	f.invalidateParentLocked(sp.key, n.ParentID)
	if prevParent != "" {
		f.invalidateParentLocked(sp.key, prevParent)
	}
	if rec == nil {
		return
	}
	rec.parent, rec.etag = n.ParentID, n.ETag
	rec.dir, rec.file = n.Kind == "dir", n.Kind == "file"
	if rec.dir {
		rec.size, rec.mtime = 0, time.Time{}
	} else {
		rec.serverSize = n.Size
		if spool := f.spools[ino]; spool != nil {
			rec.size = spool.Size
		} else {
			rec.size = n.Size
		}
		rec.mtime = n.ModifiedAt
	}
}
