// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// BookAnnotation is one user's highlight or note in an ebook.
type BookAnnotation struct {
	ID        string
	Locator   string
	Color     string
	Quote     string
	Note      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BookAnnotationsPage reads up to limit of userID's annotations in nodeID in creation order. A zero afterMS with an
// empty afterID starts at the first row; otherwise it returns the rows after (afterMS, afterID).
func (s *Store) BookAnnotationsPage(ctx context.Context, userID, nodeID string, afterMS int64, afterID string, limit int) ([]BookAnnotation, error) {
	q := `SELECT id, locator, color, quote, note, created_at, updated_at FROM book_annotations WHERE user_id = ? AND node_id = ?`
	args := []any{userID, nodeID}
	if afterID != "" {
		q += ` AND (created_at > ? OR (created_at = ? AND id > ?))`
		args = append(args, afterMS, afterMS, afterID)
	}
	rows, err := s.r.QueryContext(ctx, q+` ORDER BY created_at, id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookAnnotation
	for rows.Next() {
		var a BookAnnotation
		var created, updated int64
		if err := rows.Scan(&a.ID, &a.Locator, &a.Color, &a.Quote, &a.Note, &created, &updated); err != nil {
			return nil, err
		}
		a.CreatedAt, a.UpdatedAt = fromMillis(created), fromMillis(updated)
		out = append(out, a)
	}
	return out, rows.Err()
}

// BookAnnotationCountOfUser counts all of one user's annotations inside the insert transaction.
func (tx *Tx) BookAnnotationCountOfUser(ctx context.Context, userID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM book_annotations WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// BookAnnotationCountIn counts one user's annotations in one node inside the insert transaction.
func (tx *Tx) BookAnnotationCountIn(ctx context.Context, userID, nodeID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM book_annotations WHERE user_id = ? AND node_id = ?`, userID, nodeID).Scan(&n)
	return n, err
}

// AddBookAnnotation inserts a new annotation.
func (tx *Tx) AddBookAnnotation(ctx context.Context, accountID, userID, nodeID string, a BookAnnotation, at time.Time) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO book_annotations
		(id, user_id, node_id, account_id, locator, color, quote, note, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, userID, nodeID, accountID, a.Locator, a.Color, a.Quote, a.Note, millis(at), millis(at))
	return err
}

// UpdateBookAnnotation changes the mutable fields and reads back only the caller's row in this node.
func (tx *Tx) UpdateBookAnnotation(ctx context.Context, userID, nodeID, annotationID string, color, note *string, at time.Time) (BookAnnotation, bool, error) {
	res, err := tx.q.ExecContext(ctx, `UPDATE book_annotations SET
		color = COALESCE(?, color), note = COALESCE(?, note), updated_at = MAX(?, updated_at + 1)
		WHERE id = ? AND user_id = ? AND node_id = ?`, annotationNullableString(color), annotationNullableString(note), millis(at), annotationID, userID, nodeID)
	if err != nil {
		return BookAnnotation{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return BookAnnotation{}, false, err
	}
	return bookAnnotationOf(ctx, tx.q, userID, nodeID, annotationID)
}

// DeleteBookAnnotation removes a row only when it belongs to userID and nodeID.
func (tx *Tx) DeleteBookAnnotation(ctx context.Context, userID, nodeID, annotationID string) (bool, error) {
	res, err := tx.q.ExecContext(ctx, `DELETE FROM book_annotations WHERE id = ? AND user_id = ? AND node_id = ?`, annotationID, userID, nodeID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func bookAnnotationOf(ctx context.Context, q Querier, userID, nodeID, annotationID string) (BookAnnotation, bool, error) {
	var a BookAnnotation
	var created, updated int64
	err := q.QueryRowContext(ctx, `SELECT id, locator, color, quote, note, created_at, updated_at
		FROM book_annotations WHERE id = ? AND user_id = ? AND node_id = ?`, annotationID, userID, nodeID).
		Scan(&a.ID, &a.Locator, &a.Color, &a.Quote, &a.Note, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return BookAnnotation{}, false, nil
	}
	if err != nil {
		return BookAnnotation{}, false, err
	}
	a.CreatedAt, a.UpdatedAt = fromMillis(created), fromMillis(updated)
	return a, true, nil
}

func annotationNullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}
