// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// APIKey is a server-to-server credential. Only its hash is stored.
type APIKey struct {
	ID         string
	AccountID  string // "" for an installation admin key
	Name       string
	Prefix     string
	Hash       []byte
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
}

const keyCols = "id, account_id, name, prefix, hash, created_at, expires_at, revoked_at, last_used_at"

func scanKey(row interface{ Scan(...any) error }) (*APIKey, error) {
	var k APIKey
	var acc sql.NullString
	var created int64
	var expires, revoked, used sql.NullInt64
	err := row.Scan(&k.ID, &acc, &k.Name, &k.Prefix, &k.Hash, &created, &expires, &revoked, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	k.AccountID = acc.String
	k.CreatedAt = fromMillis(created)
	k.ExpiresAt = fromNullMillis(expires)
	k.RevokedAt = fromNullMillis(revoked)
	k.LastUsedAt = fromNullMillis(used)
	return &k, nil
}

// APIKeyByHash returns the key with the given hash, revoked or not.
func (s *Store) APIKeyByHash(ctx context.Context, hash []byte) (*APIKey, error) {
	return scanKey(s.r.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE hash = ?", hash))
}

// APIKeyByID returns the key with the given id, revoked or not.
func (s *Store) APIKeyByID(ctx context.Context, id string) (*APIKey, error) {
	return scanKey(s.r.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE id = ?", id))
}

// AccountAPIKeyByID returns the key with the given id of accountID ("" for an installation admin key), revoked or not.
// It returns ErrNotFound if no such key belongs there.
func (s *Store) AccountAPIKeyByID(ctx context.Context, accountID, id string) (*APIKey, error) {
	if accountID == "" {
		return scanKey(s.r.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE id = ? AND account_id IS NULL", id))
	}
	return scanKey(s.r.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE id = ? AND account_id = ?", id, accountID))
}

// APIKeyByID reads the key with the given id of accountID ("" for an installation admin key) inside a write, revoked or
// not. It returns ErrNotFound if no such key belongs there.
func (tx *Tx) APIKeyByID(ctx context.Context, accountID, id string) (*APIKey, error) {
	if accountID == "" {
		return scanKey(tx.q.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE id = ? AND account_id IS NULL", id))
	}
	return scanKey(tx.q.QueryRowContext(ctx, "SELECT "+keyCols+" FROM api_keys WHERE id = ? AND account_id = ?", id, accountID))
}

// AccountAPIKeyByID is APIKeyByID under the name the store's account-scoped read has, so a reader can take either.
func (tx *Tx) AccountAPIKeyByID(ctx context.Context, accountID, id string) (*APIKey, error) {
	return tx.APIKeyByID(ctx, accountID, id)
}

// APIKeys lists an account's keys, or the installation admin keys when accountID is "",
// oldest first.
func (s *Store) APIKeys(ctx context.Context, accountID string) ([]*APIKey, error) {
	query := "SELECT " + keyCols + " FROM api_keys WHERE account_id = ? ORDER BY created_at, id"
	args := []any{accountID}
	if accountID == "" {
		query = "SELECT " + keyCols + " FROM api_keys WHERE account_id IS NULL ORDER BY created_at, id"
		args = nil
	}
	rows, err := s.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*APIKey
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// InsertAPIKey adds k.
func (tx *Tx) InsertAPIKey(ctx context.Context, k *APIKey) error {
	_, err := tx.q.ExecContext(ctx, "INSERT INTO api_keys ("+keyCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		k.ID, nullString(k.AccountID), k.Name, k.Prefix, k.Hash, millis(k.CreatedAt),
		nullMillis(k.ExpiresAt), nullMillis(k.RevokedAt), nullMillis(k.LastUsedAt))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// RevokeAPIKey revokes the key with the given ID that belongs to accountID ("" for admin
// keys). Revoking a revoked key keeps its first revocation time. It returns ErrNotFound if no
// such key belongs there.
func (tx *Tx) RevokeAPIKey(ctx context.Context, accountID, id string, at time.Time) error {
	query := "UPDATE api_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ? AND account_id = ?"
	args := []any{millis(at), id, accountID}
	if accountID == "" {
		query = "UPDATE api_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ? AND account_id IS NULL"
		args = args[:2]
	}
	return rowsAffected(tx.q.ExecContext(ctx, query, args...))
}

// TouchAPIKey records that the key was used.
func (s *Store) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	return s.Write(ctx, func(tx *Tx) error {
		_, err := tx.q.ExecContext(ctx, "UPDATE api_keys SET last_used_at = ? WHERE id = ?", millis(at), id)
		return err
	})
}

// CountUnexpiringAdminKeys returns how many installation admin keys are not revoked and have no
// expiry. The last-admin guard counts only these: a key that expires would leave the installation
// with no way in once it lapsed.
func (tx *Tx) CountUnexpiringAdminKeys(ctx context.Context) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys
		WHERE account_id IS NULL AND revoked_at IS NULL AND expires_at IS NULL`).Scan(&n)
	return n, err
}
