// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// User statuses and roles. The role names match the users.role column.
const (
	UserPending  = "pending"
	UserActive   = "active"
	UserDisabled = "disabled"

	RoleAdmin  = "admin"
	RoleOwner  = "owner"
	RoleMember = "member"
)

// AdminScope is the account argument that selects installation admins in FindUsersByEmail.
// It cannot clash with an account ID, which always carries the acc_ prefix.
const AdminScope = "admin"

// Verification purposes. PurposeEmailChange is a confirmation of a new address (decision 89); its
// token names the address through users.pending_email.
const (
	PurposeVerify      = "verify"
	PurposeReset       = "reset"
	PurposeEmailChange = "email_change"
)

// User is a person who may sign in. A member or owner belongs to one account; an installation
// admin has no account, and its AccountID is "".
type User struct {
	ID           string
	AccountID    string // "" for an installation admin
	ExternalID   string // the client's own reference; "" when unset
	Email        string // as given, trimmed
	EmailKey     string // lowercased; unique within the account
	DisplayName  string
	Locale       string
	Role         string
	Status       string
	PasswordHash string // "" until the user sets a password
	VerifiedAt   *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	// QuotaBytes is the user's own storage limit on its personal folder. nil follows the account's default;
	// 0 means no limit; a positive value is the limit.
	QuotaBytes *int64
	// MustChangePassword is set by an installation admin's typed password (decision 41). Until the
	// user changes it, the user reaches only the change-password route and GET /me.
	MustChangePassword bool
	// PendingEmail is the address a change of email is waiting to have confirmed (decision 89). "" when
	// there is none. The address in Email stays in use until it is confirmed.
	PendingEmail string
	// EmailProvedKey is the key of the address whose control was proved by a mailed link (decision 187),
	// and EmailProvedAt when. The proof follows the address: a change of address leaves the user unproved
	// until the new one is proved. "" when no address was proved.
	EmailProvedKey string
	EmailProvedAt  *time.Time
	// LastSignInAt is when the user last signed in: set by InsertSession for a session of the user's own, never by a
	// sign-in-as (decision 114). nil when the user has not signed in. It is read only; InsertUser does not write it.
	LastSignInAt *time.Time
}

// EmailProved reports whether the address in use is the one whose control was proved.
func (u *User) EmailProved() bool { return u.EmailProvedKey != "" && u.EmailProvedKey == u.EmailKey }

const userCols = `id, account_id, external_id, email, email_key, display_name, locale, role, status,
	password_hash, verified_at, created_at, updated_at, quota_bytes, must_change_password, pending_email,
	email_proved_key, email_proved_at`

