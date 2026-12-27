// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Roles, lowest first. A role includes every role before it: a commenter can do what a viewer can,
// and so on up to a manager. The API spells them in lower case.
const (
	RoleViewer      = "viewer"
	RoleCommenter   = "commenter"
	RoleContributor = "contributor"
	RoleEditor      = "editor"
	RoleManager     = "manager"
)

// Subject kinds for a permission.
const (
	SubjectUser  = "user"
	SubjectGroup = "group"
)

// roleRankSQL maps the role column to its rank, so MAX picks the highest role. The ranks match
// RoleRank; a row with an unknown role ranks 0 and grants nothing.
const roleRankSQL = `CASE %s WHEN 'viewer' THEN 1 WHEN 'commenter' THEN 2 WHEN 'contributor' THEN 3
	WHEN 'editor' THEN 4 WHEN 'manager' THEN 5 ELSE 0 END`

// RoleRank returns how far up the ladder role is: 0 for "" and any unknown role, 1 for viewer up to
// 5 for manager. Compare roles with it, never as strings.
func RoleRank(role string) int {
	switch role {
	case RoleViewer:
		return 1
	case RoleCommenter:
		return 2
	case RoleContributor:
		return 3
	case RoleEditor:
		return 4
	case RoleManager:
		return 5
	}
	return 0
}

// ValidRole reports whether role is one of the five roles.
func ValidRole(role string) bool { return RoleRank(role) > 0 }

// RoleOfRank is the role with the given rank, or "" for 0.
func RoleOfRank(rank int) string {
	for _, r := range []string{RoleViewer, RoleCommenter, RoleContributor, RoleEditor, RoleManager} {
		if RoleRank(r) == rank {
			return r
		}
	}
	return ""
}

// Permission gives a user or a group a role on one node. It reaches the node and everything below
// it. ExpiresAt, when set, ends it: an expired permission grants nothing.
type Permission struct {
	NodeID      string
	AccountID   string
	SubjectKind string // SubjectUser or SubjectGroup
	SubjectID   string
	Role        string
	CreatedAt   time.Time
	CreatedBy   string // the ID of the caller who made or last changed it
	ExpiresAt   *time.Time
}

const permissionCols = "node_id, account_id, subject_kind, subject_id, role, created_at, created_by, expires_at"

