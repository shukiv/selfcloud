// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Session is a signed-in browser. Only the hash of its cookie value is stored.
type Session struct {
	IDHash     []byte
	UserID     string
	AccountID  string // "" for an installation admin
	CSRFToken  string // sent back in X-CSRF-Token on unsafe requests
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
	// ImpersonatorID is the installation admin who signed in as UserID, and ImpersonatorSessionHash is
	// the hash of that admin's own session. Both are empty for an ordinary session (decision 41).
	ImpersonatorID          string
	ImpersonatorSessionHash []byte
	// Short is true for a session the browser did not keep ("Keep me signed in" unticked, decision 75): its cookie
	// is a browser-session cookie and the server ends it sessions.short_idle_timeout after its last use.
	Short bool
	// Frame is true for a session a frame sign-in link started (decision 197): its cookie is partitioned, and the
	// pages it opens may be framed by the account's allowed origins. An ordinary session is not a frame.
	Frame bool
	// SessionRef is the application's own name for a session a sign-in link started (decision 211), and EndsAt is
	// the moment that session must end, whatever its idle and max age say. Empty and zero mean none.
	SessionRef string
	EndsAt     time.Time
	// KeyID is the account key whose sign-in link started the session, or empty. Revoking the key ends the session
	// (decision 287). A session made from it by a password change carries it on.
	KeyID string
}

const sessionCols = `id_hash, user_id, account_id, csrf_token, created_at, last_seen_at, expires_at,
	ip, user_agent, impersonator_user_id, impersonator_session_hash, short, frame, session_ref, ends_at, key_id`

// SessionByHash returns the session with the given cookie hash. Expired sessions are returned
// too; the caller checks ExpiresAt. It returns ErrNotFound if there is none.
func (s *Store) SessionByHash(ctx context.Context, hash []byte) (*Session, error) {
	return scanSession(s.r.QueryRowContext(ctx, "SELECT "+sessionCols+" FROM sessions WHERE id_hash = ?", hash))
}

// SessionByHash is Store.SessionByHash inside a write transaction, so the answer and the writes
// that depend on it see the same state.
func (tx *Tx) SessionByHash(ctx context.Context, hash []byte) (*Session, error) {
	return scanSession(tx.q.QueryRowContext(ctx, "SELECT "+sessionCols+" FROM sessions WHERE id_hash = ?", hash))
}

// scanSession reads one session row. It returns ErrNotFound when there is no row.
func scanSession(row *sql.Row) (*Session, error) {
	sess, err := scanSessionRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sess, err
}

// scanSessionRow reads one session from a row or from a rows cursor. It returns sql.ErrNoRows as it is.
func scanSessionRow(row interface{ Scan(...any) error }) (*Session, error) {
	var sess Session
	var created, seen, expires int64
	var acc, imp sql.NullString
	var impHash []byte
	var short, frame int
	var ends sql.NullInt64
	var keyID sql.NullString
	err := row.Scan(&sess.IDHash, &sess.UserID, &acc, &sess.CSRFToken, &created, &seen, &expires,
		&sess.IP, &sess.UserAgent, &imp, &impHash, &short, &frame, &sess.SessionRef, &ends, &keyID)
	if err != nil {
		return nil, err
	}
	sess.AccountID = acc.String
	sess.CreatedAt = fromMillis(created)
	sess.LastSeenAt = fromMillis(seen)
	sess.ExpiresAt = fromMillis(expires)
	sess.ImpersonatorID = imp.String
	sess.ImpersonatorSessionHash = impHash
	sess.Short = short == 1
	sess.Frame = frame == 1
	sess.KeyID = keyID.String
	if ends.Valid {
		sess.EndsAt = fromMillis(ends.Int64)
	}
	return &sess, nil
}

