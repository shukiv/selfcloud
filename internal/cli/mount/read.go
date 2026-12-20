// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// blockSize is the size of one cached block. A read serves only the bytes it was asked for.
const blockSize = 4 << 20

// fetch is one block being read from the server. Readers wait on it; the fetch itself runs on the mount's context.
type fetch struct {
	done chan struct{}
	data []byte
	err  error
}

// Handle is a file pinned at Open: the version its bytes come from and the size it had then. Every byte of a Read
// comes from ETag, and Size bounds the reads even when the file has since changed.
type Handle struct {
	ETag  string
	Size  int64
	Spool string
}

// Open pins the version and size a file is read at. A file with no content version cannot be read through the mount.
func (f *FS) Open(ctx context.Context, ino uint64) (Handle, syscall.Errno) {
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	if mctx.Err() != nil {
		return Handle{}, syscall.EIO
	}
	f.mu.Lock()
	rec := f.recs[ino]
	var dir bool
	var name, node string
	h := Handle{}
	if rec != nil {
		dir, name, node = rec.dir, rec.name, rec.node
		h = Handle{ETag: rec.etag, Size: rec.size}
		if s := f.spools[ino]; s != nil {
			h = Handle{Size: s.Size, Spool: s.dataPath}
		}
	}
	if rec != nil && !dir && h.Spool == "" && !validETag(h.ETag) {
		f.noteLocked("noversion", node, fmt.Sprintf("%s has no content version; it cannot be read through the mount", name))
	}
	f.mu.Unlock()
	f.flushNotes()
	if rec == nil {
		return Handle{}, syscall.ENOENT
	}
	if dir {
		return Handle{}, syscall.EISDIR
	}
	if h.Spool == "" && !validETag(h.ETag) {
		return Handle{}, syscall.EIO
	}
	return h, 0
}

// Read serves bytes of the pinned version and size. A block may span, so a read across the block boundary is served
// from both blocks. Blocks of h.ETag already cached are served even when the file has changed; a missing block the
// server can no longer give at h.ETag is EIO, and the parent listing is dropped so the next Readdir shows the new one.
func (f *FS) Read(ctx context.Context, ino uint64, h Handle, off int64, size int) ([]byte, syscall.Errno) {
	rctx, cancel := context.WithTimeout(ctx, f.o.ReadTimeout)
	defer cancel()
	f.mu.Lock()
	rec := f.recs[ino]
	var dir bool
	var node, space, parent string
	var spoolPath string
	var spoolSize int64
	var committed committedSpool
	var committedFound bool
	if rec != nil {
		dir, node, space, parent = rec.dir, rec.node, rec.space, rec.parent
		if s := f.spools[ino]; s != nil {
			spoolPath = s.dataPath
			spoolSize = s.Size
		} else if h.Spool != "" {
			committed, committedFound = f.committed[h.Spool]
		}
	}
	f.mu.Unlock()
	if rec == nil {
		return nil, syscall.ENOENT
	}
	if dir {
		return nil, syscall.EISDIR
	}
	if spoolPath != "" {
		h.Spool = spoolPath
		h.Size = spoolSize
	} else if h.Spool != "" {
		if !committedFound {
			return nil, syscall.EIO
		}
		h.Spool = ""
		h.ETag, h.Size = committed.ETag, committed.Size
	}
	if off < 0 {
		return nil, syscall.EIO
	}
	if size <= 0 || off >= h.Size {
		return []byte{}, 0
	}
	if h.Spool != "" {
		end := min(int64(size), h.Size-off)
		buf := make([]byte, end)
		file, err := os.Open(h.Spool)
		if err != nil {
			return nil, syscall.EIO
		}
		defer file.Close()
		n, err := file.ReadAt(buf, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, syscall.EIO
		}
		return buf[:n], 0
	}
	if !validETag(h.ETag) {
		return nil, syscall.EIO
	}
	end := h.Size
	if int64(size) < h.Size-off {
		end = off + int64(size)
	}
	out := make([]byte, 0, end-off)
	for pos := off; pos < end; {
		block := pos / blockSize
		start := block * blockSize
		endOfBlock := start + blockSize
		if endOfBlock > h.Size {
			endOfBlock = h.Size
		}
		inBlock := int(pos - start)
		n := endOfBlock - pos
		if n > end-pos {
			n = end - pos
		}
		data, err := f.readBlock(rctx, node, h.ETag, block, inBlock, int(n), int(endOfBlock-start), h.Size)
		if err != nil {
			if errors.Is(err, ErrChanged) {
				f.invalidateParent(space, parent)
			}
			return nil, syscall.EIO
		}
		out = append(out, data...)
		pos += n
	}
	if last := (end - 1) / blockSize; (last+1)*blockSize < h.Size {
		f.prefetch(node, h.ETag, last+1, h.Size)
	}
	return out, 0
}

// readBlock serves bytes of one block from the cache, or fetches the block and slices it. blockLen is how many bytes
// the block holds, and size is the whole file's size, which the server's Content-Range must name.
func (f *FS) readBlock(ctx context.Context, node, etag string, block int64, off, n, blockLen int, size int64) ([]byte, error) {
	key := keyFor(node, etag, block)
	if data, ok, err := f.cache.read(key, off, n); err != nil {
		return nil, err
	} else if ok {
		return data, nil
	}
	data, err := f.fetchBlock(ctx, key, node, etag, block*blockSize, int64(blockLen), size)
	if err != nil {
		return nil, err
	}
	if off+n > len(data) {
		return nil, errors.New("the server sent a short block")
	}
	return data[off : off+n], nil
}

