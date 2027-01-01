// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Upload is a resumable upload in progress or complete but not yet committed.
type Upload struct {
	ID            string
	AccountID     string
	FolderID      string
	ParentID      string // target directory by ID; "" when DirPath is used
	DirPath       string // target directory by path under the folder's root
	Parents       bool   // create missing directories on completion
	Name          string
	NameKey       string
	OnConflict    string // fail, rename or replace
	IfMatch       string // expected current file ETag for a guarded replace; "" disables the guard
	MimeType      string
	SHA256        string // expected whole-file hex from the metadata; "" when none was sent
	Length        int64
	DurableOffset int64
	HashState     []byte // SHA-256 state at DurableOffset; nil at offset 0
	BlobID        string
	CreatedBy     string
	CreatedKind   string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ExpiresAt     time.Time
	// The fields below belong to uploads through a drop link (slice o3). The name and email are what the
	// visitor typed. VisitorID is the visitor the upload belongs to; it is "" for any other upload.
	UploaderName  string
	UploaderEmail string
	VisitorID     string
	// Purpose is UploadPurposeImport for an archive uploaded for an import (decision 92); "" for a file upload.
	Purpose string
}

// UploadPurposeImport marks an upload whose completed file is an archive for an import, not a node.
const UploadPurposeImport = "import"

const uploadCols = `id, account_id, folder_id, parent_id, dir_path, parents, name, name_key, on_conflict,
	if_match, mime_type, sha256, length, durable_offset, hash_state, blob_id, created_by, created_kind,
	created_at, updated_at, expires_at, uploader_name, uploader_email, visitor_id, purpose`

func scanUpload(row interface{ Scan(...any) error }) (*Upload, error) {
	var u Upload
	var parent sql.NullString
	var parents int64
	var state []byte
	var created, updated, expires int64
	err := row.Scan(&u.ID, &u.AccountID, &u.FolderID, &parent, &u.DirPath, &parents, &u.Name, &u.NameKey,
		&u.OnConflict, &u.IfMatch, &u.MimeType, &u.SHA256, &u.Length, &u.DurableOffset, &state, &u.BlobID,
		&u.CreatedBy, &u.CreatedKind, &created, &updated, &expires, &u.UploaderName, &u.UploaderEmail, &u.VisitorID,
		&u.Purpose)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.ParentID = parent.String
	u.Parents = parents != 0
	u.HashState = state
	u.CreatedAt = fromMillis(created)
	u.UpdatedAt = fromMillis(updated)
	u.ExpiresAt = fromMillis(expires)
	return &u, nil
}

// Upload returns an upload of accountID by ID, or ErrNotFound.
func (s *Store) Upload(ctx context.Context, accountID, id string) (*Upload, error) {
	return scanUpload(s.r.QueryRowContext(ctx, "SELECT "+uploadCols+" FROM uploads WHERE account_id = ? AND id = ?",
		accountID, id))
}

// Upload returns an upload of accountID by ID, inside the transaction.
func (tx *Tx) Upload(ctx context.Context, accountID, id string) (*Upload, error) {
	return scanUpload(tx.q.QueryRowContext(ctx, "SELECT "+uploadCols+" FROM uploads WHERE account_id = ? AND id = ?",
		accountID, id))
}

