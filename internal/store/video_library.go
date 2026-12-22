// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import "context"

// NodeLineage is a node's own name with up to two live folder names above it. ParentID and ParentName, and then
// GrandparentID and GrandparentName, are "" when there is no such folder.
type NodeLineage struct {
	ID, Name                       string
	ParentID, ParentName           string
	GrandparentID, GrandparentName string
}

// NodeLineageIn reads the lineage of the nodes of accountID with the given IDs, keyed by ID. An ID that is not a node
// of the account has no entry.
func NodeLineageIn(ctx context.Context, q Querier, accountID string, ids []string) (map[string]NodeLineage, error) {
	out := make(map[string]NodeLineage, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, accountID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx, `SELECT n.id, n.name, COALESCE(n.parent_id,''), COALESCE(p.name,''),
			COALESCE(p.parent_id,''), COALESCE(g.name,'')
		FROM nodes n
		LEFT JOIN nodes p ON p.id = n.parent_id AND p.account_id = n.account_id
		LEFT JOIN nodes g ON g.id = p.parent_id AND g.account_id = n.account_id
		WHERE n.account_id = ? AND n.id IN (`+inList(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l NodeLineage
		if err := rows.Scan(&l.ID, &l.Name, &l.ParentID, &l.ParentName, &l.GrandparentID, &l.GrandparentName); err != nil {
			return nil, err
		}
		out[l.ID] = l
	}
	return out, rows.Err()
}

// PosterImage is one direct child image of a folder: its ID, parent node ID and name.
type PosterImage struct {
	ID, ParentID, Name string
}

// PosterImagesIn reads, for each folder node ID, its direct child files that are not trashed and whose name is
// poster, folder or cover with a .jpg, .jpeg or .png extension, whatever the case. One query reads them all.
func PosterImagesIn(ctx context.Context, q Querier, accountID string, folderIDs []string) (map[string][]PosterImage, error) {
	out := make(map[string][]PosterImage, len(folderIDs))
	if len(folderIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(folderIDs)+1)
	args = append(args, accountID)
	for _, id := range folderIDs {
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx, `SELECT n.id, n.parent_id, n.name FROM nodes n
		WHERE n.account_id = ? AND n.kind = 'file' AND n.trashed_at IS NULL
			AND n.parent_id IN (`+inList(len(folderIDs))+`)
			AND lower(n.name) IN ('poster.jpg','poster.jpeg','poster.png','folder.jpg','folder.jpeg','folder.png',
				'cover.jpg','cover.jpeg','cover.png')`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PosterImage
		if err := rows.Scan(&p.ID, &p.ParentID, &p.Name); err != nil {
			return nil, err
		}
		out[p.ParentID] = append(out[p.ParentID], p)
	}
	return out, rows.Err()
}
