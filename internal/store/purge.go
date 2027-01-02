// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const defaultPurgeWriteBudget = 800 * time.Millisecond

// PurgeRef identifies a trash root whose deletion has begun.
type PurgeRef struct{ AccountID, NodeID string }

// PurgesUnderway lists the oldest unfinished purges first.
func (s *Store) PurgesUnderway(ctx context.Context, limit int) ([]PurgeRef, error) {
	rows, err := s.r.QueryContext(ctx, "SELECT account_id, node_id FROM purges ORDER BY started_at, node_id LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []PurgeRef
	for rows.Next() {
		var r PurgeRef
		if err := rows.Scan(&r.AccountID, &r.NodeID); err != nil {
			return nil, err
		}
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

// Purging reports whether a trash root has been claimed for deletion.
func (tx *Tx) Purging(ctx context.Context, accountID, id string) (bool, error) {
	return purging(ctx, tx.q, accountID, id)
}

// Purging reads the same mark outside a transaction.
func (s *Store) Purging(ctx context.Context, accountID, id string) (bool, error) {
	return purging(ctx, s.r, accountID, id)
}

func purging(ctx context.Context, q querier, accountID, id string) (bool, error) {
	var active bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM purges WHERE account_id = ? AND node_id = ?)", accountID, id).Scan(&active)
	return active, err
}

const purgeTree = `WITH RECURSIVE sub(nid, depth) AS (
	SELECT id, 0 FROM nodes WHERE account_id = ? AND id = ?
	UNION ALL
	SELECT c.id, s.depth + 1 FROM nodes c JOIN sub s ON c.parent_id = s.nid WHERE c.account_id = ?
) `

// BeginPurge closes the subtree to writers and returns the totals for the first caller's audit entry.
func (tx *Tx) BeginPurge(ctx context.Context, accountID, id, by string, at time.Time) (files, bytes int64, already bool, err error) {
	n, err := tx.Node(ctx, accountID, id)
	if err != nil {
		return 0, 0, false, err
	}
	already, err = tx.Purging(ctx, accountID, id)
	if err != nil || already {
		return 0, 0, already, err
	}
	if err := tx.guardNode(ctx, accountID, id, ""); err != nil {
		return 0, 0, false, err
	}
	if err := tx.EndImportsAt(ctx, accountID, "", id); err != nil {
		return 0, 0, false, err
	}
	if n.TrashedAt == nil {
		if err := tx.TrashNode(ctx, accountID, id, by, at); err != nil {
			return 0, 0, false, err
		}
	}
	c, err := tx.SubtreeUsage(ctx, accountID, id)
	if err != nil {
		return 0, 0, false, err
	}
	if _, err := tx.q.ExecContext(ctx, purgeTree+`DELETE FROM uploads WHERE account_id = ? AND parent_id IN (SELECT nid FROM sub)`, accountID, id, accountID, accountID); err != nil {
		return 0, 0, false, err
	}
	if err := tx.AdjustUsage(ctx, accountID, n.FolderID, UsageChange{Reserved: -c.Reserved}); err != nil {
		return 0, 0, false, err
	}
	// A nested trash root may already have its own purge in progress.
	if _, err := tx.q.ExecContext(ctx, purgeTree+`INSERT INTO purges (node_id, account_id, started_at)
	SELECT n.id, n.account_id, ? FROM sub JOIN nodes n ON n.id = sub.nid
	WHERE n.trashed_at IS NOT NULL ON CONFLICT(node_id) DO NOTHING`, accountID, id, accountID, millis(at)); err != nil {
		return 0, 0, false, err
	}
	return c.Files, c.Bytes, false, nil
}

// PurgeWrites deletes a claimed root in separate transactions. Zero maxWrites runs to completion.
func (s *Store) PurgeWrites(ctx context.Context, accountID, id string, maxWrites int) (bool, error) {
	budget := s.purgeBudget
	if budget == 0 {
		budget = defaultPurgeWriteBudget
	}
	size := 16
	for i := 0; maxWrites == 0 || i < maxWrites; i++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		start := time.Now()
		var done bool
		err := s.Write(ctx, func(tx *Tx) error {
			var err error
			done, err = tx.purgeBatch(ctx, accountID, id, &size, budget)
			return err
		})
		if err != nil {
			return false, fmt.Errorf("purge nodes: %w", err)
		}
		if s.purgeWriteDone != nil {
			s.purgeWriteDone(time.Since(start))
		}
		if done {
			return true, nil
		}
	}
	return false, nil
}

type purgeNode struct {
	id    string
	depth int
}

// purgeBatch reads the remaining tree once per transaction. A concurrent runner may have finished it.
func (tx *Tx) purgeBatch(ctx context.Context, accountID, id string, size *int, budget time.Duration) (bool, error) {
	start := time.Now()
	folder, err := tx.NodeFolder(ctx, accountID, id)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	active, err := tx.Purging(ctx, accountID, id)
	if err != nil {
		return false, err
	}
	if !active {
		return false, fmt.Errorf("node %s has no purge in progress", id)
	}
	rows, err := tx.q.QueryContext(ctx, purgeTree+"SELECT nid, depth FROM sub ORDER BY depth DESC", accountID, id, accountID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var nodes []purgeNode
	for rows.Next() {
		var n purgeNode
		if err := rows.Scan(&n.id, &n.depth); err != nil {
			return false, err
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for len(nodes) > 0 {
		chunkStart := time.Now()
		count := min(len(nodes), *size)
		if err := tx.purgeChunk(ctx, accountID, folder, nodes[:count]); err != nil {
			return false, err
		}
		nodes = nodes[count:]
		elapsed := time.Since(chunkStart)
		switch {
		case elapsed < 100*time.Millisecond:
			*size = min(512, *size*2)
		case elapsed > 250*time.Millisecond:
			*size = max(1, *size/2)
		}
		if budget > 0 && time.Since(start)+elapsed > budget {
			break
		}
	}
	return len(nodes) == 0, nil
}

func (tx *Tx) purgeChunk(ctx context.Context, accountID, folder string, nodes []purgeNode) error {
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		ids[i] = n.id
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	list := string(data)
	const searchRows = `SELECT id FROM search_names WHERE node_id IN (SELECT value FROM json_each(?))`
	if _, err := tx.q.ExecContext(ctx, "DELETE FROM search_words WHERE rowid IN ("+searchRows+")", list); err != nil {
		return err
	}
	if _, err := tx.q.ExecContext(ctx, "DELETE FROM search_trigram WHERE rowid IN ("+searchRows+")", list); err != nil {
		return err
	}
	// search_names goes by cascade. Collect blob IDs and usage before versions go too.
	blobs, err := tx.textBlobsOf(ctx, accountID, "n.id IN (SELECT value FROM json_each(?))", list)
	if err != nil {
		return err
	}
	var c UsageChange
	err = tx.q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) +
		(SELECT COALESCE(SUM(size), 0) FROM versions WHERE node_id IN (SELECT value FROM json_each(?)))
		FROM nodes WHERE kind = 'file' AND id IN (SELECT value FROM json_each(?))`, list, list).Scan(&c.Files, &c.Bytes)
	if err != nil {
		return err
	}
	for first := 0; first < len(nodes); {
		end := first + 1
		for end < len(nodes) && nodes[end].depth == nodes[first].depth {
			end++
		}
		level := data
		if end-first != len(nodes) {
			level, err = json.Marshal(ids[first:end])
			if err != nil {
				return err
			}
		}
		res, err := tx.q.ExecContext(ctx, `DELETE FROM nodes WHERE account_id = ? AND id IN (SELECT value FROM json_each(?))
			AND NOT EXISTS (SELECT 1 FROM nodes child WHERE child.parent_id = nodes.id)`, accountID, string(level))
		if err != nil {
			return err
		}
		deleted, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if deleted != int64(end-first) {
			return fmt.Errorf("purge depth %d: deleted %d of %d nodes", nodes[first].depth, deleted, end-first)
		}
		first = end
	}
	if err := tx.dropTextIfUnused(ctx, accountID, blobs...); err != nil {
		return err
	}
	if err := tx.AdjustUsage(ctx, accountID, folder, UsageChange{Files: -c.Files, Bytes: -c.Bytes}); err != nil {
		return err
	}
	// Opening a savepoint flushes pending full-text deletes. Charge that time to this chunk.
	if _, err := tx.q.ExecContext(ctx, "SAVEPOINT purge_flush"); err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, "RELEASE purge_flush")
	return err
}
