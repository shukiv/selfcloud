// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"time"
)

// DeleteKeySessions removes the sessions of accountID that a sign-in link of the key started, and returns how many
// (decision 287). A session made before the key was recorded has no key and stays.
func (tx *Tx) DeleteKeySessions(ctx context.Context, accountID, keyID string) (int, error) {
	return rowsOf(tx.q.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ? AND key_id = ?", accountID, keyID))
}

// DeleteKeyUnspentSignInLinks removes the sign-in links of accountID that the key made and nobody redeemed, and returns
// how many. A spent link stays until the ordinary cleanup; its session is ended by DeleteKeySessions.
func (tx *Tx) DeleteKeyUnspentSignInLinks(ctx context.Context, accountID, keyID string) (int, error) {
	return rowsOf(tx.q.ExecContext(ctx,
		"DELETE FROM sign_in_links WHERE account_id = ? AND key_id = ? AND used_at IS NULL", accountID, keyID))
}

// HoldKeyWebhooks holds the webhook endpoints of accountID that the key registered (created_by is the key's ID, for the
// key's own calls and for the tokens it minted alike) or last re-pointed (url_set_by) or re-keyed (secret_set_by), and returns how many were active or paused (decision 287). Every
// such endpoint gets key_revoked_at. An active one becomes paused, as a state change to paused makes it, and leaves the
// quota watch; a paused one stays paused, and a disabled one stays disabled with its reason. A repeated hold keeps the
// first key_revoked_at.
func (tx *Tx) HoldKeyWebhooks(ctx context.Context, accountID, keyID string, at time.Time) (int, error) {
	var held int
	err := tx.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_endpoints
		WHERE account_id = ? AND (created_by = ? OR url_set_by = ? OR secret_set_by = ?) AND state IN (?, ?)`, accountID, keyID, keyID, keyID, WebhookActive, WebhookPaused).Scan(&held)
	if err != nil {
		return 0, err
	}
	if _, err := tx.q.ExecContext(ctx, `UPDATE webhook_endpoints SET key_revoked_at = COALESCE(key_revoked_at, ?),
		updated_at = ?, state = CASE WHEN state = ? THEN ? ELSE state END
		WHERE account_id = ? AND (created_by = ? OR url_set_by = ? OR secret_set_by = ?)`,
		millis(at), millis(at), WebhookActive, WebhookPaused, accountID, keyID, keyID, keyID); err != nil {
		return 0, err
	}
	if held > 0 {
		if err := tx.syncQuotaWatch(ctx, accountID); err != nil {
			return 0, err
		}
	}
	return held, nil
}

// RevokeKeyCLIDevices revokes the still-working terminals of accountID that were approved in a session the key started,
// and returns how many (decision 287). A device made before the key was recorded has no key and stays.
func (tx *Tx) RevokeKeyCLIDevices(ctx context.Context, accountID, keyID string, at time.Time) (int, error) {
	return rowsOf(tx.q.ExecContext(ctx,
		"UPDATE cli_devices SET revoked_at = ? WHERE account_id = ? AND key_id = ? AND revoked_at IS NULL",
		millis(at), accountID, keyID))
}

// DeleteKeyCLIRequests removes the device sign-in requests of accountID that were approved in a session the key started,
// so a terminal that has not polled yet gets no token, and returns how many.
func (tx *Tx) DeleteKeyCLIRequests(ctx context.Context, accountID, keyID string) (int, error) {
	return rowsOf(tx.q.ExecContext(ctx, "DELETE FROM cli_device_requests WHERE account_id = ? AND key_id = ?", accountID, keyID))
}

// DeleteKeyAppPasswords removes the app passwords of accountID that were made in a session the key started, and returns
// how many.
func (tx *Tx) DeleteKeyAppPasswords(ctx context.Context, accountID, keyID string) (int, error) {
	return rowsOf(tx.q.ExecContext(ctx, "DELETE FROM app_passwords WHERE account_id = ? AND key_id = ?", accountID, keyID))
}