// InsertUpload adds an upload.
func (tx *Tx) InsertUpload(ctx context.Context, u *Upload) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO uploads (`+uploadCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.AccountID, u.FolderID, nullString(u.ParentID), u.DirPath, boolInt(u.Parents), u.Name, u.NameKey,
		u.OnConflict, u.IfMatch, u.MimeType, u.SHA256, u.Length, u.DurableOffset, u.HashState, u.BlobID, u.CreatedBy,
		u.CreatedKind, millis(u.CreatedAt), millis(u.UpdatedAt), millis(u.ExpiresAt), u.UploaderName,
		u.UploaderEmail, u.VisitorID, u.Purpose)
	return err
}

// RecordUploadProgress sets a new durable offset, its hash state and expiry. It applies only while the
// offset is still fromOffset; ErrNotFound means the upload is gone or moved on.
func (tx *Tx) RecordUploadProgress(ctx context.Context, accountID, id string, fromOffset, offset int64,
	hashState []byte, at, expires time.Time) error {
	return rowsAffected(tx.q.ExecContext(ctx, `UPDATE uploads SET durable_offset = ?, hash_state = ?,
		updated_at = ?, expires_at = ? WHERE account_id = ? AND id = ? AND durable_offset = ?`,
		offset, hashState, millis(at), millis(expires), accountID, id, fromOffset))
}

// DeleteUpload removes an upload's row and releases the reservation it held, in the same
// transaction. Every path that ends an upload without completing it comes here: termination, a
// failed creation, a checksum failure, the sweep. ErrNotFound if there is no such row, in which
// case nothing is released.
//
// Completion does not come here: it moves the reservation into usage itself (see completeUpload).
func (tx *Tx) DeleteUpload(ctx context.Context, accountID, id string) error {
	var folder string
	var length int64
	err := tx.q.QueryRowContext(ctx, "SELECT folder_id, CASE WHEN visitor_id = '' THEN length ELSE durable_offset END FROM uploads WHERE account_id = ? AND id = ?",
		accountID, id).Scan(&folder, &length)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := rowsAffected(tx.q.ExecContext(ctx, "DELETE FROM uploads WHERE account_id = ? AND id = ?",
		accountID, id)); err != nil {
		return err
	}
	return tx.AdjustUsage(ctx, accountID, folder, UsageChange{Reserved: -length})
}

// DeleteUploadHanded deletes an import's archive upload after its reservation moved to the staging folder:
// the row goes and nothing is released, because the staging folder holds the length until the import ends.
func (tx *Tx) DeleteUploadHanded(ctx context.Context, accountID, id string) error {
	return rowsAffected(tx.q.ExecContext(ctx, "DELETE FROM uploads WHERE account_id = ? AND id = ?", accountID, id))
}

// CountArchiveUploads counts the import archives a user holds as uploads: the uploads that no import has claimed yet.
// The limit on them is imports.max_archive_uploads_per_user.
func (tx *Tx) CountArchiveUploads(ctx context.Context, accountID, userID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads
		WHERE account_id = ? AND created_by = ? AND created_kind = 'user' AND purpose = 'import'`, accountID, userID).Scan(&n)
	return n, err
}

