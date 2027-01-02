// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"errors"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// purgeTrash resumes interrupted purges before claiming expired roots. Both share the pass limit.
// A failure on one root does not block the rest of the pass.
func (w *Sweeper) purgeTrash(ctx context.Context, now time.Time) (purged, failed int, err error) {
	record := func(accountID, id string, err error) {
		switch {
		case err == nil:
			purged++
		case errors.Is(err, store.ErrNotFound), ctx.Err() != nil:
		default:
			w.log.Error("trash purge", "account", accountID, "node", id, "error", err)
			failed++
		}
	}
	pending, err := w.st.PurgesUnderway(ctx, trashBatch)
	if err != nil {
		return 0, 0, err
	}
	for _, ref := range pending {
		if ctx.Err() != nil {
			return purged, failed, ctx.Err()
		}
		_, err := w.st.PurgeWrites(ctx, ref.AccountID, ref.NodeID, 0)
		record(ref.AccountID, ref.NodeID, err)
	}
	due, err := w.st.ExpiredTrash(ctx, now.Add(-w.retention().Trash), trashBatch-len(pending))
	if err != nil {
		return purged, failed, err
	}
	for _, n := range due {
		if ctx.Err() != nil {
			return purged, failed, ctx.Err()
		}
		record(n.AccountID, n.ID, w.purgeTrashRoot(ctx, n, now))
	}
	return purged, failed, ctx.Err()
}

// purgeTrashRoot purges one listed trash root if it is still due. The check runs inside the transaction,
// against the row as it is then: a restore between the listing and this transaction takes the item out of
// the trash, and a restore followed by a new trashing puts it back in with a fresh trashed_at, which is
// not yet past the retention. Either way the item is not the sweep's to purge, and ErrNotFound says so. The retention is
// read again here, so a retention raised since the listing keeps an item it no longer makes due.
func (w *Sweeper) purgeTrashRoot(ctx context.Context, n *store.Node, now time.Time) error {
	cutoff := now.Add(-w.retention().Trash)
	err := w.st.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Node(ctx, n.AccountID, n.ID)
		if err != nil {
			return err
		}
		if cur.TrashedAt == nil || cur.TrashedAt.After(cutoff) {
			return store.ErrNotFound
		}
		files, bytes, already, err := tx.BeginPurge(ctx, cur.AccountID, cur.ID, "", now)
		if err != nil || already {
			return err
		}
		return tx.InsertAudit(ctx, &store.AuditEntry{Time: now, AccountID: cur.AccountID, ActorKind: "system",
			Action: "node.purge", Target: cur.ID, Folders: []string{cur.FolderID},
			Details: map[string]any{"kind": cur.Kind, "name": cur.Name, "files": files, "bytes": bytes,
				"trashed_by": cur.TrashedBy, "reason": "retention"}})
	})
	if err != nil {
		return err
	}
	_, err = w.st.PurgeWrites(ctx, n.AccountID, n.ID, 0)
	return err
}

// pruneVersions prunes the versions past versions.max_count or versions.max_age on the nodes that have
// them, a bounded batch at a time. Each node's pruning is one transaction with one audit entry under the
// system actor. Kept versions are never pruned.
func (w *Sweeper) pruneVersions(ctx context.Context, now time.Time) (int, error) {
	keep := w.retention()
	var cutoff *time.Time
	if keep.VersionAge > 0 {
		c := now.Add(-keep.VersionAge)
		cutoff = &c
	}
	targets, err := w.st.NodesOverVersionLimits(ctx, keep.VersionCount, cutoff, versionBatch)
	if err != nil {
		return 0, err
	}
	pruned := 0
	for _, t := range targets {
		if ctx.Err() != nil {
			return pruned, ctx.Err()
		}
		var removed int
		var bytes int64
		err := w.st.Write(ctx, func(tx *store.Tx) error {
			// The entry names the node's folder, so one in a personal folder stays private to its user.
			cur, err := tx.Node(ctx, t.AccountID, t.NodeID)
			if errors.Is(err, store.ErrNotFound) {
				return nil // the node went meanwhile, and its versions went with it
			}
			if err != nil {
				return err
			}
			removed, bytes, err = tx.PruneVersions(ctx, t.AccountID, t.NodeID, keep.VersionCount, cutoff)
			if err != nil || removed == 0 {
				return err
			}
			return tx.InsertAudit(ctx, &store.AuditEntry{Time: now, AccountID: t.AccountID, ActorKind: "system",
				Action: "node.versions_pruned", Target: t.NodeID, Folders: []string{cur.FolderID},
				Details: map[string]any{"versions": removed, "bytes": bytes, "reason": "retention"}})
		})
		if err != nil {
			return pruned, err
		}
		pruned += removed
	}
	return pruned, nil
}
