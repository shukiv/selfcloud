// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// handleTransferOwnership gives a file or folder to another active user of the same account. Only the
// node's owner, or an account key, may transfer it, and the caller needs editor on the node, as a move
// does.
//
// In a personal folder the item moves, with its subtree and direct permissions, into the new owner's My
// files, and the previous owner keeps editor on it. A name the new owner already has is renamed, as a
// move does. In a team space the item stays where it is: only the owner of the node and its subtree
// changes. Usage does not change in either case: both users are in the same account.
func (s *Server) handleTransferOwnership(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		To string `json:"to"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := validID("usr", in.To); err != nil {
		return apierr.New(apierr.InvalidRequest, "to must be the ID of a user (usr_...)")
	}
	p := principalOf(r)
	if err := callerCheck(p); err != nil {
		return err
	}
	if p.Token != nil {
		return apierr.New(apierr.Forbidden, "a delegated token cannot transfer ownership")
	}
	ctx := r.Context()
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	// Out of a personal folder the whole subtree moves, so it is counted and charged as a move into another space is,
	// once the refusals that need no count are past. In a team space nothing moves, and nothing is counted.
	n, to, f, err := transferTarget(ctx, s.store, p, nodeID, in.To)
	if err != nil {
		return err
	}
	var hold, fee *chargeHold
	var counted string // the folder the item was counted in, or empty
	if n.OwnerID != to.ID && f.Kind != store.KindTeam {
		if hold, fee, err = s.chargeSubtreeMove(ctx, p, n); err != nil {
			return err
		}
		counted = n.FolderID
	}
	var out *store.Node
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		n, to, f, err := transferTarget(ctx, tx, p, nodeID, in.To)
		if err != nil {
			return err
		}
		if n.OwnerID == to.ID {
			out = n
			return nil
		}
		// The item changed folder after the read above, so what was counted, if anything, is not what would move now.
		if n.FolderID != counted && (counted != "" || f.Kind != store.KindTeam) {
			return apierr.New(apierr.Conflict, "the item moved while this transfer started; try again")
		}
		prev := n.OwnerID
		cur, err := tx.Node(ctx, n.AccountID, n.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nodeNotFound()
		}
		if err != nil {
			return err
		}
		if f.Kind == store.KindTeam {
			if err := tx.SetSubtreeOwner(ctx, n.AccountID, cur.ID, to.ID); err != nil {
				return err
			}
			cur.OwnerID = to.ID
			out = cur
			return tx.InsertAudit(ctx, s.auditEntry(r, n.AccountID, "node.transfer", cur.ID,
				map[string]any{"from": prev, "to": to.ID}, n.FolderID))
		}
		// A personal folder's item moves into the new owner's My files, as a move does.
		dest, err := tx.PersonalFolder(ctx, n.AccountID, to.ID)
		if errors.Is(err, store.ErrNotFound) {
			return apierr.New(apierr.Conflict, "the new owner has no My files to receive the item")
		}
		if err != nil {
			return err
		}
		root, err := tx.RootNode(ctx, n.AccountID, dest.ID)
		if err != nil {
			return err
		}
		plan := &transferPlan{folderID: dest.ID, parent: root, name: cur.Name, key: cur.NameKey}
		taken, err := nameTakenBy(tx.Child(ctx, n.AccountID, root.ID, plan.key))
		if err != nil {
			return err
		}
		if taken != nil {
			if err := freeName(ctx, tx, plan, cur.Kind); err != nil {
				return err
			}
		}
		from := cur.FolderID
		cur.FolderID, cur.ParentID = plan.folderID, root.ID
		cur.Name, cur.NameKey = plan.name, plan.key
		cur.OwnerID = to.ID
		cur.ModifiedAt, cur.ModifiedBy = store.Now(), p.ID
		if err := tx.UpdateNode(ctx, cur); err != nil {
			return storeNameErr(err)
		}
		// The bytes of the item and its subtree move to the recipient's My files, and its limit is checked first.
		usage, err := s.checkMoveUsage(ctx, tx, p, n.AccountID, cur.ID, from, dest.ID)
		if err != nil {
			return err
		}
		if err := tx.MoveSubtree(ctx, n.AccountID, cur.ID, from, dest.ID, usage); err != nil {
			return err
		}
		// The caller manages the recipient's My files, not this subtree, so it cannot leave editors able to
		// share here: the flag comes off the moved item and everything below it.
		if err := tx.ClearSubtreeEditorsCanShare(ctx, n.AccountID, cur.ID); err != nil {
			return err
		}
		// The previous owner keeps editor on what it gave away. A role it already holds there is not
		// lowered, so a grant above editor stays.
		if prev != "" {
			held, err := tx.PermissionRank(ctx, n.AccountID, cur.ID, prev)
			if err != nil {
				return err
			}
			if held < store.RoleRank(store.RoleEditor) {
				if err := tx.SetPermission(ctx, &store.Permission{NodeID: cur.ID, AccountID: n.AccountID,
					SubjectKind: store.SubjectUser, SubjectID: prev, Role: store.RoleEditor,
					CreatedAt: store.Now(), CreatedBy: p.ID}); err != nil {
					return err
				}
			}
		}
		out = cur
		// The item and every file below it changed folder, so each file reports the move. A team-space transfer above
		// changes the owner alone, and reports nothing.
		if err := tx.EmitTreeEvents(ctx, "file.moved", n.AccountID, cur.ID, store.Now()); err != nil {
			return err
		}
		// The audit entry is private to the new owner, since the item now lives in its My files.
		return tx.InsertAudit(ctx, s.auditEntry(r, n.AccountID, "node.transfer", cur.ID,
			map[string]any{"from": prev, "to": to.ID, "folder": dest.ID}, dest.ID))
	})
	if err != nil {
		s.refund(hold)
		return err
	}
	s.refund(fee)
	j := toNodeJSON(out)
	if err := s.withTargets(r.Context(), principalOf(r), &j); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, j)
	return nil
}

// transferTarget reads the item, its new owner and the item's folder, and refuses a transfer the caller may not make.
// It runs on a read before the count and again inside the write, where it is the authority.
func transferTarget(ctx context.Context, rd accessReader, p *auth.Principal, nodeID, toID string) (
	*store.Node, *store.User, *store.Folder, error) {
	n, role, err := nodeAccessWith(ctx, rd, p, nodeID)
	if err != nil {
		return nil, nil, nil, err
	}
	// Only an account key, or the item's owner as a user, may transfer it. A visitor of a link is neither.
	if p.Kind != auth.KindAccountKey && (p.Kind != auth.KindUser || n.OwnerID != p.UserID) {
		return nil, nil, nil, apierr.New(apierr.Forbidden, "only the owner of the item, or an account key, can transfer it")
	}
	if store.RoleRank(role) < store.RoleRank(store.RoleEditor) {
		return nil, nil, nil, roleTooLow(store.RoleEditor)
	}
	to, err := rd.User(ctx, n.AccountID, toID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, nil, notFound("user")
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if to.Status != store.UserActive {
		return nil, nil, nil, apierr.New(apierr.InvalidRequest, "the new owner must be an active user of the account")
	}
	if n.IsRoot() {
		return nil, nil, nil, apierr.New(apierr.InvalidRequest,
			"a folder's root cannot be transferred; transfer its contents instead")
	}
	f, err := rd.Folder(ctx, n.AccountID, n.FolderID)
	if err != nil {
		return nil, nil, nil, err
	}
	return n, to, f, nil
}
