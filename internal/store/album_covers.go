// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Album cover states (migration 0064).
const (
	AlbumCoverPending = "pending"
	AlbumCoverReady   = "ready"
	AlbumCoverNone    = "none"
)

// AlbumCover is one (artist, album) pair and the cover found for it. MBID and SHA256 are empty until ready; RetryAt is
// zero when there is none.
type AlbumCover struct {
	Key       string
	Artist    string
	Album     string
	State     string
	MBID      string
	SHA256    string
	Size      int64
	Attempts  int
	RetryAt   time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AlbumCoverByKey returns the row of a key, or ErrNotFound.
func (s *Store) AlbumCoverByKey(ctx context.Context, key string) (*AlbumCover, error) {
	c, err := scanAlbumCover(s.r.QueryRowContext(ctx, `SELECT `+albumCoverCols+` FROM album_covers WHERE key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// InsertAlbumCoverPending queues a pair. It reports false, without error, when the key already has a row.
func (tx *Tx) InsertAlbumCoverPending(ctx context.Context, c *AlbumCover) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `INSERT INTO album_covers (key, artist, album, state, attempts, created_at, updated_at)
		VALUES (?, ?, ?, 'pending', 0, ?, ?)
		ON CONFLICT (key) DO NOTHING`,
		c.Key, c.Artist, c.Album, millis(c.CreatedAt), millis(c.CreatedAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClaimDueAlbumCover marks the oldest due pending row as taken by moving its updated_at to now, and returns it. A row is
// due when its retry_at is NULL or not later than now. It returns ErrNotFound when nothing is due.
func (s *Store) ClaimDueAlbumCover(ctx context.Context, now time.Time) (*AlbumCover, error) {
	var c *AlbumCover
	err := s.Write(ctx, func(tx *Tx) error {
		var err error
		c, err = scanAlbumCover(tx.q.QueryRowContext(ctx, `UPDATE album_covers SET updated_at = ?
			WHERE key = (SELECT key FROM album_covers
				WHERE state = 'pending' AND (retry_at IS NULL OR retry_at <= ?)
				ORDER BY updated_at, key LIMIT 1)
			RETURNING `+albumCoverCols, millis(now), millis(now)))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// MarkAlbumCoverReady records a found cover. It reports false when the row is no longer pending.
func (tx *Tx) MarkAlbumCoverReady(ctx context.Context, key, mbid, sha256 string, size int64, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'ready', mbid = ?, sha256 = ?, size = ?,
		retry_at = NULL, updated_at = ? WHERE key = ? AND state = 'pending'`,
		nullString(mbid), sha256, size, millis(at), key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkAlbumCoverNone records that the pair has no cover to serve, and the time a caller may ask again. It reports false
// when the row is no longer pending.
func (tx *Tx) MarkAlbumCoverNone(ctx context.Context, key string, retryAt, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'none', retry_at = ?, updated_at = ?
		WHERE key = ? AND state = 'pending'`, millis(retryAt), millis(at), key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RetryAlbumCover puts a pending row back to be tried after retryAt, with the attempt count. It reports false when the
// row is no longer pending.
func (tx *Tx) RetryAlbumCover(ctx context.Context, key string, attempts int, retryAt, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = ?, retry_at = ?, updated_at = ?
		WHERE key = ? AND state = 'pending'`, attempts, millis(retryAt), millis(at), key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReopenAlbumCover makes a missed pair pending again once its retry time has passed, with no attempts. It reports false
// when no such row matched.
func (tx *Tx) ReopenAlbumCover(ctx context.Context, key string, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = 0, retry_at = NULL,
		updated_at = ? WHERE key = ? AND state = 'none' AND retry_at IS NOT NULL AND retry_at <= ?`,
		millis(at), key, millis(at))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReopenMissingAlbumCover makes a ready row whose file has gone pending again. It reports false when no such row
// matched.
func (tx *Tx) ReopenMissingAlbumCover(ctx context.Context, key string, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = 0, retry_at = NULL,
		updated_at = ? WHERE key = ? AND state = 'ready'`, millis(at), key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

const albumCoverCols = `key, artist, album, state, mbid, sha256, size, attempts, retry_at, created_at, updated_at`

func scanAlbumCover(r rowScanner) (*AlbumCover, error) {
	var c AlbumCover
	var mbid, sha256 sql.NullString
	var size, retry sql.NullInt64
	var created, updated int64
	if err := r.Scan(&c.Key, &c.Artist, &c.Album, &c.State, &mbid, &sha256, &size, &c.Attempts, &retry,
		&created, &updated); err != nil {
		return nil, err
	}
	c.MBID = mbid.String
	c.SHA256 = sha256.String
	c.Size = size.Int64
	if retry.Valid {
		c.RetryAt = fromMillis(retry.Int64)
	}
	c.CreatedAt = fromMillis(created)
	c.UpdatedAt = fromMillis(updated)
	return &c, nil
}
