// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"sync"
	"time"
)

const (
	libraryCacheTTL = 60 * time.Second
	libraryCacheMax = 8
)

// libraryCache keeps the last successful library scan per scope key (libraryFlightKey), so opening one album, artist,
// genre or show does not rescan the whole library. Serving the membership from a scan up to a minute old is safe because
// libraryTracks and videoSeasons recheck reach and read tags in a fresh snapshot: a trashed or unshared item drops out
// at once, and only a song or episode added in the last minute may be missing. The key separates kind, account, user
// and token scope (all, write, node, folders), so one scope never reads another's scan; only users, account keys and
// their tokens reach the library handlers. The bound is global: one cache on the Server per library kind holds at most
// libraryCacheMax entries in total, whoever the callers are; entries expire after libraryCacheTTL and the oldest goes
// when the cache is full. Its zero value is ready to use.
type libraryCache[T any] struct {
	mu sync.Mutex
	m  map[string]libraryCacheEntry[T]
}

type libraryCacheEntry[T any] struct {
	lib T
	at  time.Time
}

func (c *libraryCache[T]) get(key string, now time.Time) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.Sub(e.at) >= libraryCacheTTL {
		var zero T
		return zero, false
	}
	return e.lib, true
}

// put stores a successful scan. When the cache is full it drops expired entries, then the oldest.
func (c *libraryCache[T]) put(key string, lib T, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]libraryCacheEntry[T]{}
	}
	if _, ok := c.m[key]; !ok && len(c.m) >= libraryCacheMax {
		oldest, found := "", false
		for k, e := range c.m {
			if now.Sub(e.at) >= libraryCacheTTL {
				delete(c.m, k)
			} else if !found || e.at.Before(c.m[oldest].at) {
				oldest, found = k, true
			}
		}
		if len(c.m) >= libraryCacheMax {
			delete(c.m, oldest)
		}
	}
	c.m[key] = libraryCacheEntry[T]{lib: lib, at: now}
}
