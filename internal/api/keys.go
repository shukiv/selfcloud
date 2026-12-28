// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

type keyJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func toKeyJSON(k *store.APIKey) keyJSON {
	return keyJSON{ID: k.ID, Name: k.Name, Prefix: k.Prefix, CreatedAt: k.CreatedAt,
		ExpiresAt: k.ExpiresAt, RevokedAt: k.RevokedAt, LastUsedAt: k.LastUsedAt}
}

// handleCreateKey makes an account key. The secret is in this response and nowhere else.
func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) error {
	if err := requireAdmin(r); err != nil {
		return err
	}
	var in struct {
		Name          string     `json:"name"`
		ExpiresAt     *time.Time `json:"expires_at"`
		AdminPassword string     `json:"admin_password"` // an admin session must give its password again (sec1, decision 84)
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	name, err := cleanLabel("name", in.Name, 100)
	if err != nil {
		return err
	}
	// A key is made for the account by an admin session only with the admin's own password, as sign-in-as asks for it.
	// An installation admin's key is a key, not a session, and keeps working without one.
	if p := principalOf(r); p != nil && p.Kind == auth.KindUser {
		if err := s.confirmAdminPassword(w, r, p, sessionOf(r), wayCreateKey, "", r.PathValue("acc"), in.AdminPassword); err != nil {
			return err
		}
	}
	now := store.Now()
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC().Truncate(time.Millisecond)
		if !t.After(now) {
			return apierr.New(apierr.InvalidRequest, "expires_at must be in the future")
		}
		in.ExpiresAt = &t
	}

	ctx := r.Context()
	secret, prefix, hash := auth.NewKey(auth.AccountKeyPrefix)
	key := &store.APIKey{ID: id.New("key"), Name: name, Prefix: prefix, Hash: hash, CreatedAt: now,
		ExpiresAt: in.ExpiresAt}
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		acc, err := tx.Account(ctx, r.PathValue("acc"))
		if errors.Is(err, store.ErrNotFound) {
			return notFound("account")
		}
		if err != nil {
			return err
		}
		if acc.Status == store.AccountDeleting {
			return apierr.New(apierr.Conflict, "the account is being deleted")
		}
		key.AccountID = acc.ID
		if err := tx.InsertAPIKey(ctx, key); err != nil {
			return err
		}
		return tx.InsertAudit(ctx, s.auditEntry(r, acc.ID, "key.create", key.ID, map[string]any{"name": name}))
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, struct {
		keyJSON
		Key string `json:"key"`
	}{toKeyJSON(key), secret})
	return nil
}

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request) error {
	if err := requireAdmin(r); err != nil {
		return err
	}
	acc, err := s.managedAccount(r)
	if err != nil {
		return err
	}
	keys, err := s.store.APIKeys(r.Context(), acc.ID)
	if err != nil {
		return err
	}
	out := listResponse[keyJSON]{Items: []keyJSON{}}
	for _, k := range keys {
		out.Items = append(out.Items, toKeyJSON(k))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleRevokeKey(w http.ResponseWriter, r *http.Request) error {
	if err := requireAdmin(r); err != nil {
		return err
	}
	ctx := r.Context()
	accID, keyID := r.PathValue("acc"), r.PathValue("key")
	now := store.Now()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if err := tx.RevokeAPIKey(ctx, accID, keyID, now); errors.Is(err, store.ErrNotFound) {
			return notFound("key")
		} else if err != nil {
			return err
		}
		// What the key started ends with it (decision 287): the sessions its sign-in links began, its unspent links, and
		// its webhooks, which are held. The audit holds the counts only.
		sessions, err := tx.DeleteKeySessions(ctx, accID, keyID)
		if err != nil {
			return err
		}
		links, err := tx.DeleteKeyUnspentSignInLinks(ctx, accID, keyID)
		if err != nil {
			return err
		}
		hooks, err := tx.HoldKeyWebhooks(ctx, accID, keyID, now)
		if err != nil {
			return err
		}
		// Terminals approved and app passwords made in those sessions carry the key too (migration 0077).
		devices, err := tx.RevokeKeyCLIDevices(ctx, accID, keyID, now)
		if err != nil {
			return err
		}
		requests, err := tx.DeleteKeyCLIRequests(ctx, accID, keyID)
		if err != nil {
			return err
		}
		apws, err := tx.DeleteKeyAppPasswords(ctx, accID, keyID)
		if err != nil {
			return err
		}
		return tx.InsertAudit(ctx, s.auditEntry(r, accID, "key.revoke", keyID,
			map[string]any{"sessions_ended": sessions, "links_cancelled": links, "webhooks_held": hooks,
				"devices_revoked": devices, "requests_cancelled": requests, "app_passwords_deleted": apws}))
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
