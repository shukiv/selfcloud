// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrAlbumCoverQueueFull = errors.New("store: album cover queue full")

const (
	AlbumCoverAccountPendingLimit = 200
	AlbumCoverPendingLimit        = 2000
)

// Album cover states (migration 0065).
const (
	AlbumCoverPending = "pending"
	AlbumCoverReady   = "ready"
	AlbumCoverNone    = "none"
)

// AlbumCover is one (artist, album) pair and the cover found for it. MBID and SHA256 are empty until ready; RetryAt is
// zero when there is none.
type AlbumCover struct {
	Key       string
	AccountID string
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
func (s *Store) AlbumCoverByKey(ctx context.Context, accountID, key string) (*AlbumCover, error) {
	c, err := scanAlbumCover(s.r.QueryRowContext(ctx, `SELECT `+albumCoverCols+` FROM album_covers WHERE account_id = ? AND key = ?`, accountID, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// AlbumCoverQueueFull reports whether a new key would exceed either pending-row cap. Existing keys never consume a
// new slot. InsertAlbumCoverPending checks again in its write transaction to close the race with another request.
func (s *Store) AlbumCoverQueueFull(ctx context.Context, accountID, key string) (bool, error) {
	var exists int
	if err := s.r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM album_covers WHERE account_id = ? AND key = ?)`, accountID, key).Scan(&exists); err != nil {
		return false, err
	}
	if exists != 0 {
		return false, nil
	}
	var accountPending, totalPending int
	if err := s.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM album_covers
		WHERE account_id = ? AND state = 'pending' LIMIT ?)`, accountID, AlbumCoverAccountPendingLimit).Scan(&accountPending); err != nil {
		return false, err
	}
	if err := s.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM album_covers
		WHERE state = 'pending' LIMIT ?)`, AlbumCoverPendingLimit).Scan(&totalPending); err != nil {
		return false, err
	}
	return accountPending >= AlbumCoverAccountPendingLimit || totalPending >= AlbumCoverPendingLimit, nil
}

// InsertAlbumCoverPending queues a pair. It reports false, without error, when the key already has a row.
func (tx *Tx) InsertAlbumCoverPending(ctx context.Context, c *AlbumCover) (bool, error) {
	var exists int
	if err := tx.q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM album_covers WHERE account_id = ? AND key = ?)`, c.AccountID, c.Key).Scan(&exists); err != nil {
		return false, err
	}
	if exists != 0 {
		return false, nil
	}
	var accountPending, totalPending int
	if err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM album_covers
		WHERE account_id = ? AND state = 'pending' LIMIT ?)`, c.AccountID, AlbumCoverAccountPendingLimit).Scan(&accountPending); err != nil {
		return false, err
	}
	if err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM album_covers
		WHERE state = 'pending' LIMIT ?)`, AlbumCoverPendingLimit).Scan(&totalPending); err != nil {
		return false, err
	}
	if accountPending >= AlbumCoverAccountPendingLimit || totalPending >= AlbumCoverPendingLimit {
		return false, ErrAlbumCoverQueueFull
	}
	res, err := tx.q.ExecContext(ctx, `INSERT INTO album_covers (key, account_id, artist, album, state, attempts, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'pending', 0, ?, ?)
		ON CONFLICT (account_id, key) DO NOTHING`,
		c.Key, c.AccountID, c.Artist, c.Album, millis(c.CreatedAt), millis(c.CreatedAt))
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
			WHERE (account_id, key) = (SELECT account_id, key FROM album_covers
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
func (tx *Tx) MarkAlbumCoverReady(ctx context.Context, accountID, key, mbid, sha256 string, size int64, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'ready', mbid = ?, sha256 = ?, size = ?,
		retry_at = NULL, updated_at = ? WHERE account_id = ? AND key = ? AND state = 'pending'`,
		nullString(mbid), sha256, size, millis(at), accountID, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkAlbumCoverNone records that the pair has no cover to serve, and the time a caller may ask again. It reports false
// when the row is no longer pending.
func (tx *Tx) MarkAlbumCoverNone(ctx context.Context, accountID, key string, retryAt, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'none', retry_at = ?, updated_at = ?
		WHERE account_id = ? AND key = ? AND state = 'pending'`, millis(retryAt), millis(at), accountID, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RetryAlbumCover puts a pending row back to be tried after retryAt, with the attempt count. It reports false when the
// row is no longer pending.
func (tx *Tx) RetryAlbumCover(ctx context.Context, accountID, key string, attempts int, retryAt, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = ?, retry_at = ?, updated_at = ?
		WHERE account_id = ? AND key = ? AND state = 'pending'`, attempts, millis(retryAt), millis(at), accountID, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReopenAlbumCover makes a missed pair pending again once its retry time has passed, with no attempts. It reports false
// when no such row matched.
func (tx *Tx) ReopenAlbumCover(ctx context.Context, accountID, key string, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = 0, retry_at = NULL,
		updated_at = ? WHERE account_id = ? AND key = ? AND state = 'none' AND retry_at IS NOT NULL AND retry_at <= ?`,
		millis(at), accountID, key, millis(at))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReopenMissingAlbumCover makes a ready row whose file has gone pending again. It reports false when no such row
// matched.
func (tx *Tx) ReopenMissingAlbumCover(ctx context.Context, accountID, key string, at time.Time) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE album_covers SET state = 'pending', attempts = 0, retry_at = NULL,
		updated_at = ? WHERE account_id = ? AND key = ? AND state = 'ready'`, millis(at), accountID, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

const albumCoverCols = `key, account_id, artist, album, state, mbid, sha256, size, attempts, retry_at, created_at, updated_at`

func scanAlbumCover(r rowScanner) (*AlbumCover, error) {
	var c AlbumCover
	var mbid, sha256 sql.NullString
	var size, retry sql.NullInt64
	var created, updated int64
	if err := r.Scan(&c.Key, &c.AccountID, &c.Artist, &c.Album, &c.State, &mbid, &sha256, &size, &c.Attempts, &retry,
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
