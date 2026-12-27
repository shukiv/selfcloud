// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// pruneMembersOnly removes the permissions below the root of a members-only team space whose subject no longer holds a
// permission on the root, the rule checkMembersOnly applies when a permission is written. A write that ends a person's
// membership (a root grant removed, a user out of a group, a group deleted, the setting switched on) calls it in its own
// transaction. folderID names one space of accountID; "" means every members-only space of the account. Each removal
// has a "node.sharing_removed" audit entry with the reason "members_only", filed under the node's space. It returns how
// many rows it removed.
func (s *Server) pruneMembersOnly(ctx context.Context, tx *store.Tx, r *http.Request, accountID, folderID string) (int, error) {
	rows, err := tx.MembersOnlyViolations(ctx, store.MembersOnlyScope{AccountID: accountID, FolderID: folderID}, time.Now(), 0)
	if err != nil {
		return 0, err
	}
	for _, pm := range rows {
		if err := tx.DeletePermission(ctx, pm.NodeID, pm.SubjectKind, pm.SubjectID); err != nil {
			return 0, err
		}
		if err := tx.InsertAudit(ctx, s.auditEntry(r, accountID, "node.sharing_removed", pm.NodeID,
			map[string]any{"kind": "permission", "folder_id": pm.FolderID, "node_id": pm.NodeID,
				"subject_kind": pm.SubjectKind, "subject_id": pm.SubjectID, "role": pm.Role,
				"reason": "members_only"}, pm.FolderID)); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}