// userSelectCols is userCols for reads, with the end of the newest live email-change link as pending_until. A pending
// address is shown only while its link is live (decision 89): scanUser drops it once the link has expired. The last
// sign-in is read here too: it is written by InsertSession, not with the user's other fields.
const userSelectCols = userCols + `, (SELECT MAX(v.expires_at) FROM verifications v WHERE v.user_id = users.id
	AND v.purpose = 'email_change' AND v.used_at IS NULL) AS pending_until, last_sign_in_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var acc, ext, pw, pending, provedKey sql.NullString
	var verified, until, lastSignIn, provedAt sql.NullInt64
	var created, updated int64
	var quota sql.NullInt64
	var mustChange int64
	err := row.Scan(&u.ID, &acc, &ext, &u.Email, &u.EmailKey, &u.DisplayName, &u.Locale,
		&u.Role, &u.Status, &pw, &verified, &created, &updated, &quota, &mustChange, &pending,
		&provedKey, &provedAt, &until, &lastSignIn)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.AccountID = acc.String
	u.ExternalID = ext.String
	if pending.Valid && until.Valid && until.Int64 > millis(Now()) {
		u.PendingEmail = pending.String
	}
	u.PasswordHash = pw.String
	u.VerifiedAt = fromNullMillis(verified)
	u.EmailProvedKey = provedKey.String
	u.EmailProvedAt = fromNullMillis(provedAt)
	u.LastSignInAt = fromNullMillis(lastSignIn)
	u.CreatedAt = fromMillis(created)
	u.UpdatedAt = fromMillis(updated)
	u.MustChangePassword = mustChange == 1
	if quota.Valid {
		q := quota.Int64
		u.QuotaBytes = &q
	}
	return &u, nil
}

func getUser(ctx context.Context, q querier, where string, args ...any) (*User, error) {
	return scanUser(q.QueryRowContext(ctx, "SELECT "+userSelectCols+" FROM users WHERE "+where, args...))
}

// accountClause is the WHERE condition that selects the rows of accountID. An empty accountID
// selects the installation admins, whose account_id is NULL. Every account-scoped query goes
// through it, because "account_id = ”" would match nothing.
func accountClause(accountID string) (string, []any) {
	if accountID == "" {
		return "account_id IS NULL", nil
	}
	return "account_id = ?", []any{accountID}
}

// userIn returns the user of accountID that matches cond. A user of another account is
// ErrNotFound, so account boundaries hold even for callers who know an ID.
func userIn(ctx context.Context, q querier, accountID, cond string, args ...any) (*User, error) {
	clause, cargs := accountClause(accountID)
	return getUser(ctx, q, clause+" AND "+cond, append(cargs, args...)...)
}

// User returns a user of accountID ("" for an admin).
func (s *Store) User(ctx context.Context, accountID, id string) (*User, error) {
	return userIn(ctx, s.r, accountID, "id = ?", id)
}

// User returns a user of accountID ("" for an admin).
func (tx *Tx) User(ctx context.Context, accountID, id string) (*User, error) {
	return userIn(ctx, tx.q, accountID, "id = ?", id)
}

// UserByID returns the user with the given ID, in any account. Only code that already holds a
// token naming the user uses it: the token is the proof, not the account.
func (tx *Tx) UserByID(ctx context.Context, id string) (*User, error) {
	return getUser(ctx, tx.q, "id = ?", id)
}

// UserNames returns the display names of the users of accountID among ids, in one query. An ID of another account, a
// deleted user, and a user with no display name are left out of the map. Its placeholders are the only text the
// query adds; every ID is an argument.
func (s *Store) UserNames(ctx context.Context, accountID string, ids []string) (map[string]string, error) {
	names := map[string]string{}
	if accountID == "" || len(ids) == 0 {
		return names, nil
	}
	marks := make([]string, len(ids))
	args := []any{accountID}
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	rows, err := s.r.QueryContext(ctx, "SELECT id, display_name FROM users WHERE account_id = ? AND display_name <> ''"+
		" AND id IN ("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, rows.Err()
}

// UserByEmail returns the user of accountID with the given email key.
func (tx *Tx) UserByEmail(ctx context.Context, accountID, emailKey string) (*User, error) {
	return userIn(ctx, tx.q, accountID, "email_key = ?", emailKey)
}

// UserByExternalID returns the user of accountID with the given external ID.
func (tx *Tx) UserByExternalID(ctx context.Context, accountID, externalID string) (*User, error) {
	return userIn(ctx, tx.q, accountID, "external_id = ?", externalID)
}

// FindUsersByEmail returns up to limit users with the given email key. scope "" finds them in
// any account, AdminScope only the installation admins, and any other value only in that
// account. For sign-in, users with a password come first, then active users within each group,
// then the oldest users. Reset links use FindUsersByEmailForReset, which ignores passwords.
func (s *Store) FindUsersByEmail(ctx context.Context, emailKey, scope string, limit int) ([]*User, error) {
	return s.findUsersByEmail(ctx, emailKey, scope, limit, true)
}

// FindUsersByEmailForReset uses the same scopes as FindUsersByEmail but orders active users
// first, then oldest first, so a user can get a reset link before setting a password.
func (s *Store) FindUsersByEmailForReset(ctx context.Context, emailKey, scope string, limit int) ([]*User, error) {
	return s.findUsersByEmail(ctx, emailKey, scope, limit, false)
}

func (s *Store) findUsersByEmail(ctx context.Context, emailKey, scope string, limit int, passwordFirst bool) ([]*User, error) {
	query := "SELECT " + userSelectCols + " FROM users WHERE email_key = ?"
	args := []any{emailKey}
	switch scope {
	case "":
	case AdminScope:
		query += " AND account_id IS NULL"
	default:
		query += " AND account_id = ?"
		args = append(args, scope)
	}
	query += " ORDER BY "
	if passwordFirst {
		query += "(password_hash IS NULL OR password_hash = ''), "
	}
	query += "(status <> ?), created_at, id LIMIT ?"
	args = append(args, UserActive, limit)
	return s.queryUsers(ctx, query, args)
}

// UserFilter narrows a user list. Empty fields do not narrow.
type UserFilter struct {
	ExternalID string
	EmailKey   string
}

// Users lists the users of accountID, oldest first, narrowed by f.
func (s *Store) Users(ctx context.Context, accountID string, f UserFilter, p Page) ([]*User, string, error) {
	clause, cargs := accountClause(accountID)
	where := []string{clause}
	args := cargs
	if f.ExternalID != "" {
		where = append(where, "external_id = ?")
		args = append(args, f.ExternalID)
	}
	if f.EmailKey != "" {
		where = append(where, "email_key = ?")
		args = append(args, f.EmailKey)
	}
	if p.Cursor != "" {
		parts, err := decodeCursor(p.Cursor, 2)
		if err != nil {
			return nil, "", err
		}
		ms, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return nil, "", ErrBadCursor
		}
		where = append(where, "(created_at, id) > (?, ?)")
		args = append(args, ms, parts[1])
	}
	args = append(args, p.Limit+1)
	out, err := s.queryUsers(ctx, "SELECT "+userSelectCols+" FROM users WHERE "+strings.Join(where, " AND ")+
		" ORDER BY created_at, id LIMIT ?", args)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > p.Limit {
		out = out[:p.Limit]
		last := out[len(out)-1]
		next = encodeCursor(strconv.FormatInt(millis(last.CreatedAt), 10), last.ID)
	}
	return out, next, nil
}

func (s *Store) queryUsers(ctx context.Context, query string, args []any) ([]*User, error) {
	rows, err := s.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// InsertUser adds u. It returns ErrConflict if the email or the external ID is taken in the
// account.
func (tx *Tx) InsertUser(ctx context.Context, u *User) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO users (`+userCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, nullString(u.AccountID), nullString(u.ExternalID), u.Email, u.EmailKey, u.DisplayName, u.Locale,
		u.Role, u.Status, nullString(u.PasswordHash), nullMillis(u.VerifiedAt), millis(u.CreatedAt),
		millis(u.UpdatedAt), nullInt(u.QuotaBytes), boolInt(u.MustChangePassword), nullString(u.PendingEmail),
		nullString(u.EmailProvedKey), nullMillis(u.EmailProvedAt))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// UpdateUser writes the mutable fields of u: name, locale, role, external ID, status, password,
