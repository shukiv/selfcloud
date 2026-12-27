// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"errors"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
)

// purgeTrash purges the explicit trash roots that have been in the trash past trash.retention. Each one
// goes in its own transaction, with its usage and an audit entry under the system actor, so an operator
// can see what the retention removed. The batch is bounded: what is left goes in a later pass. The retention is read
// at the start of the pass, so a change to the setting reaches the next pass. A root that cannot be purged is
// logged, counted in failed and passed over, so one bad root, oldest first, does not block the roots after it
// on every pass; only a cancelled context ends the pass early.
func (w *Sweeper) purgeTrash(ctx context.Context, now time.Time) (purged, failed int, err error) {
	due, err := w.st.ExpiredTrash(ctx, now.Add(-w.retention().Trash), trashBatch)
	if err != nil {
		return 0, 0, err
	}
	for _, n := range due {
		if ctx.Err() != nil {
			return purged, failed, ctx.Err()
		}
		err := w.purgeTrashRoot(ctx, n, now)
		switch {
		case err == nil:
			purged++
		case err == store.ErrNotFound:
			// Gone, restored, or trashed again since the listing: nothing to do.
		case ctx.Err() != nil:
			return purged, failed, ctx.Err()
		default:
			w.log.Error("trash purge", "account", n.AccountID, "node", n.ID, "error", err)
			failed++
		}
	}
	return purged, failed, nil
}

// purgeTrashRoot purges one listed trash root if it is still due. The check runs inside the transaction,
// against the row as it is then: a restore between the listing and this transaction takes the item out of
// the trash, and a restore followed by a new trashing puts it back in with a fresh trashed_at, which is
// not yet past the retention. Either way the item is not the sweep's to purge, and ErrNotFound says so. The retention is
// read again here, so a retention raised since the listing keeps an item it no longer makes due.
func (w *Sweeper) purgeTrashRoot(ctx context.Context, n *store.Node, now time.Time) error {
	cutoff := now.Add(-w.retention().Trash)
	return w.st.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Node(ctx, n.AccountID, n.ID)
		if err != nil {
			return err
		}
		if cur.TrashedAt == nil || cur.TrashedAt.After(cutoff) {
			return store.ErrNotFound
		}
		files, bytes, err := tx.PurgeNode(ctx, cur.AccountID, cur.ID)
		if err != nil {
			return err
		}
		return tx.InsertAudit(ctx, &store.AuditEntry{Time: now, AccountID: cur.AccountID, ActorKind: "system",
			Action: "node.purge", Target: cur.ID, Folders: []string{cur.FolderID},
			Details: map[string]any{"kind": cur.Kind, "name": cur.Name, "files": files, "bytes": bytes,
				"trashed_by": cur.TrashedBy, "reason": "retention"}})
	})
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
