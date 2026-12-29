// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// keyTouchInterval limits how often a key's last-used time is written. sessionTouchInterval does
// the same for a session's last-seen time.
const (
	keyTouchInterval     = time.Minute
	sessionTouchInterval = time.Minute
)

var errBadKey = apierr.New(apierr.Unauthenticated, "the key is not valid")

// authenticate identifies the caller. A Bearer credential in the Authorization header wins;
// without that header, the session cookie identifies a signed-in user. The session is returned
// only for the cookie case.
func (s *Server) authenticate(r *http.Request) (*auth.Principal, *store.Session, error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return s.authenticateSession(r)
	}
	scheme, cred, ok := strings.Cut(h, " ")
	cred = strings.TrimSpace(cred)
	if !ok || !strings.EqualFold(scheme, "Bearer") || cred == "" {
		return nil, nil, apierr.New(apierr.Unauthenticated, "use Authorization: Bearer <credential>")
	}
	var (
		p   *auth.Principal
		err error
	)
	switch {
	case strings.HasPrefix(cred, auth.AdminKeyPrefix):
		p, err = s.authenticateKey(r.Context(), auth.AdminKeyPrefix, cred)
	case strings.HasPrefix(cred, auth.AccountKeyPrefix):
		p, err = s.authenticateKey(r.Context(), auth.AccountKeyPrefix, cred)
	case strings.HasPrefix(cred, auth.TokenPrefix):
		p, err = s.authenticateToken(r.Context(), cred)
	case strings.HasPrefix(cred, auth.DevicePrefix):
		p, err = s.authenticateDevice(r.Context(), cred)
	case strings.HasPrefix(cred, auth.SharePrefix):
		p, err = s.authenticateShare(r.Context(), cred)
	default:
		return nil, nil, apierr.New(apierr.Unauthenticated, "unrecognised credential")
	}
	return p, nil, err
}