// verification time, storage limit and update time. The email is fixed once the user exists. It returns
// ErrNotFound if the user is not in the account, and ErrConflict if the external ID is taken.
func (tx *Tx) UpdateUser(ctx context.Context, u *User) error {
	clause, cargs := accountClause(u.AccountID)
	// A changed limit clears the user's quota marks, so the next change above a level is announced (webhook_quota.go).
	var old sql.NullInt64
	if err := tx.q.QueryRowContext(ctx, "SELECT quota_bytes FROM users WHERE id = ?", u.ID).Scan(&old); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return err
	}
	args := append([]any{nullString(u.ExternalID), u.DisplayName, u.Locale, u.Role, u.Status,
		nullString(u.PasswordHash), nullMillis(u.VerifiedAt), millis(u.UpdatedAt), nullInt(u.QuotaBytes),
		boolInt(u.MustChangePassword), u.ID}, cargs...)
	err := rowsAffected(tx.q.ExecContext(ctx, `UPDATE users SET external_id = ?, display_name = ?,
		locale = ?, role = ?, status = ?, password_hash = ?, verified_at = ?, updated_at = ?, quota_bytes = ?,
		must_change_password = ? WHERE id = ? AND `+clause, args...))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	var next sql.NullInt64
	if u.QuotaBytes != nil {
		next = sql.NullInt64{Int64: *u.QuotaBytes, Valid: true}
	}
	if err != nil || old == next {
		return err
	}
	return tx.deleteUserQuotaMarks(ctx, u.ID)
}

