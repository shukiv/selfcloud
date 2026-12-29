// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// App passwords are a person's credentials for the read-only WebDAV mount and OPDS catalog (decisions 236 and 276). They are made, listed and
// revoked on the person's own session only: a key, a delegated token or a terminal's sign-in does not manage them, and
// an installation admin signed in as the person does not either. The secret is shown once, when it is made; only its
// hash is stored, as an API key's is.

// appPasswordWriteRate names the limiter that bounds making app passwords, per user. Revoking is never charged.
const appPasswordWriteRate = "app_passwords.write"

// appPasswordNameMax is the longest label an app password may carry.
const appPasswordNameMax = 64

type appPasswordJSON struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Access     string     `json:"access"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func toAppPasswordJSON(a *store.AppPassword) appPasswordJSON {
	return appPasswordJSON{ID: a.ID, Name: a.Name, Access: a.Access, Prefix: a.Prefix,
		CreatedAt: a.CreatedAt, LastUsedAt: a.LastUsedAt}
}

// davEnabled gates the mount on dav.enabled. App password creation has its own combined switch check. Listing
// and revoking keep working while both mounts are off, so a leaked app password can always be ended. The list reports the live
// flags for the WebDAV mount and OPDS catalog, so the page can show their states without a second read of the settings.
func (s *Server) davEnabled() error {
	if !s.settings().Dav.Enabled {
		return apierr.New(apierr.NotFound, "WebDAV is turned off")
	}
	return nil
}

func (s *Server) appPasswordsEnabled() error {
	if !s.settings().Dav.Enabled && !s.settings().Opds.Enabled {
		return s.davEnabled()
	}
	return nil
}

// appPasswordCaller refuses an installation admin: it has no account of its own to hold app passwords, so the routes
// answer 403 rather than fail on the empty account.
func appPasswordCaller(p *auth.Principal) error {
	if p.IsAdmin() {
		return apierr.New(apierr.Forbidden, "an installation admin does not hold app passwords")
	}
	return nil
}

func (s *Server) handleListAppPasswords(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := appPasswordCaller(p); err != nil {
		return err
	}
	items, err := s.store.AppPasswords(r.Context(), p.AccountID, p.UserID)
	if err != nil {
		return storeErr(err)
	}
	out := struct {
		Items        []appPasswordJSON `json:"items"`
		MountEnabled bool              `json:"mount_enabled"`
		OPDSEnabled  bool              `json:"opds_enabled"`
	}{Items: []appPasswordJSON{}, MountEnabled: s.settings().Dav.Enabled, OPDSEnabled: s.settings().Opds.Enabled}
	for _, a := range items {
		out.Items = append(out.Items, toAppPasswordJSON(a))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleCreateAppPassword(w http.ResponseWriter, r *http.Request) error {
	if err := s.appPasswordsEnabled(); err != nil {
		return err
	}
	if err := appPasswordCaller(principalOf(r)); err != nil {
		return err
	}
	var in struct {
		Name   string `json:"name"`
		Access string `json:"access"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	name, err := cleanLabel("name", in.Name, appPasswordNameMax)
	if err != nil {
		return err
	}
	access := in.Access
	if access == "" {
		access = store.AppAccessRead
	}
	if access != store.AppAccessRead && access != store.AppAccessWrite {
		return apierr.New(apierr.InvalidRequest, "access must be read or write")
	}
	p := principalOf(r)
	ctx := r.Context()
	// The cap is checked before the write budget is spent, so a user at the cap gets the cap's answer, not a rate limit.
	n, err := s.store.CountAppPasswords(ctx, p.AccountID, p.UserID)
	if err != nil {
		return storeErr(err)
	}
	if n >= store.MaxAppPasswords {
		return appPasswordCapErr()
	}
	if err := s.rateLimit(appPasswordWriteRate, p.UserID); err != nil {
		return err
	}

	apwID := id.New("apw")
	secret, prefix, hash := newAppPasswordSecret(apwID)
	a := &store.AppPassword{ID: apwID, AccountID: p.AccountID, UserID: p.UserID, Name: name,
		Access: access, Prefix: prefix, SecretHash: hash, CreatedAt: store.Now()}
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		// The body was read after authentication; the session may have ended since, and the app password must not
		// outlive it.
		sess, err := s.liveSessionInWrite(ctx, tx, r)
		if err != nil {
			return err
		}
		a.KeyID = sess.KeyID
		// Count again in the write, so two creates at once cannot pass the cap together.
		n, err := tx.CountAppPasswords(ctx, p.AccountID, p.UserID)
		if err != nil {
			return err
		}
		if n >= store.MaxAppPasswords {
			return appPasswordCapErr()
		}
		if err := tx.InsertAppPassword(ctx, a); err != nil {
			return err
		}
		e := s.auditEntry(r, p.AccountID, "app_password.create", a.ID, map[string]any{"name": name, "access": access})
		e.PrivateUserID = p.UserID
		return tx.InsertAudit(ctx, e)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, struct {
		AppPassword appPasswordJSON `json:"app_password"`
		Secret      string          `json:"secret"`
	}{toAppPasswordJSON(a), secret})
	return nil
}

func (s *Server) handleRevokeAppPassword(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := appPasswordCaller(p); err != nil {
		return err
	}
	apwID := r.PathValue("apw")
	ctx := r.Context()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if err := tx.DeleteAppPassword(ctx, p.AccountID, p.UserID, apwID); errors.Is(err, store.ErrNotFound) {
			return notFound("app password")
		} else if err != nil {
			return err
		}
		e := s.auditEntry(r, p.AccountID, "app_password.revoke", apwID, nil)
		e.PrivateUserID = p.UserID
		return tx.InsertAudit(ctx, e)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func appPasswordCapErr() error {
	return apierr.New(apierr.Conflict, "you have reached the limit of app passwords").
		With("reason", "limit").With("limit", store.MaxAppPasswords)
}

// newAppPasswordSecret makes the secret scp_<id>_<random>, the start of it that is safe to display, and its hash.
func newAppPasswordSecret(apwID string) (secret, prefix string, hash []byte) {
	var b [32]byte
	rand.Read(b[:]) // crypto/rand.Read never returns an error.
	p := auth.AppPasswordPrefix + apwID + "_"
	secret = p + base64.RawURLEncoding.EncodeToString(b[:])
	return secret, auth.DisplayPrefix(p, secret), auth.HashKey(secret)
}

// appPasswordIDOf parses the app password ID out of a presented secret, if it has the shape of one. It is used to key
// the failed-sign-in budget per app password as well as per address.
func appPasswordIDOf(secret string) (string, bool) {
	rest, ok := strings.CutPrefix(secret, auth.AppPasswordPrefix)
	if !ok || len(rest) < 31 || rest[30] != '_' {
		return "", false
	}
	apwID := rest[:30]
	if !id.Valid("apw", apwID) {
		return "", false
	}
	return apwID, true
}
