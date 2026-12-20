// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Album covers found online (decision 257, slice ac1). A file's own cover and the folder's picture come first (decisions
// 56 and 63); this route is the next place a view asks, and only while album_covers.enabled is on. The server searches
// MusicBrainz for the file's artist and album and fetches the front image from the Cover Art Archive, in the background.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/covers"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// coverRetryAfter is how long a caller waits after a 202 to ask again.
const coverRetryAfter = "5"

// coverCacheControl is the cache life of a ready cover: a day, private to the caller.
const coverCacheControl = "private, max-age=86400"

var albumCoverSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// albumCoverDir is the cover cache: <data_dir>/album-covers.
func (s *Server) albumCoverDir() string { return filepath.Join(s.cfg.DataDir, "album-covers") }

// handleGetAlbumCover answers the online front cover of an audio file's album: 200 with the JPEG when it is ready, 202
// while it is being found, 204 when a file the caller can read has none to show, 404 when the setting is off or the
// node is not an audio file the caller can read, and 429 when the caller's budget of new searches is spent.
func (s *Server) handleGetAlbumCover(w http.ResponseWriter, r *http.Request) error {
	if !s.settings().AlbumCovers.Enabled {
		return apierr.New(apierr.FeatureOff, "online album covers are off")
	}
	n, _, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if n.Kind != store.KindFile || !thumb.AudioType(n.MimeType) {
		return notFound("album cover")
	}
	tags, err := s.store.AudioTagsFor(r.Context(), n.AccountID, []string{n.ID}, s.derivedPool.TagsConverter())
	if err != nil {
		return err
	}
	t, ok := tags[n.ID]
	if !ok {
		return answerNoAlbumCover(w)
	}
	if t.Stale && r.Method != http.MethodHead {
		if err := s.requeueStaleTags(r.Context(), n.AccountID, n.BlobID); err != nil {
			return err
		}
	}
	key := covers.Key(t.Artist, t.Album)
	// The row's own bounds: a pair the table cannot hold has no cover to find.
	if key == "" || utf8.RuneCountInString(key) > 1100 || utf8.RuneCountInString(t.Artist) > 512 ||
		utf8.RuneCountInString(t.Album) > 512 {
		return answerNoAlbumCover(w)
	}
	now := s.store.Clock()
	row, err := s.store.AlbumCoverByKey(r.Context(), n.AccountID, key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if r.Method == http.MethodHead {
			return answerNoAlbumCover(w)
		}
		return s.enqueueAlbumCover(w, r, n, t.Artist, t.Album, key, now)
	case err != nil:
		return err
	}
	switch row.State {
	case store.AlbumCoverReady:
		if albumCoverSHA256.MatchString(row.SHA256) {
			if f, err := os.Open(filepath.Join(s.albumCoverDir(), row.SHA256+".jpg")); err == nil {
				defer f.Close()
				h := w.Header()
				h.Set("Cache-Control", coverCacheControl)
				h.Set("X-Content-Type-Options", "nosniff")
				h.Set("Content-Security-Policy", contentCSP)
				h.Set("Cross-Origin-Resource-Policy", corpSameOrigin)
				h.Set("Content-Type", "image/jpeg")
				h.Set("ETag", `"`+row.SHA256+`"`)
				http.ServeContent(w, r, "album-cover.jpg", time.Time{}, f)
				return nil
			}
		}
		// The row says ready and the file has gone. Queue it again.
		if r.Method == http.MethodHead {
			return answerNoAlbumCover(w)
		}
		if err := s.writeCover(r.Context(), func(tx *store.Tx) (bool, error) {
			return tx.ReopenMissingAlbumCover(r.Context(), n.AccountID, key, now)
		}); err != nil {
			return err
		}
		s.coverWorker.Wake()
		return s.answerAlbumCoverPending(w, r)
	case store.AlbumCoverNone:
		if r.Method == http.MethodHead {
			return answerNoAlbumCover(w)
		}
		if row.RetryAt.After(now) {
			return answerNoAlbumCover(w)
		}
		if err := s.writeCover(r.Context(), func(tx *store.Tx) (bool, error) {
			return tx.ReopenAlbumCover(r.Context(), n.AccountID, key, now)
		}); err != nil {
			return err
		}
		s.coverWorker.Wake()
		return s.answerAlbumCoverPending(w, r)
	case store.AlbumCoverPending:
		return s.answerAlbumCoverPending(w, r)
	default:
		return answerNoAlbumCover(w)
	}
}

// answerNoAlbumCover says an audio file the caller can read has no cover to show now. That is a normal outcome, not an
// error, so it is a 204 with no body, which a browser does not log as a failed load (decision 257, amended). no-store,
// as on an error, lets a later search's answer reach the caller.
func answerNoAlbumCover(w http.ResponseWriter) error {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// enqueueAlbumCover queues the first search for a pair, charging the caller's budget.
func (s *Server) enqueueAlbumCover(w http.ResponseWriter, r *http.Request, n *store.Node, artist, album, key string,
	now time.Time) error {
	full, err := s.store.AlbumCoverQueueFull(r.Context(), n.AccountID, key)
	if err != nil {
		return err
	}
	if full {
		return albumCoverQueueBusy()
	}
	if err := s.rateLimit("cover.enqueue", n.AccountID); err != nil {
		return err
	}
	if err := s.writeCover(r.Context(), func(tx *store.Tx) (bool, error) {
		return tx.InsertAlbumCoverPending(r.Context(), &store.AlbumCover{Key: key, AccountID: n.AccountID, Artist: artist, Album: album,
			CreatedAt: now})
	}); err != nil {
		if errors.Is(err, store.ErrAlbumCoverQueueFull) {
			return albumCoverQueueBusy()
		}
		return err
	}
	s.coverWorker.Wake()
	return s.answerAlbumCoverPending(w, r)
}

func albumCoverQueueBusy() error {
	return apierr.New(apierr.RateLimited, "the album cover queue is busy; try again later").Retry(5 * time.Minute)
}

// writeCover runs one write's function and reports its first error.
func (s *Server) writeCover(ctx context.Context, fn func(*store.Tx) (bool, error)) error {
	return s.store.Write(ctx, func(tx *store.Tx) error {
		_, err := fn(tx)
		return err
	})
}

// answerAlbumCoverPending says the search is queued or running.
func (s *Server) answerAlbumCoverPending(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Retry-After", coverRetryAfter)
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusAccepted)
		return nil
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "pending"})
	return nil
}