// InsertSession adds sess. A session of the user's own is a sign-in, so it also records the user's last sign-in
// (users.last_sign_in_at, decision 114), which outlives the session. Every way of signing in makes its session here, so
// none can miss it. A sign-in-as (a session with an impersonator) is the admin's, and records nothing on the user.
func (tx *Tx) InsertSession(ctx context.Context, sess *Session) error {
	_, err := tx.q.ExecContext(ctx, "INSERT INTO sessions ("+sessionCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		sess.IDHash, sess.UserID, nullString(sess.AccountID), sess.CSRFToken, millis(sess.CreatedAt),
		millis(sess.LastSeenAt), millis(sess.ExpiresAt), sess.IP, sess.UserAgent,
		nullString(sess.ImpersonatorID), nullBytes(sess.ImpersonatorSessionHash), boolInt(sess.Short), boolInt(sess.Frame),
		sess.SessionRef, nullTimeMillis(sess.EndsAt), nullString(sess.KeyID))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	if err != nil || sess.ImpersonatorID != "" {
		return err
	}
	_, err = tx.q.ExecContext(ctx, "UPDATE users SET last_sign_in_at = ? WHERE id = ?", millis(sess.CreatedAt), sess.UserID)
	return err
}

// ImpersonationsOf returns the impersonation sessions in which the user is the person signed in as. It
// reads inside tx, so the caller can end them in the same write.
func (tx *Tx) ImpersonationsOf(ctx context.Context, userID string) ([]*Session, error) {
	return tx.impersonations(ctx, "user_id = ?", userID)
}

// ImpersonationsBy returns the impersonation sessions that the installation admin started.
func (tx *Tx) ImpersonationsBy(ctx context.Context, adminID string) ([]*Session, error) {
	return tx.impersonations(ctx, "impersonator_user_id = ?", adminID)
}

// ImpersonationsIn returns the impersonation sessions whose member belongs to the account (fu2, decision 74).
func (tx *Tx) ImpersonationsIn(ctx context.Context, accountID string) ([]*Session, error) {
	return tx.impersonations(ctx, "account_id = ?", accountID)
}

func (tx *Tx) impersonations(ctx context.Context, where string, arg string) ([]*Session, error) {
	rows, err := tx.q.QueryContext(ctx, "SELECT "+sessionCols+" FROM sessions WHERE impersonator_user_id IS NOT NULL AND "+
		where, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSessionRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// DeleteImpersonation removes an impersonation session by its cookie hash, and reports whether one was there.
func (tx *Tx) DeleteImpersonation(ctx context.Context, hash []byte) (bool, error) {
	res, err := tx.q.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = ? AND impersonator_user_id IS NOT NULL", hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// nullBytes is nil for an empty value, so an ordinary session stores NULL.
func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// TouchSession records a use of the session: its last-seen and expiry times.
func (tx *Tx) TouchSession(ctx context.Context, hash []byte, lastSeen, expires time.Time) error {
	return rowsAffected(tx.q.ExecContext(ctx,
		"UPDATE sessions SET last_seen_at = ?, expires_at = ? WHERE id_hash = ?",
		millis(lastSeen), millis(expires), hash))
}

// DeleteSession removes the session with the given cookie hash. Removing one that is gone is
// not an error.
func (tx *Tx) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := tx.q.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = ?", hash)
	return err
}

// DeleteUserSessions removes every session of the user, which signs the user out everywhere.
func (tx *Tx) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := tx.q.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
	return err
}

// EndUserSessions removes the user's own sessions that a sign-in link named ref started, or all of them when ref is
// empty, and returns how many ended (decision 211). An impersonation is the admin's, not the user's, and stays; no
// token is touched.
func (tx *Tx) EndUserSessions(ctx context.Context, userID, ref string) (int64, error) {
	q := "DELETE FROM sessions WHERE user_id = ? AND impersonator_user_id IS NULL"
	args := []any{userID}
	if ref != "" {
		q += " AND session_ref = ?"
		args = append(args, ref)
	}
	res, err := tx.q.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
