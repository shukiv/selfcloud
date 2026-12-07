// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"fmt"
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

// Open pins the version a file is read at. A file with no content version cannot be read through the mount.
func (f *FS) Open(ctx context.Context, ino uint64) (string, syscall.Errno) {
	mctx, cancel := context.WithTimeout(ctx, f.o.MetaTimeout)
	defer cancel()
	if mctx.Err() != nil {
		return "", syscall.EIO
	}
	f.mu.Lock()
	rec := f.recs[ino]
	var dir bool
	var etag, name, node string
	if rec != nil {
		dir, etag, name, node = rec.dir, rec.etag, rec.name, rec.node
	}
	f.mu.Unlock()
	if rec == nil {
		return "", syscall.ENOENT
	}
	if dir {
		return "", syscall.EISDIR
	}
	if !validETag(etag) {
		f.mu.Lock()
		f.noteLocked(node, fmt.Sprintf("%s has no content version; it cannot be read through the mount", name))
		f.mu.Unlock()
		return "", syscall.EIO
	}
	return etag, 0
}

// Read serves bytes of the pinned version etag. A block may span, so a read across the block boundary is served from
// both blocks. A changed version is EIO, and the parent listing is dropped so the next Readdir shows the new one.
func (f *FS) Read(ctx context.Context, ino uint64, etag string, off int64, size int) ([]byte, syscall.Errno) {
	rctx, cancel := context.WithTimeout(ctx, f.o.ReadTimeout)
	defer cancel()
	f.mu.Lock()
	rec := f.recs[ino]
	var dir bool
	var node, space, parent string
	var fileSize int64
	if rec != nil {
		dir, node, space, parent, fileSize = rec.dir, rec.node, rec.space, rec.parent, rec.size
	}
	f.mu.Unlock()
	if rec == nil {
		return nil, syscall.ENOENT
	}
	if dir {
		return nil, syscall.EISDIR
	}
	if off < 0 {
		return nil, syscall.EIO
	}
	if size <= 0 || off >= fileSize {
		return []byte{}, 0
	}
	if !validETag(etag) {
		return nil, syscall.EIO
	}
	end := off + int64(size)
	if end > fileSize {
		end = fileSize
	}
	out := make([]byte, 0, end-off)
	for pos := off; pos < end; {
		block := pos / blockSize
		start := block * blockSize
		endOfBlock := start + blockSize
		if endOfBlock > fileSize {
			endOfBlock = fileSize
		}
		inBlock := int(pos - start)
		n := endOfBlock - pos
		if n > end-pos {
			n = end - pos
		}
		data, err := f.readBlock(rctx, node, etag, block, inBlock, int(n), int(endOfBlock-start))
		if err != nil {
			if errors.Is(err, ErrChanged) {
				f.invalidateParent(space, parent)
			}
			return nil, syscall.EIO
		}
		out = append(out, data...)
		pos += n
	}
	if last := (end - 1) / blockSize; (last+1)*blockSize < fileSize {
		f.prefetch(node, etag, last+1, fileSize)
	}
	return out, 0
}

// readBlock serves bytes of one block from the cache, or fetches the block and slices it.
func (f *FS) readBlock(ctx context.Context, node, etag string, block int64, off, n, blockLen int) ([]byte, error) {
	key := keyFor(node, etag, block)
	if data, ok, err := f.cache.read(key, off, n); err != nil {
		return nil, err
	} else if ok {
		return data, nil
	}
	data, err := f.fetchBlock(ctx, key, node, etag, block*blockSize, int64(blockLen))
	if err != nil {
		return nil, err
	}
	if off+n > len(data) {
		return nil, errors.New("the server sent a short block")
	}
	return data[off : off+n], nil
}

// fetchBlock returns the whole block, starting one fetch when none is running.
func (f *FS) fetchBlock(ctx context.Context, key blockKey, node, etag string, start, n int64) ([]byte, error) {
	f.mu.Lock()
	call := f.ensureFetchLocked(key, node, etag, start, n)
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
	f.ensureFetchLocked(key, node, etag, start, n)
	f.mu.Unlock()
}

// ensureFetchLocked starts a fetch of the block when none is running, and returns the one to wait on. The caller holds
// f.mu.
func (f *FS) ensureFetchLocked(key blockKey, node, etag string, start, n int64) *fetch {
	if call, ok := f.fetches[key]; ok {
		return call
	}
	call := &fetch{done: make(chan struct{})}
	f.fetches[key] = call
	f.wg.Add(1)
	go f.runFetch(call, key, node, etag, start, n)
	return call
}

// runFetch reads one block on the mount's own context, so a reader that gives up does not stop it. A failed fetch is
// forgotten, so the next read tries again.
func (f *FS) runFetch(call *fetch, key blockKey, node, etag string, start, n int64) {
	defer f.wg.Done()
	defer func() {
		f.mu.Lock()
		delete(f.fetches, key)
		f.mu.Unlock()
		close(call.done)
	}()
	select {
	case f.sem <- struct{}{}:
	case <-f.ctx.Done():
		call.err = f.ctx.Err()
		return
	}
	defer func() { <-f.sem }()
	data, err := f.api.ReadRange(f.ctx, node, etag, start, n)
	if err != nil {
		call.err = err
		return
	}
	if int64(len(data)) != n {
		call.err = errors.New("the server sent another amount than the one asked for")
		return
	}
	call.data = data
	f.cache.add(key, data)
}

// invalidateParent forgets the listing the node's parent was read by, so the next access reads the new listing.
func (f *FS) invalidateParent(space, parent string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidateParentLocked(space, parent)
}

func (f *FS) invalidateParentLocked(space, parent string) {
	dropped := false
	for key := range f.dirByParent[parent] {
		if key.space == space {
			delete(f.dirs, key)
			dropped = true
		}
	}
	if !dropped {
		f.dropSpaceListingsLocked(space)
	}
	if sp := f.spaces[space]; sp != nil {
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