// ExpiredUploads lists up to limit uploads that have expired by now: their expiry is not after now,
// or they were created at or before createdBefore (upload.max_lifetime has passed).
func (s *Store) ExpiredUploads(ctx context.Context, now, createdBefore time.Time, limit int) ([]*Upload, error) {
	rows, err := s.r.QueryContext(ctx, "SELECT "+uploadCols+
		" FROM uploads WHERE expires_at <= ? OR created_at <= ? ORDER BY expires_at, id LIMIT ?",
		millis(now), millis(createdBefore), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DeleteExpiredUpload removes an upload only if it has still expired at now (or passed its
// lifetime, created at or before createdBefore), releasing its reservation, and reports whether it
// did. An upload a request refreshed in the meantime is left alone.
func (tx *Tx) DeleteExpiredUpload(ctx context.Context, accountID, id string, now, createdBefore time.Time) (bool, error) {
	const expired = "account_id = ? AND id = ? AND (expires_at <= ? OR created_at <= ?)"
	var folder string
	var length int64
	err := tx.q.QueryRowContext(ctx, "SELECT folder_id, CASE WHEN visitor_id = '' THEN length ELSE durable_offset END FROM uploads WHERE "+expired,
		accountID, id, millis(now), millis(createdBefore)).Scan(&folder, &length)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	res, err := tx.q.ExecContext(ctx, "DELETE FROM uploads WHERE "+expired,
		accountID, id, millis(now), millis(createdBefore))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, tx.AdjustUsage(ctx, accountID, folder, UsageChange{Reserved: -length})
}

// CountOpenUploads counts the unfinished uploads a caller holds in an account. A drop link is the caller of its
// visitors' uploads, so this counts the link's uploads, whoever sent them.
func (tx *Tx) CountOpenUploads(ctx context.Context, accountID, createdBy, createdKind string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads
		WHERE account_id = ? AND created_by = ? AND created_kind = ?`, accountID, createdBy, createdKind).Scan(&n)
	return n, err
}

// CountOpenUploadsByVisitor counts the unfinished uploads one visitor of a drop link holds.
func (tx *Tx) CountOpenUploadsByVisitor(ctx context.Context, accountID, createdBy, createdKind, visitorID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads
		WHERE account_id = ? AND created_by = ? AND created_kind = ? AND visitor_id = ?`,
		accountID, createdBy, createdKind, visitorID).Scan(&n)
	return n, err
}

// UploadsCreatedBy lists the unfinished uploads a caller made in an account, inside the transaction.
func (tx *Tx) UploadsCreatedBy(ctx context.Context, accountID, createdBy, createdKind string) ([]*Upload, error) {
	rows, err := tx.q.QueryContext(ctx, "SELECT "+uploadCols+" FROM uploads WHERE account_id = ? AND created_by = ? AND created_kind = ?",
		accountID, createdBy, createdKind)
	if err != nil {
		return nil, err
	}
	return scanUploads(rows)
}

// UploadsInFolder lists unfinished uploads still targeting the folder, including targets given by path.
func (tx *Tx) UploadsInFolder(ctx context.Context, accountID, folderID string) ([]*Upload, error) {
	rows, err := tx.q.QueryContext(ctx, "SELECT "+uploadCols+" FROM uploads WHERE account_id = ? AND folder_id = ?",
		accountID, folderID)
	if err != nil {
		return nil, err
	}
	return scanUploads(rows)
}

func scanUploads(rows *sql.Rows) ([]*Upload, error) {
	defer rows.Close()
	var out []*Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountAccountUploads counts the unfinished uploads of an account, whoever made them.
func (tx *Tx) CountAccountUploads(ctx context.Context, accountID string) (int, error) {
	var n int
	err := tx.q.QueryRowContext(ctx, "SELECT COUNT(*) FROM uploads WHERE account_id = ?", accountID).Scan(&n)
	return n, err
}

// UnwrittenBytes returns the bytes that unfinished uploads still have to write: for accountID alone
// (mine), and summed over every account (total). The disk must hold them.
func (s *Store) UnwrittenBytes(ctx context.Context, accountID string) (mine, total int64, err error) {
	return unwrittenBytes(ctx, s.r, accountID)
}

// DropBytesHeld is the bytes an account's drop visitors have sent and not yet completed: the bytes on disk
// for them, as their uploads hold them. Drop uploads are the link's, not the account's, so the account's share of
// the disk counts them here, not in UnwrittenBytes.
func (s *Store) DropBytesHeld(ctx context.Context, accountID string) (int64, error) {
	var n int64
	err := s.r.QueryRowContext(ctx, `SELECT COALESCE(SUM(durable_offset), 0) FROM uploads
		WHERE account_id = ? AND visitor_id != ''`, accountID).Scan(&n)
	return n, err
}

// UnwrittenBytes is Store.UnwrittenBytes inside a transaction, so it sees uploads made in it.
func (tx *Tx) UnwrittenBytes(ctx context.Context, accountID string) (mine, total int64, err error) {
	return unwrittenBytes(ctx, tx.q, accountID)
}

// unwrittenBytes counts what every unfinished writer still has to put on disk (decision 120). Uploads hold length less
// what they wrote. A drop upload is left out: it reserves only the bytes it has received, and its disk is charged as they
// arrive (slice o3, reserve as received). A bundle holds its reservation less what it wrote, while pending or cancelling,
// since a cancelling bundle keeps the reservation until its cancel write runs. An unfinished import holds its current
// entry in full. A pending stored zip holds its reservation; a ready zip or bundle is on disk already, so it counts nothing.
func unwrittenBytes(ctx context.Context, q querier, accountID string) (mine, total int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN account_id = ? THEN n END), 0), COALESCE(SUM(n), 0) FROM (
		SELECT account_id, length - durable_offset AS n FROM uploads WHERE visitor_id = ''
		UNION ALL
		SELECT account_id, MAX(reserved_bytes - written_bytes, 0) FROM bundle_jobs WHERE state IN ('pending', 'cancelling')
		UNION ALL
		SELECT account_id, reserved_bytes FROM import_jobs WHERE state IN ('queued', 'running', 'paused')
		UNION ALL
		SELECT account_id, reserved FROM zips WHERE state = 'pending'
	)`, accountID).Scan(&mine, &total)
	return mine, total, err
}

// HeldBytes is the bytes the account keeps on disk that its usage no longer counts (purged or replaced content waiting
// out blobs.delete_grace, import archives): the sizes of its blobs that are not still uploading, less accounts.used_bytes,
// both read in one statement. Copies share one blob while usage counts each copy, so the difference can be negative; it
// is clamped at 0, so the account's disk stays within its usage plus its share, and its usage is capped by the quota.
// shortcut: sums the account's blob rows on each check; upgrade to a counter if large accounts make upload creation slow
func (s *Store) HeldBytes(ctx context.Context, accountID string) (int64, error) {
	return heldBytes(ctx, s.r, accountID)
}

// HeldBytes is Store.HeldBytes inside a transaction, so the check and the write it allows see the same rows.
func (tx *Tx) HeldBytes(ctx context.Context, accountID string) (int64, error) {
	return heldBytes(ctx, tx.q, accountID)
}

func heldBytes(ctx context.Context, q querier, accountID string) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, `SELECT MAX(0, COALESCE((SELECT SUM(size) FROM blobs
			WHERE account_id = ? AND state != 'uploading'), 0) - COALESCE((SELECT used_bytes FROM accounts WHERE id = ?), 0))`,
		accountID, accountID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("sum the bytes the account holds: %w", err)
	}
	return n, nil
}

// HeldBytesExcept is HeldBytes for an import reserving its next entry, excluding its archive and staged files.
func (tx *Tx) HeldBytesExcept(ctx context.Context, accountID, stagingFolderID, archiveBlobID string) (int64, error) {
	var n int64
	err := tx.q.QueryRowContext(ctx, `SELECT MAX(0, COALESCE((SELECT SUM(b.size) FROM blobs b
			WHERE b.account_id = ? AND b.state != 'uploading' AND (? = '' OR b.id != ?)
			AND NOT EXISTS (SELECT 1 FROM nodes n
				WHERE n.blob_id = b.id AND n.account_id = b.account_id AND n.folder_id = ?)), 0)
			- COALESCE((SELECT used_bytes FROM accounts WHERE id = ?), 0))`,
		accountID, archiveBlobID, archiveBlobID, stagingFolderID, accountID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("sum the bytes the account holds outside the import: %w", err)
	}
	return n, nil
}

// UpdateUploadTarget sets where an upload's file will go. The caller checks access and the target.
func (tx *Tx) UpdateUploadTarget(ctx context.Context, u *Upload) error {
	return rowsAffected(tx.q.ExecContext(ctx, `UPDATE uploads SET parent_id = ?, dir_path = ?, parents = ?,
		name = ?, name_key = ?, on_conflict = ?, if_match = ?, updated_at = ? WHERE account_id = ? AND id = ?`,
		nullString(u.ParentID), u.DirPath, boolInt(u.Parents), u.Name, u.NameKey, u.OnConflict, u.IfMatch,
		millis(u.UpdatedAt), u.AccountID, u.ID))
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// CompletedUpload is the record a finished upload leaves: who made it and which file it became. It lasts until the
// deadline the upload would have had after its last write (decision 288).
type CompletedUpload struct {
	ID          string
	AccountID   string
	NodeID      string
	NodeETag    string // the ETag the commit made; empty for a row made before it was recorded
	CreatedBy   string
	CreatedKind string
	VisitorID   string
	Length      int64
	CompletedAt time.Time
	ExpiresAt   time.Time
}

// InsertCompletedUpload records a finished upload. Call it in the transaction that deletes the upload row.
func (tx *Tx) InsertCompletedUpload(ctx context.Context, c *CompletedUpload) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO completed_uploads
		(id, account_id, node_id, node_etag, created_by, created_kind, visitor_id, length, completed_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.AccountID, c.NodeID, c.NodeETag, c.CreatedBy, c.CreatedKind,
		c.VisitorID, c.Length, millis(c.CompletedAt), millis(c.ExpiresAt))
	return err
}

// CompletedUpload returns the record of a finished upload of accountID, or ErrNotFound. It does not look at the expiry.
func (s *Store) CompletedUpload(ctx context.Context, accountID, id string) (*CompletedUpload, error) {
	var c CompletedUpload
	var done, expires int64
	var etag sql.NullString
	err := s.r.QueryRowContext(ctx, `SELECT id, account_id, node_id, node_etag, created_by, created_kind, visitor_id,
		length, completed_at, expires_at FROM completed_uploads WHERE account_id = ? AND id = ?`, accountID, id).Scan(
		&c.ID, &c.AccountID, &c.NodeID, &etag, &c.CreatedBy, &c.CreatedKind, &c.VisitorID, &c.Length, &done, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.NodeETag = etag.String
	c.CompletedAt, c.ExpiresAt = fromMillis(done), fromMillis(expires)
	return &c, nil
}

// DeleteExpiredCompletedUploads removes up to limit records whose expiry is not after now, and returns how many.
func (s *Store) DeleteExpiredCompletedUploads(ctx context.Context, now time.Time, limit int) (int, error) {
	var n int64
	err := s.Write(ctx, func(tx *Tx) error {
		res, err := tx.q.ExecContext(ctx, `DELETE FROM completed_uploads WHERE id IN
			(SELECT id FROM completed_uploads WHERE expires_at <= ? ORDER BY expires_at, id LIMIT ?)`, millis(now), limit)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return int(n), err
}
