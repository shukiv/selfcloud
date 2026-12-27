// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// membersOnlyBatch is how many permission rows one pass removes at most, so a large backlog is cleared over passes
// and never holds the write lock for long.
const membersOnlyBatch = 200

// pruneMembersOnly removes the permissions below the root of a members-only team space whose subject holds no live
// permission on the root. The request routes that end a membership prune at once; this pass covers a root permission
// that expires, which writes nothing, and rows that broke the rule before the routes pruned. It returns how many rows
// it removed and how many it failed on. Each row goes in its own transaction, which reads the row again, so a subject
// given a root permission after the listing keeps the row. A failed row is logged and passed over; only a cancelled
// context stops the pass.
func (w *Sweeper) pruneMembersOnly(ctx context.Context, now time.Time) (removed, failed int, err error) {
	rows, err := w.st.MembersOnlyViolations(ctx, store.MembersOnlyScope{}, now, membersOnlyBatch)
	if err != nil {
		return 0, 0, err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return removed, failed, ctx.Err()
		}
		switch err := w.pruneMembersOnlyRow(ctx, row, now); {
		case err == nil:
			removed++
		case err == store.ErrNotFound:
			// Gone, or the subject is a member again since the listing: nothing to do.
		default:
			w.log.Error("members-only prune", "error", err)
			failed++
		}
	}
	return removed, failed, nil
}

// pruneMembersOnlyRow removes one listed row if it still breaks the rule. The check runs inside the transaction, against
// the rows as they are then, and ErrNotFound says the row is not the sweep's to remove.
func (w *Sweeper) pruneMembersOnlyRow(ctx context.Context, row *store.MembersOnlyRow, now time.Time) error {
	return w.st.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.MembersOnlyViolations(ctx, store.MembersOnlyScope{AccountID: row.AccountID, FolderID: row.FolderID,
			NodeID: row.NodeID, SubjectKind: row.SubjectKind, SubjectID: row.SubjectID}, now, 1)
		if err != nil {
			return err
		}
		if len(cur) == 0 {
			return store.ErrNotFound
		}
		if err := tx.DeletePermission(ctx, row.NodeID, row.SubjectKind, row.SubjectID); err != nil {
			return err
		}
		return tx.InsertAudit(ctx, &store.AuditEntry{Time: now, AccountID: row.AccountID, ActorKind: "system",
			Action: "node.sharing_removed", Target: row.NodeID, Folders: []string{row.FolderID},
			Details: map[string]any{"kind": "permission", "folder_id": row.FolderID, "node_id": row.NodeID,
				"subject_kind": row.SubjectKind, "subject_id": row.SubjectID, "role": row.Role, "reason": "members_only"}})
	})
}