// WriteUserEmail writes the address of u, its lowercased key, and its pending address (decision 89). It is the only
// write of the email columns: UpdateUser leaves them alone. It returns ErrNotFound if the user is not in the account,
// and ErrConflict if the address is taken in the account (or among the installation admins).
func (tx *Tx) WriteUserEmail(ctx context.Context, u *User) error {
	clause, cargs := accountClause(u.AccountID)
	args := append([]any{u.Email, u.EmailKey, nullString(u.PendingEmail), millis(u.UpdatedAt), u.ID}, cargs...)
	err := rowsAffected(tx.q.ExecContext(ctx, `UPDATE users SET email = ?, email_key = ?, pending_email = ?,
		updated_at = ? WHERE id = ? AND `+clause, args...))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// SetEmailProof marks the address keyed emailKey as proved for the user, at at (decision 187). It is
// written in the same transaction as the redemption of the mailed link that proves it. It returns
// ErrNotFound if there is no such user.
func (tx *Tx) SetEmailProof(ctx context.Context, userID, emailKey string, at time.Time) error {
	return rowsAffected(tx.q.ExecContext(ctx, `UPDATE users SET email_proved_key = ?, email_proved_at = ?
		WHERE id = ?`, emailKey, millis(at), userID))
}

// DeleteUser removes a user of accountID ("" for an admin), with its sessions and tokens. It returns ErrNotFound
// if there is no such user.
func (tx *Tx) DeleteUser(ctx context.Context, accountID, id string) error {
	clause, cargs := accountClause(accountID)
	if err := rowsAffected(tx.q.ExecContext(ctx, "DELETE FROM users WHERE id = ? AND "+clause,
		append([]any{id}, cargs...)...)); err != nil {
		return err
	}
	return tx.deleteUserQuotaMarks(ctx, id)
}

// Verification is a single-use token that proves control of a user's email address: a
// verification link (purpose verify) or a password-reset link (purpose reset).
type Verification struct {
	ID        string
	UserID    string
	Purpose   string
	TokenHash []byte
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
	// MailedTo is the key of the address the token was mailed to (decision 187). "" when the token was
	// returned to the caller or made by a command: using it then proves no address.
	MailedTo string
}

// InsertVerification adds v.
func (tx *Tx) InsertVerification(ctx context.Context, v *Verification) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO verifications
		(id, user_id, purpose, token_hash, expires_at, used_at, created_at, mailed_to)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.UserID, v.Purpose, v.TokenHash, millis(v.ExpiresAt), nullMillis(v.UsedAt), millis(v.CreatedAt),
		nullString(v.MailedTo))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// VerificationByHash returns the verification with the given token hash. It returns
// ErrNotFound if there is none.
func (tx *Tx) VerificationByHash(ctx context.Context, hash []byte) (*Verification, error) {
	return verificationByHash(ctx, tx.q, hash)
}

// VerificationByHash is Tx.VerificationByHash read outside a write. A caller uses it only to decide whether to do
// costly work; whatever it then writes must check the verification again inside the write.
func (s *Store) VerificationByHash(ctx context.Context, hash []byte) (*Verification, error) {
	return verificationByHash(ctx, s.r, hash)
}

func verificationByHash(ctx context.Context, q querier, hash []byte) (*Verification, error) {
	var v Verification
	var expires, created int64
	var used sql.NullInt64
	var mailed sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, user_id, purpose, token_hash, expires_at, used_at, created_at, mailed_to
		FROM verifications WHERE token_hash = ?`, hash).
		Scan(&v.ID, &v.UserID, &v.Purpose, &v.TokenHash, &expires, &used, &created, &mailed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.ExpiresAt = fromMillis(expires)
	v.UsedAt = fromNullMillis(used)
	v.CreatedAt = fromMillis(created)
	v.MailedTo = mailed.String
	return &v, nil
}

// UseVerification marks the verification with the given ID used at the given time. A token
// that is already used is ErrNotFound, so two concurrent redemptions cannot both succeed.
func (tx *Tx) UseVerification(ctx context.Context, id string, at time.Time) error {
	return rowsAffected(tx.q.ExecContext(ctx,
		"UPDATE verifications SET used_at = ? WHERE id = ? AND used_at IS NULL", millis(at), id))
}

// DeleteVerifications removes the user's verifications of the given purpose, except keepID.
// An empty keepID removes all of them.
func (tx *Tx) DeleteVerifications(ctx context.Context, userID, purpose, keepID string) error {
	_, err := tx.q.ExecContext(ctx,
		"DELETE FROM verifications WHERE user_id = ? AND purpose = ? AND id != ?", userID, purpose, keepID)
	return err
}

// EmailProof is a single-use token mailed to a user's address to prove control of it (decision 187).
// It names the address it was mailed to, so a later change of address leaves it proving nothing.
type EmailProof struct {
	ID        string
	UserID    string
	EmailKey  string
	TokenHash []byte
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
}

// InsertEmailProof adds p.
func (tx *Tx) InsertEmailProof(ctx context.Context, p *EmailProof) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO email_proofs
		(id, user_id, email_key, token_hash, expires_at, used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.UserID, p.EmailKey, p.TokenHash, millis(p.ExpiresAt), nullMillis(p.UsedAt), millis(p.CreatedAt))
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// EmailProofByHash returns the proof with the given token hash. It returns ErrNotFound if there is
// none.
func (tx *Tx) EmailProofByHash(ctx context.Context, hash []byte) (*EmailProof, error) {
	var p EmailProof
	var expires, created int64
	var used sql.NullInt64
	err := tx.q.QueryRowContext(ctx, `SELECT id, user_id, email_key, token_hash, expires_at, used_at, created_at
		FROM email_proofs WHERE token_hash = ?`, hash).
		Scan(&p.ID, &p.UserID, &p.EmailKey, &p.TokenHash, &expires, &used, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.ExpiresAt = fromMillis(expires)
	p.UsedAt = fromNullMillis(used)
	p.CreatedAt = fromMillis(created)
	return &p, nil
}

// UseEmailProof marks the proof with the given ID used at the given time. A token that is already
// used is ErrNotFound, so two concurrent redemptions cannot both succeed.
func (tx *Tx) UseEmailProof(ctx context.Context, id string, at time.Time) error {
	return rowsAffected(tx.q.ExecContext(ctx,
		"UPDATE email_proofs SET used_at = ? WHERE id = ? AND used_at IS NULL", millis(at), id))
}

// DeleteEmailProofs removes the user's proof tokens, except keepID. An empty keepID removes all of
// them, so only the newest proof mail works.
func (tx *Tx) DeleteEmailProofs(ctx context.Context, userID, keepID string) error {
	_, err := tx.q.ExecContext(ctx, "DELETE FROM email_proofs WHERE user_id = ? AND id != ?", userID, keepID)
	return err
}

// CountActiveAdmins returns how many active installation admins there are, not counting the one
// with excludeID. It guards the last admin from being removed.
func (tx *Tx) CountActiveAdmins(ctx context.Context, excludeID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users
		WHERE account_id IS NULL AND role = 'admin' AND status = 'active' AND id != ?`, excludeID).Scan(&n)
	return n, err
}

