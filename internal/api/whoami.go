// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"net/http"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// whoamiResponse names the caller with the least it needs: a user, an account key or an admin key, with the names
// that identify it. It holds no email, no CSRF token and no storage.
type whoamiResponse struct {
	Kind    string      `json:"kind"`
	Account *accountRef `json:"account"`
	User    *whoamiUser `json:"user"`
	Key     *whoamiKey  `json:"key"`
	Scoped  bool        `json:"scoped"`
}

// whoamiUser is the effective signed-in user: its id, display name and role.
type whoamiUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// whoamiKey is the account or admin key the caller presented.
type whoamiKey struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// handleWhoami answers GET /api/v1/whoami for any credential a user route admits. It is an explicit switch whose
// default refuses every other kind, so a link visitor, a drop visitor, an external reader, the server itself and any
// kind added later stay closed.
func (s *Server) handleWhoami(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if p == nil {
		return apierr.New(apierr.Forbidden, "this credential has no answer to whoami")
	}
	ctx := r.Context()
	out := whoamiResponse{}
	switch p.Kind {
	case auth.KindUser:
		u, err := s.store.User(ctx, p.AccountID, p.UserID)
		if errors.Is(err, store.ErrNotFound) {
			return apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
		}
		if err != nil {
			return err
		}
		out.Kind = string(auth.KindUser)
		out.User = &whoamiUser{ID: u.ID, Name: u.DisplayName, Role: u.Role}
		if p.AccountID != "" {
			acc, err := s.store.Account(ctx, p.AccountID)
			if err != nil {
				return err
			}
			out.Account = &accountRef{ID: acc.ID, Name: acc.Name}
		}
		out.Scoped = p.Token != nil
	case auth.KindAccountKey:
		acc, err := s.store.Account(ctx, p.AccountID)
		if err != nil {
			return err
		}
		out.Kind = string(auth.KindAccountKey)
		out.Account = &accountRef{ID: acc.ID, Name: acc.Name}
		key, err := s.store.APIKeyByID(ctx, p.ID)
		if err != nil {
			return err
		}
		out.Key = &whoamiKey{ID: key.ID, Name: key.Name}
	case auth.KindAdminKey:
		out.Kind = string(auth.KindAdminKey)
		key, err := s.store.APIKeyByID(ctx, p.ID)
		if err != nil {
			return err
		}
		out.Key = &whoamiKey{ID: key.ID, Name: key.Name}
	default:
		return apierr.New(apierr.Forbidden, "this credential has no answer to whoami")
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