func scanPermission(row interface{ Scan(...any) error }) (*Permission, error) {
	var p Permission
	var created int64
	var expires sql.NullInt64
	err := row.Scan(&p.NodeID, &p.AccountID, &p.SubjectKind, &p.SubjectID, &p.Role, &created, &p.CreatedBy, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt = fromMillis(created)
	p.ExpiresAt = fromNullMillis(expires)
	return &p, nil
}

// subjectPredicate matches the permissions of a user: those naming the user, and those naming a
// group the user is in, of the same account. It takes two arguments, the user ID twice, and reads
// permission rows under the alias pm.
const subjectPredicate = `((pm.subject_kind = 'user' AND pm.subject_id = ?)
	OR (pm.subject_kind = 'group' AND pm.subject_id IN (
		SELECT gm.group_id FROM group_members gm JOIN groups g ON g.id = gm.group_id
		WHERE gm.user_id = ? AND g.account_id = pm.account_id)))`

// liveClause keeps the permissions that have not expired. It takes the current time in Unix
// milliseconds.
const liveClause = `(pm.expires_at IS NULL OR pm.expires_at > ?)`

// effectiveRank is the highest rank a user holds on a node through permissions and, when links is set,
// through organisation links it has opened: the max over the node and each of its ancestors, root
// included. Nodes have no stored path, so the ancestors come from a recursive walk up parent_id.
// Implicit rules (owner and manager of a personal folder) are not here; the access code adds them.
// A link counts only while linkLiveSQL holds (share_links.go).
func effectiveRank(ctx context.Context, q querier, accountID, nodeID, userID string, links bool) (int, error) {
	if userID == "" {
		return 0, nil
	}
	// The arguments follow the order of the placeholders in the query text.
	args := []any{accountID, nodeID, accountID, accountID, userID, userID, nowMillis()}
	branch := ""
	if links {
		branch = ` UNION ALL SELECT sl.role AS role FROM chain c
			JOIN share_links sl ON sl.node_id = c.id AND sl.account_id = ?
			JOIN share_link_visits v ON v.link_id = sl.id AND v.user_id = ?
			JOIN nodes ln ON ln.id = sl.node_id JOIN folders lf ON lf.id = ln.folder_id
			WHERE ` + linkLiveSQL
		args = append(args, accountID, userID, nowMillis())
	}
	var rank int
	err := q.QueryRowContext(ctx, `WITH RECURSIVE chain(id, parent) AS (
			SELECT id, parent_id FROM nodes WHERE account_id = ? AND id = ?
			UNION ALL
			SELECT p.id, p.parent_id FROM nodes p JOIN chain c ON p.id = c.parent WHERE p.account_id = ?
		)
		SELECT COALESCE(MAX(`+fmt.Sprintf(roleRankSQL, "src.role")+`), 0) FROM (
			SELECT pm.role AS role FROM chain c JOIN permissions pm ON pm.node_id = c.id AND pm.account_id = ?
			WHERE `+subjectPredicate+` AND `+liveClause+branch+`
		) src`, args...).Scan(&rank)
	return rank, err
}

// nowMillis is the current time in the form the expiry column stores.
func nowMillis() int64 { return time.Now().UnixMilli() }

// EffectiveRank returns the rank of the highest role userID holds on nodeID of accountID, through
// permissions and organisation links it has opened, along its ancestry; 0 for none. Read with the store,
// outside a transaction.
func (s *Store) EffectiveRank(ctx context.Context, accountID, nodeID, userID string) (int, error) {
	return effectiveRank(ctx, s.r, accountID, nodeID, userID, true)
}

// PermissionRank is Store.EffectiveRank without organisation links: only permissions, direct or through a
// group, count. Sharing and deciding use it, since a link never gives those.
func (s *Store) PermissionRank(ctx context.Context, accountID, nodeID, userID string) (int, error) {
	return effectiveRank(ctx, s.r, accountID, nodeID, userID, false)
}

// EffectiveRank is Store.EffectiveRank read inside the transaction, so a check made there sees the
// permissions, links and group memberships as they are then.
func (tx *Tx) EffectiveRank(ctx context.Context, accountID, nodeID, userID string) (int, error) {
	return effectiveRank(ctx, tx.q, accountID, nodeID, userID, true)
}

// PermissionRank is EffectiveRank without share links: only the permissions a user holds, directly or
// through a group, count. Members-only checks use it, since a member is one who holds a permission.
func (tx *Tx) PermissionRank(ctx context.Context, accountID, nodeID, userID string) (int, error) {
	return effectiveRank(ctx, tx.q, accountID, nodeID, userID, false)
}

// IsWithin reports whether node id of accountID is ancestor itself or lies below it. It is the
// store's read, outside a transaction.
func (s *Store) IsWithin(ctx context.Context, accountID, id, ancestor string) (bool, error) {
	return isWithin(ctx, s.r, accountID, id, ancestor)
}

// ChildRanks returns, for the children of parentID that hold a permission or an organisation link the
// user has opened, the rank of the highest of those held by userID on each, direct or through a group.
// Children without one are absent. A listing takes it once for the whole directory, then takes the
// parent's rank against each child's own.
func (s *Store) ChildRanks(ctx context.Context, accountID, parentID, userID string) (map[string]int, error) {
	if userID == "" {
		return map[string]int{}, nil
	}
	// Arguments follow the placeholders in the query text: the permissions branch, then the links branch.
	rows, err := s.r.QueryContext(ctx, `SELECT src.node_id, MAX(`+fmt.Sprintf(roleRankSQL, "src.role")+`)
		FROM (
			SELECT pm.node_id AS node_id, pm.role AS role FROM permissions pm JOIN nodes c ON c.id = pm.node_id
			WHERE c.account_id = ? AND c.parent_id = ? AND `+subjectPredicate+` AND `+liveClause+`
			UNION ALL
			SELECT sl.node_id AS node_id, sl.role AS role FROM share_links sl
			JOIN nodes ln ON ln.id = sl.node_id
			JOIN folders lf ON lf.id = ln.folder_id
			JOIN share_link_visits v ON v.link_id = sl.id AND v.user_id = ?
			WHERE sl.account_id = ? AND ln.parent_id = ? AND `+linkLiveSQL+`
		) src
		GROUP BY src.node_id`,
		accountID, parentID, userID, userID, nowMillis(),
		userID, accountID, parentID, nowMillis())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var rank int
		if err := rows.Scan(&id, &rank); err != nil {
			return nil, err
		}
		out[id] = rank
	}
	return out, rows.Err()
}

