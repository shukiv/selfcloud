// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ReadingPosition is where one user stopped reading one ebook.
type ReadingPosition struct {
	Locator   string
	Fraction  float64
	UpdatedAt time.Time
}

// SetReadingPosition stores the place userID stopped at in nodeID, replacing the last one.
func (tx *Tx) SetReadingPosition(
	ctx context.Context, accountID, userID, nodeID string, p ReadingPosition, now time.Time,
) error {
	_, err := tx.q.ExecContext(ctx,
		`INSERT INTO reading_positions (user_id, node_id, account_id, locator, fraction, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (user_id, node_id) DO UPDATE SET locator = excluded.locator,
			fraction = excluded.fraction, updated_at = excluded.updated_at`,
		userID, nodeID, accountID, p.Locator, p.Fraction, millis(now))
	return err
}

// ReadingPositionOf reads the place userID stopped at in nodeID. found is false when none is stored.
func (s *Store) ReadingPositionOf(
	ctx context.Context, userID, nodeID string,
) (p ReadingPosition, found bool, err error) {
	var updated int64
	err = s.r.QueryRowContext(ctx,
		`SELECT locator, fraction, updated_at FROM reading_positions WHERE user_id = ? AND node_id = ?`,
		userID, nodeID).
		Scan(&p.Locator, &p.Fraction, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return ReadingPosition{}, false, nil
	}
	if err != nil {
		return ReadingPosition{}, false, err
	}
	p.UpdatedAt = fromMillis(updated)
	return p, true, nil
}