// CountActiveOwners returns how many active owners accountID has, not counting the one with excludeID.
// It guards an account from losing its last active owner.
func (tx *Tx) CountActiveOwners(ctx context.Context, accountID, excludeID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users
		WHERE account_id = ? AND role = 'owner' AND status = 'active' AND id != ?`, accountID, excludeID).Scan(&n)
	return n, err
}

// PeopleCounts returns how many active and pending users accountID has.
func (s *Store) PeopleCounts(ctx context.Context, accountID string) (active, pending int64, err error) {
	rows, err := s.r.QueryContext(ctx, `SELECT status, COUNT(*) FROM users WHERE account_id = ?
		AND status IN ('active', 'pending') GROUP BY status`, accountID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return 0, 0, err
		}
		if status == UserActive {
			active = n
		} else {
			pending = n
		}
	}
	return active, pending, rows.Err()
}

// CountAccountUsers returns how many users accountID has, whatever their status.
func (s *Store) CountAccountUsers(ctx context.Context, accountID string) (int64, error) {
	var n int64
	err := s.r.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE account_id = ?", accountID).Scan(&n)
	return n, err
}

// UserTokensNotBefore is the user's cut-off for delegated tokens and device cookies (sec1, decision 84): what was issued at
// or before it no longer counts. The zero time means no cut-off. It is moved by a password change or reset, an admin's
// set-password, and a disable (RevokeUserTokens). It returns ErrNotFound when accountID has no such user.
func (s *Store) UserTokensNotBefore(ctx context.Context, accountID, id string) (time.Time, error) {
	clause, cargs := accountClause(accountID)
	var ms int64
	err := s.r.QueryRowContext(ctx, "SELECT tokens_not_before FROM users WHERE id = ? AND "+clause,
		append([]any{id}, cargs...)...).Scan(&ms)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	if ms == 0 {
		return time.Time{}, nil
	}
	return fromMillis(ms), nil
}

// RevokeUserTokens ends every delegated token of user id issued up to now. The user's cut-off moves
// to now, or stays where it is when it is already later, so it only moves forward: a revoke that
// commits after a later one keeps the later cut-off. It reads and writes inside tx and returns the
// cut-off now in force. It returns ErrNotFound when accountID has no such user.
func (tx *Tx) RevokeUserTokens(ctx context.Context, accountID, id string, now time.Time) (time.Time, error) {
	clause, cargs := accountClause(accountID)
	var cur int64
	err := tx.q.QueryRowContext(ctx, "SELECT tokens_not_before FROM users WHERE id = ? AND "+clause,
		append([]any{id}, cargs...)...).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	cut := now
	if fromMillis(cur).After(now) {
		cut = fromMillis(cur)
	}
	err = rowsAffected(tx.q.ExecContext(ctx, `UPDATE users SET tokens_not_before = ? WHERE id = ? AND `+clause,
		append([]any{millis(cut), id}, cargs...)...))
	if err != nil {
		return time.Time{}, err
	}
	return cut, nil
}

// nullInt is a nullable integer column: nil stores NULL.
func nullInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}
