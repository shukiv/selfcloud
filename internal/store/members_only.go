// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// MembersOnlyRow is a live permission below the root of a members-only team space whose subject holds no live
// permission on that root: the rule of the members_only setting (docs/design.md) no longer holds for it.
type MembersOnlyRow struct {
	Permission
	FolderID string // the team space the node is in
}

// MembersOnlyScope narrows a members-only check. Zero fields mean no narrowing.
type MembersOnlyScope struct {
	AccountID string // one account; empty means every account
	FolderID  string // one space of AccountID; empty means every members-only space
	// The three fields below pick one permission row, for a re-check of a row a listing named.
	NodeID, SubjectKind, SubjectID string
}

// membersOnlyRows runs the selector. A user is a member when the user or one of the user's groups holds a live
// permission on the root, a group when the group itself does: the rule checkMembersOnly applies when a permission is
// written. A limit of zero or less returns every row.
func membersOnlyRows(ctx context.Context, q Querier, sc MembersOnlyScope, now time.Time, limit int) ([]*MembersOnlyRow, error) {
	query, args := membersOnlySQL(sc, now, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*MembersOnlyRow
	for rows.Next() {
		var p Permission
		var created int64
		var expires sql.NullInt64
		var row MembersOnlyRow
		if err := rows.Scan(&p.NodeID, &p.AccountID, &p.SubjectKind, &p.SubjectID, &p.Role, &created, &p.CreatedBy,
			&expires, &row.FolderID); err != nil {
			return nil, err
		}
		p.CreatedAt = fromMillis(created)
		p.ExpiresAt = fromNullMillis(expires)
		row.Permission = p
		out = append(out, &row)
	}
	return out, rows.Err()
}

// membersOnlySQL builds the selector's statement and its arguments. Only fixed text is joined; every value is bound.
func membersOnlySQL(sc MembersOnlyScope, now time.Time, limit int) (string, []any) {
	nowMs := millis(now)
	var where strings.Builder
	args := []any{nowMs} // the live check on the row below the root comes first in the text
	add := func(cond string, v string) {
		where.WriteString(cond)
		args = append(args, v)
	}
	if sc.AccountID != "" {
		add(" AND pm.account_id = ?", sc.AccountID)
	}
	if sc.FolderID != "" {
		add(" AND n.folder_id = ?", sc.FolderID)
	}
	if sc.NodeID != "" {
		add(" AND pm.node_id = ?", sc.NodeID)
		add(" AND pm.subject_kind = ?", sc.SubjectKind)
		add(" AND pm.subject_id = ?", sc.SubjectID)
	}
	args = append(args, nowMs)
	lim := ""
	if limit > 0 {
		lim = " LIMIT ?"
	}
	// CROSS JOIN keeps SQLite's join order: it scans permissions, which are far fewer than the nodes of a space, and
	// the primary key order of permissions makes the sort unnecessary.
	query := `SELECT ` + prefixed("pm.", permissionCols) + `, n.folder_id FROM permissions pm
		CROSS JOIN nodes n ON n.id = pm.node_id AND n.parent_id IS NOT NULL
		CROSS JOIN folders f ON f.id = n.folder_id AND f.members_only = 1
		CROSS JOIN nodes r ON r.account_id = n.account_id AND r.folder_id = n.folder_id AND r.parent_id IS NULL
		WHERE (pm.expires_at IS NULL OR pm.expires_at > ?)` + where.String() + `
		AND NOT EXISTS (SELECT 1 FROM permissions rp WHERE rp.node_id = r.id
			AND (rp.expires_at IS NULL OR rp.expires_at > ?)
			AND ((rp.subject_kind = pm.subject_kind AND rp.subject_id = pm.subject_id)
				OR (pm.subject_kind = 'user' AND rp.subject_kind = 'group'
					AND rp.subject_id IN (SELECT gm.group_id FROM group_members gm WHERE gm.user_id = pm.subject_id))))
		ORDER BY pm.node_id, pm.subject_kind, pm.subject_id` + lim
	if limit > 0 {
		args = append(args, limit)
	}
	return query, args
}

// MembersOnlyViolations lists, at most limit rows (zero or less: all), the live permissions below the root of a
// members-only space whose subject holds no live permission on the root.
func (s *Store) MembersOnlyViolations(ctx context.Context, sc MembersOnlyScope, now time.Time, limit int) ([]*MembersOnlyRow, error) {
	return membersOnlyRows(ctx, s.r, sc, now, limit)
}

// MembersOnlyViolations is Store.MembersOnlyViolations inside the transaction.
func (tx *Tx) MembersOnlyViolations(ctx context.Context, sc MembersOnlyScope, now time.Time, limit int) ([]*MembersOnlyRow, error) {
	return membersOnlyRows(ctx, tx.q, sc, now, limit)
}