// ChainPermissions lists the live permissions on nodeID and on each of its ancestors, the node's own
// first and the root last. The caller tells direct from inherited by comparing NodeID. With userID
// set, only the permissions that user holds, directly or through a group, are listed.
func (s *Store) ChainPermissions(ctx context.Context, accountID, nodeID, userID string) ([]*Permission, error) {
	cond := ""
	args := []any{accountID, nodeID, accountID, accountID, nowMillis()}
	if userID != "" {
		cond = " AND " + subjectPredicate
		args = append(args, userID, userID)
	}
	rows, err := s.r.QueryContext(ctx, `WITH RECURSIVE chain(id, parent, depth) AS (
			SELECT id, parent_id, 0 FROM nodes WHERE account_id = ? AND id = ?
			UNION ALL
			SELECT p.id, p.parent_id, c.depth + 1 FROM nodes p JOIN chain c ON p.id = c.parent WHERE p.account_id = ?
		)
		SELECT `+prefixed("pm.", permissionCols)+` FROM chain c
		JOIN permissions pm ON pm.node_id = c.id AND pm.account_id = ?
		WHERE (pm.expires_at IS NULL OR pm.expires_at > ?)`+cond+`
		ORDER BY c.depth, pm.subject_kind, pm.subject_id`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Permission
	for rows.Next() {
		p, err := scanPermission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// prefixed puts the table alias in front of each column of a comma-separated column list.
func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, c := range parts {
		parts[i] = alias + c
	}
	return strings.Join(parts, ", ")
}

// SetPermission creates the permission or replaces its role, expiry and last changer; the time it
// was first given stays. The caller checks the subject and the role first.
func (tx *Tx) SetPermission(ctx context.Context, p *Permission) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO permissions (`+permissionCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id, subject_kind, subject_id) DO UPDATE SET role = excluded.role,
			expires_at = excluded.expires_at, created_by = excluded.created_by`,
		p.NodeID, p.AccountID, p.SubjectKind, p.SubjectID, p.Role, millis(p.CreatedAt), p.CreatedBy,
		nullMillis(p.ExpiresAt))
	return err
}

// DeletePermission removes one permission. It returns ErrNotFound if there is none.
func (tx *Tx) DeletePermission(ctx context.Context, nodeID, subjectKind, subjectID string) error {
	return rowsAffected(tx.q.ExecContext(ctx,
		"DELETE FROM permissions WHERE node_id = ? AND subject_kind = ? AND subject_id = ?",
		nodeID, subjectKind, subjectID))
}

// DeleteUserTeamPermissions removes the permissions a user holds on nodes of team spaces, and returns
// how many. A user who stops being a member loses these, the shares the grants routes made. Its
// permissions on personal folders are kept, since a share there is the owner's own choice.
func (tx *Tx) DeleteUserTeamPermissions(ctx context.Context, accountID, userID string) (int64, error) {
	res, err := tx.q.ExecContext(ctx, `DELETE FROM permissions WHERE account_id = ? AND subject_kind = 'user'
		AND subject_id = ? AND node_id IN (SELECT n.id FROM nodes n JOIN folders f ON f.id = n.folder_id
			WHERE f.kind = 'team')`, accountID, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteSubjectPermissions removes every permission of one subject in accountID and returns how
// many. A user or group is deleted with its permissions, since subject_id is not a foreign key.
func (tx *Tx) DeleteSubjectPermissions(ctx context.Context, accountID, subjectKind, subjectID string) (int64, error) {
	res, err := tx.q.ExecContext(ctx,
		"DELETE FROM permissions WHERE account_id = ? AND subject_kind = ? AND subject_id = ?",
		accountID, subjectKind, subjectID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RootGrant is a user's permission on the root of a team space, seen through the grants routes.
type RootGrant struct {
	FolderID  string
	UserID    string
	Role      string
	CreatedAt time.Time
	CreatedBy string
}

// UserRootGrants lists the permissions a user holds on the roots of team spaces in accountID, oldest
// first, with the folder each one is on. It backs the grants routes, which show a root permission as
// a grant. A personal folder is never listed, since grants never applied to one.
func (s *Store) UserRootGrants(ctx context.Context, accountID, userID string) ([]RootGrant, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT n.folder_id, pm.subject_id, pm.role, pm.created_at, pm.created_by
		FROM permissions pm JOIN nodes n ON n.id = pm.node_id JOIN folders f ON f.id = n.folder_id
		WHERE pm.account_id = ? AND n.parent_id IS NULL AND f.kind = 'team'
		AND pm.subject_kind = 'user' AND pm.subject_id = ?
		AND (pm.expires_at IS NULL OR pm.expires_at > ?)
		ORDER BY pm.created_at, n.folder_id`, accountID, userID, nowMillis())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RootGrant
	for rows.Next() {
		var g RootGrant
		var created int64
		if err := rows.Scan(&g.FolderID, &g.UserID, &g.Role, &created, &g.CreatedBy); err != nil {
			return nil, err
		}
		g.CreatedAt = fromMillis(created)
		out = append(out, g)
	}
	return out, rows.Err()
}

// NodePermissions lists the live permissions held directly on one node, oldest first.
func (s *Store) NodePermissions(ctx context.Context, accountID, nodeID string) ([]*Permission, error) {
	return s.queryPermissions(ctx, "SELECT "+permissionCols+" FROM permissions WHERE account_id = ? AND node_id = ? "+
		"AND (expires_at IS NULL OR expires_at > ?) ORDER BY created_at, subject_kind, subject_id",
		accountID, nodeID, nowMillis())
}

func (s *Store) queryPermissions(ctx context.Context, query string, args ...any) ([]*Permission, error) {
	rows, err := s.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Permission
	for rows.Next() {
		p, err := scanPermission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SharedNode is a node that carries a permission for a user, directly or through a group, with the
// highest rank of those permissions on it. SharedAt is set in every order: the later of the permission's creation
// (the newest of the live ones, for a node granted more than once) and the user's visit to an organisation link on
// the node.
type SharedNode struct {
	NodeID   string
	Rank     int
	SharedAt time.Time
}

// SharedNodes lists the nodes of accountID that userID holds a permission on, or has opened an
// organisation link to, one page at a time, with the cursor of the next page. See SharedNodesPage for what it
// leaves out and the order.
func (s *Store) SharedNodes(ctx context.Context, accountID, userID string, owner, byRecent bool, p Page) ([]SharedNode, string, error) {
	rows, err := s.SharedNodesPage(ctx, accountID, userID, owner, byRecent, ListFilter{}, Page{Limit: p.Limit + 1, Cursor: p.Cursor})
	if err != nil {
		return nil, "", err
	}
	if len(rows) <= p.Limit {
		return rows, "", nil
	}
	rows = rows[:p.Limit]
	return rows, SharedCursorOf(rows[p.Limit-1], byRecent, ListFilter{}), nil
}

// SharedCursorOf is the cursor that continues a shared list after sn, in the order byRecent says. It carries the filter's
// tag (decision 110).
func SharedCursorOf(sn SharedNode, byRecent bool, f ListFilter) string {
	if byRecent {
		return encodeFilteredCursor(f, strconv.FormatInt(millis(sn.SharedAt), 10), sn.NodeID)
	}
	return encodeFilteredCursor(f, sn.NodeID)
}

// SharedNodesPage lists up to p.Limit of the nodes of accountID that userID holds a permission on, or has opened an
// organisation link to, after the cursor if one is given. It leaves out the user's own personal
// folder, the team spaces a user reaches at the root (every team space when owner is set), and any node
// whose folder root the user reaches through a permission of its own. Those nodes are reached already,
// so listing them again would only repeat them. A link the user has opened under the root of such a node
// is still listed here, though reached already; the list then repeats it, and nothing is granted twice.
//
// The order is node ID, with the node ID as cursor. With byRecent the order is the time each node was shared
// with the user (SharedAt), newest first, and the cursor is that time and the node ID.
//
// It never narrows by the filter f: a filter is the node's, and a node the caller cannot reach must not take part in it,
// so the caller reaches first and then applies f.Match (see StarsPage). f only binds the cursor to the filter it was
// made under (SharedCursorOf).
func (s *Store) SharedNodesPage(ctx context.Context, accountID, userID string, owner, byRecent bool, f ListFilter, p Page) ([]SharedNode, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	where := []string{"n.account_id = ?",
		"NOT (f.kind = 'personal' AND f.owner_user_id = ?)",
		`NOT EXISTS (SELECT 1 FROM permissions rp JOIN nodes rn ON rn.id = rp.node_id
			WHERE rn.folder_id = n.folder_id AND rn.parent_id IS NULL AND rp.account_id = n.account_id
			AND ((rp.subject_kind = 'user' AND rp.subject_id = ?)
				OR (rp.subject_kind = 'group' AND rp.subject_id IN (
					SELECT gm.group_id FROM group_members gm JOIN groups g ON g.id = gm.group_id
					WHERE gm.user_id = ? AND g.account_id = n.account_id)))
			AND (rp.expires_at IS NULL OR rp.expires_at > ?))`}
	// The arguments follow the placeholders in the query text: the permissions branch (account, then
	// the subject twice and the time), the links branch (user, account, time), then the outer filters
	// (account, owner, the root-reach subject twice, the time).
	now := nowMillis()
	args := []any{accountID, userID, userID, now,
		userID, accountID, now,
		accountID, userID, userID, userID, now}
	if owner {
		where = append(where, "f.kind <> 'team'")
	}
	// The shared time is the permission's creation or the visit, whichever is later, for each branch.
	atPerm, atLink := "pm.created_at AS at", "v.visited_at AS at"
	var cursorCond, order string
	var having []string
	if p.Cursor != "" {
		// The recent order's cursor is the shared time and the node ID; the default order's is the node ID alone.
		if byRecent {
			parts, err := decodeFilteredCursor(p.Cursor, 2, f)
			if err != nil {
				return nil, err
			}
			at, err := strconv.ParseInt(parts[0], 10, 64)
			if err != nil {
				return nil, ErrBadCursor
			}
			having = append(having, "(MAX(src.at) < ? OR (MAX(src.at) = ? AND src.node_id < ?))")
			args = append(args, at, at, parts[1])
		} else {
			parts, err := decodeFilteredCursor(p.Cursor, 1, f)
			if err != nil {
				return nil, err
			}
			where = append(where, "src.node_id > ?")
			args = append(args, parts[0])
		}
	}
	if byRecent {
		order = "ORDER BY MAX(src.at) DESC, src.node_id DESC"
	} else {
		order = "ORDER BY src.node_id"
	}
	cursorCond = ""
	if len(having) > 0 {
		cursorCond = " HAVING " + strings.Join(having, " AND ")
	}
	args = append(args, p.Limit)
	rows, err := s.r.QueryContext(ctx, `SELECT src.node_id, MAX(`+fmt.Sprintf(roleRankSQL, "src.role")+`), MAX(src.at)
		FROM (
			SELECT pm.node_id AS node_id, pm.role AS role, `+atPerm+` FROM permissions pm
			WHERE pm.account_id = ? AND `+subjectPredicate+` AND `+liveClause+`
			UNION ALL
			SELECT sl.node_id AS node_id, sl.role AS role, `+atLink+` FROM share_links sl
			JOIN nodes ln ON ln.id = sl.node_id
			JOIN folders lf ON lf.id = ln.folder_id
			JOIN share_link_visits v ON v.link_id = sl.id AND v.user_id = ?
			WHERE sl.account_id = ? AND `+linkLiveSQL+`
		) src
		JOIN nodes n ON n.id = src.node_id
		JOIN folders f ON f.id = n.folder_id
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY src.node_id`+cursorCond+` `+order+` LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedNode
	for rows.Next() {
		var sn SharedNode
		var at int64
		if err := rows.Scan(&sn.NodeID, &sn.Rank, &at); err != nil {
			return nil, err
		}
		sn.SharedAt = fromMillis(at)
		out = append(out, sn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// NodesByID returns the nodes of accountID with the given IDs, keyed by ID. An ID that names no node of the
// account has no entry. One query reads the whole list.
func (s *Store) NodesByID(ctx context.Context, accountID string, ids []string) (map[string]*Node, error) {
	out := make(map[string]*Node, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	marks := make([]string, len(ids))
	args := []any{accountID}
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	rows, err := s.r.QueryContext(ctx, nodeSelect+" WHERE n.account_id = ? AND n.id IN ("+
		strings.Join(marks, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out[n.ID] = n
	}
	return out, rows.Err()
}