// authenticateSession identifies a signed-in user from the session cookie. An unsafe method
// (POST, PUT, PATCH, DELETE) must also come from this site's origin and carry the session's CSRF
// token, which stops another site from making the browser act for the user.
func (s *Server) authenticateSession(r *http.Request) (*auth.Principal, *store.Session, error) {
	ctx := r.Context()
	// A cookie never authenticates a request from another site, whatever the route. Such a page
	// uses a delegated token instead. A request with no Origin, from a server or a same-site GET,
	// is unaffected.
	if o := r.Header.Get("Origin"); o != "" && o != s.origin {
		return nil, nil, apierr.New(apierr.Unauthenticated, "a session cannot be used from another site; use a delegated token")
	}
	c, err := r.Cookie(s.sessionCookie)
	if err != nil || !auth.ValidToken(c.Value) {
		return nil, nil, apierr.New(apierr.Unauthenticated, "credentials are required")
	}
	sess, err := s.store.SessionByHash(ctx, auth.HashToken(c.Value))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	if err != nil {
		return nil, nil, err
	}
	now := s.sessionClock()
	if err := s.sessionEndedErr(sess, now); err != nil {
		return nil, nil, err
	}
	// A session a key's sign-in link began lives only while that key does (decision 287). The revoke deletes the
	// sessions it knows of; this read ends one made after it, and one whose key has expired.
	if err := startedKeyLive(sess.AccountID, sess.KeyID, now, func() (*store.APIKey, error) {
		return s.store.APIKeyByID(ctx, sess.KeyID)
	}); err != nil {
		return nil, nil, err
	}
	u, err := s.store.User(ctx, sess.AccountID, sess.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	if err != nil {
		return nil, nil, err
	}
	if err := sessionOwnerErr(u, func() (*store.Account, error) { return s.store.Account(ctx, sess.AccountID) }); err != nil {
		return nil, nil, err
	}
	if isUnsafe(r.Method) {
		if err := s.checkCSRF(r, sess); err != nil {
			return nil, nil, err
		}
	}
	// An impersonation is not touched: its expiry must not move past its hour (decision 41).
	if now.Sub(sess.LastSeenAt) > sessionTouchInterval && sess.ImpersonatorID == "" {
		if err := s.touchSession(ctx, sess, now); err != nil {
			s.log.Warn("cannot record session use", "request_id", requestID(r), "error", err)
		}
	}
	p := &auth.Principal{Kind: auth.KindUser, ID: u.ID, AccountID: u.AccountID, UserID: u.ID, Role: u.Role,
		Impersonator: sess.ImpersonatorID, MustChangePassword: u.MustChangePassword}
	return p, sess, nil
}

// sessionOwnerErr answers why a session's user can no longer act (pending, disabled, or an account that is gone,
// suspended or being deleted), or nil. account loads the account row; it is called only for a user with an account, so
// authenticateSession reads through the store and a write reads through its transaction, by the one rule.
func sessionOwnerErr(u *store.User, account func() (*store.Account, error)) error {
	switch u.Status {
	case store.UserPending:
		return apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	case store.UserDisabled:
		return apierr.New(apierr.UserDisabled, "the user is disabled")
	}
	// An installation admin has no account to check; its user status checks above still apply.
	if u.AccountID == "" {
		return nil
	}
	acc, err := account()
	if errors.Is(err, store.ErrNotFound) {
		return apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	if err != nil {
		return err
	}
	switch acc.Status {
	case store.AccountSuspended:
		return apierr.New(apierr.AccountSuspended, "the account is suspended")
	case store.AccountDeleting:
		return apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	return nil
}

// sessionEndedErr answers why a session row no longer authenticates (an ended impersonation, or an expired session),
// or nil while it is live. authenticateSession and the writes that mint a credential from a session share it.
func (s *Server) sessionEndedErr(sess *store.Session, now time.Time) error {
	// An impersonation ends an hour after it began, whatever its idle expiry says (decision 41). The row stays, so the
	// Go back route can still restore the admin's session.
	if sess.ImpersonatorID != "" && !now.Before(sess.CreatedAt.Add(impersonationTTL)) {
		return apierr.New(apierr.Unauthenticated, "the impersonation has ended; go back to the admin").
			With("reason", "impersonation_ended")
	}
	// Turning admin.tenant_access off ends a running sign-in-as at once, not at its hour (decision 41). The row stays,
	// so Go back, which does not pass through here, still restores the admin's session.
	if sess.ImpersonatorID != "" && !s.settings().Admin.TenantAccess {
		return apierr.New(apierr.Unauthenticated, "the impersonation has ended; go back to the admin").
			With("reason", reasonTenantAccessOff)
	}
	if !s.sessionLive(sess, now) {
		return apierr.New(apierr.Unauthenticated, "the session has expired; sign in again")
	}
	return nil
}

// liveSessionInWrite re-reads the caller's session inside a write transaction and answers 401 when it has gone or
// ended. A body is read after authentication, so a password change or a key revoke can land in between; a write that
// mints a credential outliving the session calls this first and takes the session's key from the row it returns.
func (s *Server) liveSessionInWrite(ctx context.Context, tx *store.Tx, r *http.Request) (*store.Session, error) {
	cur := sessionOf(r)
	if cur == nil {
		return nil, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	sess, err := tx.SessionByHash(ctx, cur.IDHash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	if err != nil {
		return nil, err
	}
	now := s.sessionClock()
	if err := s.sessionEndedErr(sess, now); err != nil {
		return nil, err
	}
	// The key behind the session may have expired or been revoked while the body was read.
	if err := startedKeyLive(sess.AccountID, sess.KeyID, now, func() (*store.APIKey, error) {
		return tx.APIKeyByID(ctx, sess.AccountID, sess.KeyID)
	}); err != nil {
		return nil, err
	}
	// A suspend ends no session, and a disable can race a held body, so the owner's state is read again here too.
	u, err := tx.User(ctx, sess.AccountID, sess.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
	}
	if err != nil {
		return nil, err
	}
	if err := sessionOwnerErr(u, func() (*store.Account, error) { return tx.Account(ctx, sess.AccountID) }); err != nil {
		return nil, err
	}
	return sess, nil
}

// isUnsafe reports whether a method changes state, and so needs the CSRF check.
func isUnsafe(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// checkCSRF requires the request's Origin to be this site and X-CSRF-Token to match the
// session's token. The token comparison is constant-time.
func (s *Server) checkCSRF(r *http.Request, sess *store.Session) error {
	if r.Header.Get("Origin") != s.origin {
		return apierr.New(apierr.Forbidden, "the request must come from this site")
	}
	got := r.Header.Get("X-CSRF-Token")
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRFToken)) != 1 {
		return apierr.New(apierr.Forbidden, "the CSRF token is missing or wrong")
	}
	return nil
}

// touchSession records a use of the session, and pushes its expiry out to the idle limit (never
// past its maximum age, or its end).
func (s *Server) touchSession(ctx context.Context, sess *store.Session, now time.Time) error {
	expires := s.sessionEnd(sess, now)
	if err := s.store.Write(ctx, func(tx *store.Tx) error {
		return tx.TouchSession(ctx, sess.IDHash, now, expires)
	}); err != nil {
		return err
	}
	sess.ExpiresAt = expires
	sess.LastSeenAt = now
	return nil
}

// sessionLive reports whether a browser session is still live at now. The stored end is the one the session was last
// given; the session limits as they are now end it too, so a lower sessions.idle_timeout or max_age set through the
// settings takes effect at the session's next use (decision 139). A sign-in-as keeps its own hour, which its callers
// check. Every reader of a session row asks this: the session check of each request, the editor's check of the browser
// session that opened it, Go back, and the "signed in as another user" prompt.
func (s *Server) sessionLive(sess *store.Session, now time.Time) bool {
	if !now.Before(sess.ExpiresAt) {
		return false
	}
	return sess.ImpersonatorID != "" || now.Before(s.sessionEnd(sess, sess.LastSeenAt))
}

// sessionEnd returns when a session last used at now ends: its idle and max age, never past the EndsAt a sign-in
// link gave it (decision 211). Every path that computes a session's expiry asks this one helper, so none forgets
// the end: the touch, the live check, and the first expiry of a redeemed link's session.
func (s *Server) sessionEnd(sess *store.Session, now time.Time) time.Time {
	expires := s.sessionExpiry(sess.CreatedAt, now, sess.Short, sess.AccountID == "")
	if !sess.EndsAt.IsZero() && sess.EndsAt.Before(expires) {
		return sess.EndsAt
	}
	return expires
}

// sessionExpiry returns when a session that began at created, and was last used at now, ends. A session the browser
// did not keep (short) ends sessions.short_idle_timeout after its last use; a kept one, sessions.idle_timeout.
func (s *Server) sessionExpiry(created, now time.Time, short, admin bool) time.Time {
	limits := s.settings().Sessions
	idleFor := limits.IdleTimeout.D()
	if short {
		idleFor = limits.ShortIdle().D()
	}
	maxAge := limits.MaxAge.D()
	// An installation admin's session is shorter: admin_idle_timeout and admin_max_age (sec1, decision 84).
	if admin {
		idleFor = min(idleFor, limits.AdminIdleTimeout.D())
		maxAge = min(maxAge, limits.AdminMaxAge.D())
	}
	idle := now.Add(idleFor)
	if abs := created.Add(maxAge); abs.Before(idle) {
		return abs
	}
	return idle
}

// keyUsable is the one rule for a key that may still act: not revoked, not expired at now. A request is judged by it
// when it authenticates (authenticateKey), again inside a write that makes something a revoke ends (liveKeyInWrite), and
// for a session a key's sign-in link began (authenticateSession).
func keyUsable(k *store.APIKey, now time.Time) error {
	if k.RevokedAt != nil {
		return errBadKey
	}
	if k.ExpiresAt != nil && !now.Before(*k.ExpiresAt) {
		return apierr.New(apierr.Unauthenticated, "the key has expired")
	}
	return nil
}

// startedKeyLive judges the account key that started a session, and so a terminal or app password made in it (decision
// 287: expiry counts as a revoke for what the key started). An empty keyID was made before keys were recorded, or by a
// password session, and passes. Otherwise get must return a key of accountID that keyUsable accepts; any other
// answer is errStartedKeyEnded. A failed read is returned as it is.
func startedKeyLive(accountID, keyID string, now time.Time, get func() (*store.APIKey, error)) error {
	if keyID == "" {
		return nil
	}
	k, err := get()
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err != nil || k.AccountID != accountID || keyUsable(k, now) != nil {
		return errStartedKeyEnded
	}
	return nil
}

// errStartedKeyEnded is startedKeyLive's answer for a key that is gone, of another account, revoked or expired: the 401
// of an ended session. A caller that turns it into another credential failure tests for it, so a failed read is not one.
var errStartedKeyEnded = apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")

// liveKeyInWrite re-reads the account key behind p inside a write, as its first step. A key is authenticated once, before
// the body is read, so a revoke that lands between that check and the write would otherwise let the write make something
// the revoke was meant to end (decision 287). Another principal is not checked here.
func liveKeyInWrite(ctx context.Context, tx *store.Tx, p *auth.Principal) error {
	if p == nil || p.Kind != auth.KindAccountKey {
		return nil
	}
	k, err := tx.APIKeyByID(ctx, p.AccountID, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		return errBadKey
	}
	if err != nil {
		return err
	}
	return keyUsable(k, time.Now())
}

func (s *Server) authenticateKey(ctx context.Context, prefix, secret string) (*auth.Principal, error) {
	if !auth.ValidKeyFormat(prefix, secret) {
		return nil, errBadKey
	}
	k, err := s.store.APIKeyByHash(ctx, auth.HashKey(secret))
	if errors.Is(err, store.ErrNotFound) {
		return nil, errBadKey
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := keyUsable(k, now); err != nil {
		return nil, err
	}

	p := &auth.Principal{Kind: auth.KindAdminKey, ID: k.ID}
	switch {
	case prefix == auth.AdminKeyPrefix && k.AccountID == "":
	case prefix == auth.AccountKeyPrefix && k.AccountID != "":
		acc, err := s.store.Account(ctx, k.AccountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, errBadKey
		}
		if err != nil {
			return nil, err
		}
		switch acc.Status {
		case store.AccountSuspended:
			return nil, apierr.New(apierr.AccountSuspended, "the account is suspended")
		case store.AccountDeleting:
			return nil, errBadKey
		}
		p = &auth.Principal{Kind: auth.KindAccountKey, ID: k.ID, AccountID: k.AccountID}
	default:
		return nil, errBadKey
	}

	if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) > keyTouchInterval {
		if err := s.store.TouchAPIKey(ctx, k.ID, store.Now()); err != nil {
			s.log.Warn("cannot record key use", "key", k.ID, "error", err)
		}
	}
	return p, nil
}

func principalOf(r *http.Request) *auth.Principal {
	if info := infoFrom(r.Context()); info != nil {
		return info.principal
	}
	return nil
}

func requireAdmin(r *http.Request) error {
	if !principalOf(r).IsAdmin() {
		return apierr.New(apierr.Forbidden, "an installation admin is required")
	}
	return nil
}

// managedAccount loads the account named in the path, if the caller may manage it. Callers
// that may not are told it does not exist, so account IDs cannot be probed.
func (s *Server) managedAccount(r *http.Request) (*store.Account, error) {
	accID := r.PathValue("acc")
	if !principalOf(r).ManagesAccount(accID) {
		return nil, apierr.New(apierr.NotFound, "no such account")
	}
	acc, err := s.store.Account(r.Context(), accID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierr.New(apierr.NotFound, "no such account")
	}
	return acc, err
}

// auditSource is what an audit entry takes from a request: the user agent, the client address and the principal. A
// background job copies it before its goroutine starts, so the job never reads the request.
type auditSource struct {
	userAgent string
	ip        netip.Addr
	principal *auth.Principal
}

// auditSourceOf copies what an audit entry takes from r. The principal is copied with its token and link scopes, so the
// copy shares no pointer or slice with the request's principal.
func auditSourceOf(r *http.Request) auditSource {
	src := auditSource{userAgent: r.UserAgent()}
	if info := infoFrom(r.Context()); info != nil {
		src.ip = info.ip
		src.principal = clonePrincipal(info.principal)
	}
	return src
}

// clonePrincipal returns a deep value copy of p that shares nothing with it: the principal, its token scope (including
// the folder list), its link scope and its external scope (including the grant's expiry) are each copied by value. A
// later change to the request's principal does not reach the copy.
func clonePrincipal(p *auth.Principal) *auth.Principal {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Token != nil {
		t := *p.Token
		t.Folders = append([]string(nil), p.Token.Folders...)
		cp.Token = &t
	}
	if p.Link != nil {
		l := *p.Link
		cp.Link = &l
	}
	if p.Ext != nil {
		e := *p.Ext
		if p.Ext.ExpiresAt != nil {
			t := *p.Ext.ExpiresAt
			e.ExpiresAt = &t
		}
		cp.Ext = &e
	}
	return &cp
}

// auditEntry describes an action by the request's caller, for the audit log.
// folders, when given, are the folders the entry is about; an entry about a personal folder is
// private to its user (store.AuditEntry.Folders).
func (s *Server) auditEntry(r *http.Request, accountID, action, target string, details map[string]any, folders ...string) *store.AuditEntry {
	return s.auditEntryFrom(auditSourceOf(r), accountID, action, target, details, folders...)
}

// auditEntryFrom makes an audit entry from a source copied out of a request.
func (s *Server) auditEntryFrom(src auditSource, accountID, action, target string, details map[string]any, folders ...string) *store.AuditEntry {
	e := &store.AuditEntry{
		Folders:   folders,
		Time:      store.Now(),
		AccountID: accountID,
		Action:    action,
		Target:    target,
		UserAgent: truncate(src.userAgent, 256),
		Details:   details,
	}
	if src.ip.IsValid() {
		e.IP = src.ip.String()
	}
	if p := src.principal; p != nil {
		e.ActorKind, e.ActorID = string(p.Kind), p.ID
		e.Details = delegated(p, details)
		if p.Impersonator != "" {
			// An entry made while impersonating names the admin, and is not private to a personal folder, so the
			// tenant's owner can read it (decision 41; the owner's rule for these entries is in decision 41).
			e.Folders = nil
			e.Details = impersonated(p, e.Details)
		}
	}
	return e
}

// delegated adds to an audit entry's details that the action came through a delegated token, and
// which account key minted the token. The actor is still the user or key the token acts for.
func delegated(p *auth.Principal, details map[string]any) map[string]any {
	if p == nil || p.Token == nil {
		return details
	}
	out := make(map[string]any, len(details)+2)
	for k, v := range details {
		out[k] = v
	}
	// A device token has no minting key: the action came from a terminal the person signed in at (decision 125).
	if p.Token.Audience == auth.CLIAudience {
		out["via"] = "cli"
		return out
	}
	out["via"] = "delegated_token"
	if p.Token.Audience == wopiAudience {
		out["via"] = "office_editor"
	}
	out["token_key"] = p.Token.MintedBy
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