// fetchBlock returns the whole block, starting one fetch when none is running.
func (f *FS) fetchBlock(ctx context.Context, key blockKey, node, etag string, start, n, size int64) ([]byte, error) {
	f.mu.Lock()
	call := f.ensureFetchLocked(key, node, etag, start, n, size)
	f.mu.Unlock()
	select {
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return call.data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// prefetch starts a background fetch of a block the reader did not need yet.
func (f *FS) prefetch(node, etag string, block int64, fileSize int64) {
	start := block * blockSize
	n := fileSize - start
	if n > blockSize {
		n = blockSize
	}
	if n <= 0 {
		return
	}
	key := keyFor(node, etag, block)
	if f.cache.has(key) {
		return
	}
	f.mu.Lock()
	f.ensureFetchLocked(key, node, etag, start, n, fileSize)
	f.mu.Unlock()
}

// ensureFetchLocked starts a fetch of the block when none is running, and returns the one to wait on. The caller holds
// f.mu. Once the mount's context is done it starts nothing: the caller gets a finished fetch with the context's error.
func (f *FS) ensureFetchLocked(key blockKey, node, etag string, start, n, size int64) *fetch {
	if call, ok := f.fetches[key]; ok {
		return call
	}
	call := &fetch{done: make(chan struct{})}
	if f.ctx.Err() != nil {
		call.err = f.ctx.Err()
		close(call.done)
		return call
	}
	f.fetches[key] = call
	f.wg.Add(1)
	go f.runFetch(call, key, node, etag, start, n, size)
	return call
}

// runFetch reads one block on the mount's own context, so a reader that gives up does not stop it. A failed fetch is
// forgotten before its readers are woken, so the next read tries again. A block the cache keeps is handed to its
// readers first and written to the cache after; the finished fetch stays in f.fetches until the write ends, so a reader
// in between gets the same bytes and no second server read starts. The wait group is done only after the write. At
// most cap(f.cacheWrites), 4, cache writes are pending at once; a fetch that finds them all taken serves its readers
// and does not cache the block, and no fetch ever waits for a slot.
func (f *FS) runFetch(call *fetch, key blockKey, node, etag string, start, n, size int64) {
	defer f.wg.Done()
	forget := func() {
		f.mu.Lock()
		delete(f.fetches, key)
		f.mu.Unlock()
	}
	// The fetch before this one may have written the block and left f.fetches after this reader missed the cache.
	if data, ok, err := f.cache.read(key, 0, int(n)); err == nil && ok {
		call.data = data
		forget()
		close(call.done)
		return
	}
	call.data, call.err = f.readRange(node, etag, start, n, size)
	if call.err != nil || f.cache.disabled || f.cache.max <= 0 {
		// Nothing goes to the cache: forget the fetch first, so the next read reads from the server again.
		forget()
		close(call.done)
		return
	}
	select {
	case f.cacheWrites <- struct{}{}:
	default:
		// Every cache-write slot is taken: skip this block rather than pile another 4 MiB up behind a slow disk.
		forget()
		close(call.done)
		return
	}
	// Publish before the cache write: its fsync can be slow on a slow disk, and a reader must not wait for it.
	close(call.done)
	f.cache.add(key, call.data)
	<-f.cacheWrites
	forget()
}

// readRange reads one block from the server, holding a slot of f.sem only while the server read runs, so a slow cache
// write does not hold up other server reads.
func (f *FS) readRange(node, etag string, start, n, size int64) ([]byte, error) {
	select {
	case f.sem <- struct{}{}:
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
	defer func() { <-f.sem }()
	data, err := f.api.ReadRange(f.ctx, node, etag, start, n, size)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != n {
		return nil, errors.New("the server sent another amount than the one asked for")
	}
	return data, nil
}

// invalidateParent forgets the listing the node's parent was read by, so the next access reads the new listing.
func (f *FS) invalidateParent(space, parent string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidateParentLocked(space, parent)
}

func (f *FS) invalidateParentLocked(space, parent string) {
	sp := f.spaces[space]
	matched := false
	for key := range f.dirByParent[parent] {
		if key.space == space {
			delete(f.dirs, key)
			matched = true
		}
	}
	if matched {
		if sp != nil {
			sp.gen++
		}
		return
	}
	// A parent that was never listed cannot make a listing stale, so an unknown
	// parent drops nothing. Only when the space's root is still unknown can a
	// change belong to an unlisted top level; then every listing of the space
	// goes.
	if sp != nil && !sp.shared && sp.rootNode == "" {
		f.dropSpaceListingsLocked(space)
		sp.gen++
	}
}

// validETag accepts a strong entity tag of printable ASCII, the form the server gives a file's version.
func validETag(t string) bool {
	if len(t) < 2 || len(t) > 128 || t[0] != '"' || t[len(t)-1] != '"' {
		return false
	}
	for i := 1; i < len(t)-1; i++ {
		if t[i] <= ' ' || t[i] > '~' || t[i] == '"' {
			return false
		}
	}
	return true
}
