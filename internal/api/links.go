// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Signed download links (design sections 9 and 13).
//
// A link is one token, base64url(payload) "." base64url(MAC), served at /api/v1/links/{token}:
//
//	payload  "nod|acc|disposition|exp|by|uid", exp in Unix seconds; four-field legacy tokens still parse;
//	         a link minted ahead of play adds a seventh field "v": its view is recorded on its first read
//	MAC      HMAC-SHA256 over a label, the node's content tag and the payload
//
// The content tag is a random value that the store changes on every content write and never on a rename or
// move. It is not in the token. So a link stops working as soon as the contents change, and it stays dead
// when the same bytes come back (a re-upload or a version restore gets a new tag). A rename or move keeps
// the tag, so a link survives it. The link names one node, one account and one disposition. Two keys verify:
// the current signing key and, after a rotation, the previous one.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// linkPrefix is the path of a signed link. The content origin serves nothing else.
const linkPrefix = "/api/v1/links/"

const (
	// linkTokenMax bounds a token before anything is decoded.
	linkTokenMax = 4140
	// linkPayloadMax bounds the decoded payload.
	linkPayloadMax = 3072
	linkKeyLen     = 32
	linkMACLen     = sha256.Size
	linkMACLabel   = "selfcloud link v1"
	keyFileName    = "signing.key"
	prevKeyName    = "signing.prev.key"
	dispAttachment = "attachment"
	dispInline     = "inline"
	// dispZip names a stored zip, not a node: the token's id is a zip ID and its tag is the zip's SHA-256. Only the
	// server signs it, for the link visitor who made the zip (decision 192).
	dispZip = "zip"
)

// linkKeys holds the signing keys. current signs and verifies; previous only verifies.
type linkKeys struct {
	current  []byte
	previous []byte // nil when there is no previous key
}

// loadLinkKeys reads the signing keys, making the current one on first start unless the
// configuration names it. data_dir/keys is created with mode 0700.
func loadLinkKeys(dataDir string, cfg config.LinksConfig) (*linkKeys, error) {
	dir := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	// MkdirAll leaves an existing directory alone, so a looser mode is tightened here.
	if fi, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	} else if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("keys: %w", err)
		}
	}
	cur := cfg.SigningKeyFile
	if cur == "" {
		cur = filepath.Join(dir, keyFileName)
		if err := createKeyFile(cur, dir); err != nil {
			return nil, err
		}
	}
	current, err := readKeyFile(cur)
	if err != nil {
		return nil, err
	}
	k := &linkKeys{current: current}
	prev := cfg.PreviousKeyFile
	configured := prev != ""
	if !configured {
		prev = filepath.Join(dir, prevKeyName)
	}
	switch b, err := readKeyFile(prev); {
	case err == nil:
		k.previous = b
	case errors.Is(err, fs.ErrNotExist) && !configured:
	default:
		return nil, err
	}
	return k, nil
}

// refuseFreshLinkKey refuses a start that would make the default signing key while the database holds webhook endpoints.
// Their secrets were sealed under a key that is no longer there, so none of them opens. It runs before loadLinkKeys, so a
// refused start creates no key and changes nothing, and every start refuses until the operator acts: either the earlier
// key file goes back into the keys directory, or, when the key is lost for good, `selfcloud admin new-signing-key` makes a
// new one. An existing key, or a configured signing key file, is never refused here.
func refuseFreshLinkKey(ctx context.Context, st *store.Store, dataDir string, cfg config.LinksConfig) error {
	if cfg.SigningKeyFile != "" {
		return nil
	}
	dir := filepath.Join(dataDir, "keys")
	_, err := os.Stat(filepath.Join(dir, keyFileName))
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("keys: %w", err)
	}
	n, err := st.WebhookEndpointCount(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	return fmt.Errorf("the signing key %s is missing from %s, but the database holds %d webhook endpoint(s) sealed under "+
		"it; nothing was created or changed. Either put the earlier key file back into that directory and start again, "+
		"or, if the key is lost for good, run `selfcloud admin new-signing-key -i-lost-the-old-key`, which makes a new "+
		"key and invalidates the endpoints' secrets, signed links, delegated tokens and visitor credentials",
		keyFileName, dir, n)
}

// createKeyFile makes a new random key at path if nothing is there. The key is written to a
// temporary file and linked into place, so a crash leaves either no key or a whole one, and an
// existing key is never replaced.
func createKeyFile(path, dir string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	tmp, err := os.CreateTemp(dir, "tmp-key-*")
	if err != nil {
		return fmt.Errorf("keys: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // the temporary name is gone after the link
	var b [linkKeyLen]byte
	rand.Read(b[:]) // crypto/rand.Read never returns an error.
	if _, err := tmp.Write(b[:]); err != nil {
		tmp.Close()
		return fmt.Errorf("keys: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("keys: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("keys: %w", err)
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("keys: %w", err)
	}
	return nil
}

// NewSigningKey makes the default signing key (or the configured one) for an operator whose key is lost for good. It
// never replaces a key: an existing key is an error. It returns the path it made. The key itself is never printed. The
// previous key file, if there is one, is left alone and still verifies what it signed.
func NewSigningKey(dataDir string, cfg config.LinksConfig) (string, error) {
	path := cfg.SigningKeyFile
	if path == "" {
		path = filepath.Join(dataDir, "keys", keyFileName)
	}
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return "", fmt.Errorf("a signing key already exists at %s; nothing was changed", path)
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("keys: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("keys: %w", err)
	}
	if err := createKeyFile(path, dir); err != nil {
		return "", err
	}
	return path, nil
}

// readKeyFile reads a signing key. It refuses a key that anyone but its owner can read, and one
// that is not 32 bytes.
func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("keys: %s is readable by others; its mode must be 0600", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, linkKeyLen+1))
	if err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	if len(b) != linkKeyLen {
		return nil, fmt.Errorf("keys: %s must hold exactly %d bytes", path, linkKeyLen)
	}
	return b, nil
}

// linkClaims is what a link says: which node, of which account, in which disposition, until when, and who made it.
type linkClaims struct {
	nod, acc, disp string
	exp            int64
	by, uid        string
	vor            bool // view on read: the maker's view is recorded when the link is first read, not when it is made
}

// linkTokenMaker holds the non-secret claims needed to recheck a delegated token. Its signed token contains only
// identifiers and scope; the bearer token and its MAC are never copied into the link.
type linkTokenMaker struct {
	AccountID string   `json:"acc"`
	UserID    string   `json:"usr,omitempty"`
	MintedBy  string   `json:"key"`
	Folders   []string `json:"fld"`
	All       bool     `json:"all,omitempty"`
	Node      string   `json:"nod,omitempty"`
	Write     bool     `json:"write"`
	Audience  string   `json:"aud"`
	IssuedAt  int64    `json:"iat"`
	ExpiresAt int64    `json:"exp"`
	Device    string   `json:"dev,omitempty"`
}

// linkMakerClaims identifies the credential and person that make a link. These fields are public identifiers, not
// credential secrets. An external reader's link also carries its grant root inside by so that the exact grant is
// rechecked. Share-link visitors are bound to the credential issue time, so resetting the link ends old URLs.
func linkMakerClaims(r *http.Request, p *auth.Principal) (string, string, error) {
	if p == nil {
		return "", "", fmt.Errorf("signed links require an authenticated maker")
	}
	uid := p.UserID
	if p.Kind == auth.KindExternal && p.Ext != nil {
		uid = p.Ext.ReaderUserID
	}
	if uid != "" && !id.Valid("usr", uid) {
		return "", "", fmt.Errorf("signed link maker has an invalid user id")
	}
	if p.Token != nil {
		t := p.Token
		maker := linkTokenMaker{
			AccountID: p.AccountID, UserID: uid, MintedBy: t.MintedBy, Folders: t.Folders,
			All: t.All, Node: t.Node, Write: t.Write, Audience: t.Audience,
			IssuedAt: t.IssuedAt.UnixMilli(), ExpiresAt: t.ExpiresAt.UnixMilli(), Device: t.Device,
		}
		b, err := json.Marshal(maker)
		if err != nil {
			return "", "", fmt.Errorf("encode link maker: %w", err)
		}
		prefix := "t:"
		if t.Device != "" {
			prefix = "d:"
		}
		return prefix + base64.RawURLEncoding.EncodeToString(b), uid, nil
	}
	if p.Kind == auth.KindShareLink {
		if p.Link == nil || !id.Valid("shl", p.ID) {
			return "", "", fmt.Errorf("signed link visitor has no link credential")
		}
		return "v:" + p.ID + ":" + strconv.FormatInt(p.Link.IssuedAt.UnixMilli(), 10), "", nil
	}
	if p.Kind == auth.KindExternal {
		sess := sessionOf(r)
		if sess == nil || p.Ext == nil || p.Ext.Node == "" {
			return "", "", fmt.Errorf("external signed link has no browser session or grant")
		}
		return "x:" + base64.RawURLEncoding.EncodeToString(sess.IDHash) + ":" + p.Ext.Node, uid, nil
	}
	if p.Kind == auth.KindUser {
		sess := sessionOf(r)
		if sess == nil || sess.UserID != uid {
			return "", "", fmt.Errorf("signed link user has no browser session")
		}
		return "s:" + base64.RawURLEncoding.EncodeToString(sess.IDHash), uid, nil
	}
	if p.Kind == auth.KindAccountKey {
		if !id.Valid("key", p.ID) {
			return "", "", fmt.Errorf("signed link key has an invalid id")
		}
		return "k:" + p.ID, "", nil
	}
	return "", "", apierr.New(apierr.Forbidden, "this credential cannot make signed links")
}

func nodeLinkClaims(r *http.Request, n *store.Node, disposition string, expires time.Time) (linkClaims, error) {
	by, uid, err := linkMakerClaims(r, principalOf(r))
	if err != nil {
		return linkClaims{}, err
	}
	return linkClaims{nod: n.ID, acc: n.AccountID, disp: disposition, exp: expires.Unix(), by: by, uid: uid}, nil
}

// linkViewOnRead is the payload's seventh field of a link whose view is recorded on its first read.
const linkViewOnRead = "v"

// payload is the signed form of the claims.
func (c linkClaims) payload() []byte {
	payload := c.nod + "|" + c.acc + "|" + c.disp + "|" + strconv.FormatInt(c.exp, 10)
	if c.by != "" {
		payload += "|" + c.by + "|" + c.uid
		if c.vor {
			payload += "|" + linkViewOnRead
		}
	}
	return []byte(payload)
}

// linkMAC is the MAC of a payload for a file whose current content tag is tag.
func linkMAC(key []byte, tag string, payload []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(linkMACLabel))
	h.Write([]byte{0})
	h.Write([]byte(tag))
	h.Write([]byte{0})
	h.Write(payload)
	return h.Sum(nil)
}

// sign returns the token for the claims, signed with the current key. tag is the file's content tag
// now.
func (k *linkKeys) sign(c linkClaims, tag string) string {
	p := c.payload()
	return base64.RawURLEncoding.EncodeToString(p) + "." +
		base64.RawURLEncoding.EncodeToString(linkMAC(k.current, tag, p))
}

// verify reports whether mac is a valid MAC of payload for tag under either key. Both are
// computed and compared in constant time.
func (k *linkKeys) verify(payload, mac []byte, tag string) bool {
	ok := hmac.Equal(linkMAC(k.current, tag, payload), mac)
	if k.previous != nil {
		ok = hmac.Equal(linkMAC(k.previous, tag, payload), mac) || ok
	}
	return ok
}

// parseLinkToken splits and checks a token's shape. It returns the claims, the payload bytes and
// the MAC. Any malformed token is an error; the caller answers all of them alike.
func parseLinkToken(tok string) (linkClaims, []byte, []byte, error) {
	var c linkClaims
	if len(tok) == 0 || len(tok) > linkTokenMax || strings.Count(tok, ".") != 1 {
		return c, nil, nil, errLinkMalformed
	}
	p64, m64, _ := strings.Cut(tok, ".")
	payload, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil || len(payload) == 0 || len(payload) > linkPayloadMax {
		return c, nil, nil, errLinkMalformed
	}
	mac, err := base64.RawURLEncoding.DecodeString(m64)
	if err != nil || len(mac) != linkMACLen {
		return c, nil, nil, errLinkMalformed
	}
	parts := strings.Split(string(payload), "|")
	if (len(parts) != 4 && len(parts) != 6 && len(parts) != 7) || !id.Valid("acc", parts[1]) || !validLinkDisposition(parts[2]) || !allDigits(parts[3]) {
		return c, nil, nil, errLinkMalformed
	}
	// A zip link names a zip; every other link names a node. The two ID kinds do not overlap, so a zip ID with a file
	// disposition, or a node ID with the zip disposition, is malformed (decision 192).
	idKind := "nod"
	if parts[2] == dispZip {
		idKind = "zip"
	}
	if !id.Valid(idKind, parts[0]) {
		return c, nil, nil, errLinkMalformed
	}
	exp, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return c, nil, nil, errLinkMalformed
	}
	c = linkClaims{nod: parts[0], acc: parts[1], disp: parts[2], exp: exp}
	if len(parts) >= 6 {
		if parts[4] == "" || (parts[5] != "" && !id.Valid("usr", parts[5])) || (len(parts) == 7 && parts[6] != linkViewOnRead) {
			return linkClaims{}, nil, nil, errLinkMalformed
		}
		c.by, c.uid = parts[4], parts[5]
		c.vor = len(parts) == 7
	}
	return c, payload, mac, nil
}

func linkExpiredError() error {
	return apierr.New(apierr.LinkExpired, "the link has expired; ask for a new one")
}

// linkMakerLive rechecks the credential and returns the current role when it has a person. Legacy tokens without
// by remain valid through their own expiry; this branch may be removed after links.max_ttl has passed since this ships.
func (s *Server) linkMakerLive(ctx context.Context, c linkClaims, n *store.Node) (string, error) {
	now := s.store.Clock()
	switch {
	case strings.HasPrefix(c.by, "s:"):
		hash, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(c.by, "s:"))
		if err != nil || len(hash) == 0 {
			return "", linkExpiredError()
		}
		sess, err := s.store.SessionByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			return "", linkExpiredError()
		}
		if err != nil {
			return "", err
		}
		if !s.sessionLive(sess, now) || sess.UserID != c.uid || sess.AccountID != n.AccountID {
			return "", linkExpiredError()
		}
		if sess.ImpersonatorID != "" && !s.settings().Admin.TenantAccess {
			return "", linkExpiredError()
		}
		if err := s.linkKeyLive(ctx, sess.AccountID, sess.KeyID, now); err != nil {
			return "", err
		}
		p := &auth.Principal{Kind: auth.KindUser, ID: sess.UserID, AccountID: sess.AccountID, UserID: sess.UserID,
			Impersonator: sess.ImpersonatorID}
		roles, err := reachRoles(ctx, s.store, p, []string{n.ID})
		if err != nil {
			if apierr.From(err) != nil {
				return "", linkExpiredError()
			}
			return "", err
		}
		if roles[n.ID] == "" {
			return "", linkExpiredError()
		}
		return roles[n.ID], nil
	case strings.HasPrefix(c.by, "t:") || strings.HasPrefix(c.by, "d:"):
		encoded := c.by[2:]
		body, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil || len(body) > 2048 {
			return "", linkExpiredError()
		}
		var maker linkTokenMaker
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if dec.Decode(&maker) != nil || maker.AccountID != n.AccountID || maker.IssuedAt < 1 || maker.ExpiresAt <= maker.IssuedAt ||
			(c.uid != "" && maker.UserID != c.uid) || (c.by[:2] == "t:" && maker.Device != "") ||
			(c.by[:2] == "d:" && (maker.Device == "" || maker.UserID == "")) || !now.Before(time.UnixMilli(maker.ExpiresAt)) {
			return "", linkExpiredError()
		}
		p := &auth.Principal{Kind: auth.KindAccountKey, ID: maker.MintedBy, AccountID: maker.AccountID}
		if maker.UserID != "" {
			p.Kind, p.ID, p.UserID = auth.KindUser, maker.UserID, maker.UserID
		}
		p.Token = &auth.TokenScope{Folders: maker.Folders, All: maker.All, Node: maker.Node, Write: maker.Write,
			Audience: maker.Audience, MintedBy: maker.MintedBy, IssuedAt: time.UnixMilli(maker.IssuedAt),
			ExpiresAt: time.UnixMilli(maker.ExpiresAt), Device: maker.Device}
		var d *store.Delegation
		if maker.Device != "" {
			d, err = s.store.DeviceAccess(ctx, maker.AccountID, maker.Device, maker.UserID)
		} else {
			d, err = s.store.Delegation(ctx, maker.AccountID, maker.MintedBy, maker.UserID)
		}
		if errors.Is(err, store.ErrNotFound) {
			return "", linkExpiredError()
		}
		if err != nil {
			return "", err
		}
		p = principalOfToken(tokenPayload{AccountID: maker.AccountID, UserID: maker.UserID, MintedBy: maker.MintedBy,
			Folders: maker.Folders, All: maker.All, Node: maker.Node, Permission: map[bool]string{true: permWrite, false: permRead}[maker.Write],
			Audience: maker.Audience, IssuedAt: maker.IssuedAt, ExpiresAt: maker.ExpiresAt}, d)
		if maker.Device != "" {
			p.Token.Device = maker.Device
		}
		if !callerLive(p, d, now) {
			return "", linkExpiredError()
		}
		if maker.Device != "" {
			if err := s.linkKeyLive(ctx, maker.AccountID, d.DeviceKeyID, now); err != nil {
				return "", err
			}
		}
		var role string
		if p.Kind == auth.KindAccountKey {
			rows, err := s.store.ReachRows(ctx, p.AccountID, "", "", []string{n.ID}, p.Token.Node)
			if err != nil {
				return "", err
			}
			for _, row := range rows {
				if row.NodeID == n.ID {
					role = reachRole(p, row)
					break
				}
			}
		} else {
			roles, err := reachRoles(ctx, s.store, p, []string{n.ID})
			if err != nil {
				if apierr.From(err) != nil {
					return "", linkExpiredError()
				}
				return "", err
			}
			role = roles[n.ID]
		}
		if role == "" {
			return "", linkExpiredError()
		}
		return role, nil
	case strings.HasPrefix(c.by, "k:"):
		keyID := strings.TrimPrefix(c.by, "k:")
		key, err := s.store.APIKeyByID(ctx, keyID)
		if errors.Is(err, store.ErrNotFound) {
			return "", linkExpiredError()
		}
		if err != nil {
			return "", err
		}
		if (key.AccountID != "" && key.AccountID != n.AccountID) || key.RevokedAt != nil ||
			(key.ExpiresAt != nil && !now.Before(*key.ExpiresAt)) {
			return "", linkExpiredError()
		}
		return store.RoleManager, nil
	case strings.HasPrefix(c.by, "v:"):
		parts := strings.Split(c.by, ":")
		if len(parts) != 3 || !id.Valid("shl", parts[1]) || !allDigits(parts[2]) {
			return "", linkExpiredError()
		}
		issued, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || issued < 1 {
			return "", linkExpiredError()
		}
		st, err := s.store.ShareLinkStateByID(ctx, c.acc, parts[1])
		if errors.Is(err, store.ErrNotFound) {
			return "", linkExpiredError()
		}
		if err != nil {
			return "", err
		}
		issueTime := time.UnixMilli(issued)
		if !issueTime.After(st.Link.CredentialsAt) || (st.Link.ExpiresAt != nil && !now.Before(*st.Link.ExpiresAt)) || !shareOpenable(st, now) {
			return "", linkExpiredError()
		}
		within, err := s.store.IsWithin(ctx, c.acc, n.ID, st.Link.NodeID)
		if err != nil {
			return "", err
		}
		if !within {
			return "", linkExpiredError()
		}
		return st.Link.Role, nil
	case strings.HasPrefix(c.by, "x:"):
		parts := strings.Split(c.by, ":")
		if len(parts) != 3 || !id.Valid("nod", parts[2]) {
			return "", linkExpiredError()
		}
		hash, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil || len(hash) == 0 {
			return "", linkExpiredError()
		}
		sess, err := s.store.SessionByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			return "", linkExpiredError()
		}
		if err != nil {
			return "", err
		}
		if !s.sessionLive(sess, now) || sess.UserID != c.uid || sess.ImpersonatorID != "" {
			return "", linkExpiredError()
		}
		if err := s.linkKeyLive(ctx, sess.AccountID, sess.KeyID, now); err != nil {
			return "", err
		}
		ok, err := s.store.ExternalLinkAccess(ctx, c.acc, n.ID, parts[2], sess.AccountID, sess.UserID, now)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", linkExpiredError()
		}
		return store.RoleViewer, nil
	default:
		return "", linkExpiredError()
	}
}

// linkKeyLive refuses a link made in a session (or by a terminal) whose starting key has ended, as a revoke does
// (decision 287). A failed key read is returned as it is.
func (s *Server) linkKeyLive(ctx context.Context, accountID, keyID string, now time.Time) error {
	err := startedKeyLive(accountID, keyID, now, func() (*store.APIKey, error) {
		return s.store.AccountAPIKeyByID(ctx, accountID, keyID)
	})
	if errors.Is(err, errStartedKeyEnded) {
		return linkExpiredError()
	}
	return err
}

// errLinkMalformed is a token that is malformed, forged or for content that changed. Callers answer it
// as not_found, so a probe learns nothing from the difference.
var errLinkMalformed = errors.New("not a valid link")

func validDisposition(d string) bool { return d == dispAttachment || d == dispInline }

// allDigits reports whether s is a non-empty run of ASCII digits, the only form an expiry takes.
func allDigits(s string) bool {
	if s == "" || len(s) > 19 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// linkNotFound is the answer to every link that is not valid.
func linkNotFound() error { return notFound("link") }

// linkRequest is the body of POST /nodes/{nod}/links. All fields are optional.
type linkRequest struct {
	CastDuration *int64 `json:"cast_duration"` // media length in seconds, also for its text track
	TTL          *int64 `json:"ttl"`           // seconds
	Disposition  string `json:"disposition"`   // attachment (default) or inline
	// ViewOnRead asks that the maker's view be recorded when the link is first read, not when it is made: a player
	// mints a link ahead for the next track. It changes nothing unless a mint-time view would count.
	ViewOnRead bool `json:"view_on_read"`
}

// linkJSON is the answer to POST /nodes/{nod}/links.
type linkJSON struct {
	URL         string    `json:"url"`
	Disposition string    `json:"disposition"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// externalLinkMaxLife is the longest a signed link an external reader makes may live, whatever the grant has left
// (decision 188): an hour. A grant that outlives the hour still cannot mint a link that does.
const externalLinkMaxLife = time.Hour

// signedLinkLife is the longest a signed link made by this request may live, whatever it asks for: the session's
// refreshed expiry, delegated token, visitor credential, and impersonation end. Each applies only to a
// caller that holds it. Every signed link (the API's, the thumbnail's and the preview's on the content origin) takes
// its lifetime from here, so none outlives the credential it was made with (decisions 41 and 74). A credential that
// has already ended is refused here.
func signedLinkLife(r *http.Request) (time.Duration, error) {
	life := time.Duration(math.MaxInt64)
	p := principalOf(r)
	if sess := sessionOf(r); sess != nil {
		left := time.Until(sess.ExpiresAt).Truncate(time.Second)
		if left < time.Second {
			return 0, apierr.New(apierr.Unauthenticated, "the session has ended; sign in again")
		}
		life = min(life, left)
	}
	if p == nil {
		return life, nil
	}
	if p.Token != nil {
		left := time.Until(p.Token.ExpiresAt).Truncate(time.Second)
		if left < time.Second {
			return 0, apierr.New(apierr.TokenExpired, "the token has expired")
		}
		life = min(life, left)
	}
	// A visitor of a link that anyone can open gets the same cap: its signed links end with its credential.
	if p.Kind == auth.KindShareLink && p.Link != nil {
		left := time.Until(p.Link.ExpiresAt).Truncate(time.Second)
		if left < time.Second {
			return 0, apierr.New(apierr.Unauthenticated, "the credential has expired; open the link again")
		}
		life = min(life, left)
	}
	// An external reader's signed links live at most an hour, and at most as long as the grant (decision 188). A
	// grant that has already ended is refused here, as a credential that has ended is.
	if p.Kind == auth.KindExternal && p.Ext != nil {
		life = min(life, externalLinkMaxLife)
		if p.Ext.ExpiresAt != nil {
			left := time.Until(*p.Ext.ExpiresAt).Truncate(time.Second)
			if left < time.Second {
				return 0, apierr.New(apierr.Unauthenticated, "the grant has expired")
			}
			life = min(life, left)
		}
	}
	// A signed link made while an installation admin is signed in as the user lives no longer than that sign-in-as
	// (decision 41), so the viewer's preview link works and the link does not outlive the admin's hour.
	if p.Impersonator != "" {
		if sess := sessionOf(r); sess != nil {
			left := time.Until(sess.CreatedAt.Add(impersonationTTL)).Truncate(time.Second)
			if left < time.Second {
				return 0, apierr.New(apierr.Unauthenticated, "the impersonation has ended; go back to the admin").
					With("reason", "impersonation_ended")
			}
			life = min(life, left)
		}
	}
	return life, nil
}

// handleCreateLink makes a signed link to a file the caller can read. A ttl above links.max_ttl
// is refused, not shortened, so a caller never gets less than it asked for without knowing it.
func (s *Server) handleCreateLink(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if p == nil {
		return apierr.New(apierr.Unauthenticated, "credentials are required")
	}
	// A visitor's budget is its own: one visitor cannot use up the link's budget for everyone else on it.
	key := string(p.Kind) + ":" + p.ID
	if p.Kind == auth.KindShareLink {
		key += "|" + addressKey(r)
	}
	if err := s.rateLimit("links.create", key); err != nil {
		return err
	}
	var in linkRequest
	if r.ContentLength != 0 { // no body at all takes the defaults
		if err := decodeJSON(w, r, &in); err != nil {
			return err
		}
	}
	// A link is rechecked against its maker's live credential and access on every request, and its TTL
	// is also capped by the remaining credential life.
	lim := s.settings().Links
	ttl, maxTTL := lim.DefaultTTL.D(), lim.MaxTTL.D()
	life, err := signedLinkLife(r)
	if err != nil {
		return err
	}
	ttl, maxTTL = min(ttl, life), min(maxTTL, life)
	if in.CastDuration != nil {
		if !s.settings().Media.Chromecast || in.TTL != nil || *in.CastDuration < 0 || in.Disposition != dispInline {
			return apierr.New(apierr.InvalidRequest, "cast_duration requires Chromecast, nonnegative seconds, inline disposition and no ttl")
		}
		// Bound before converting to time.Duration, even for a caller reporting an arbitrarily long file.
		seconds := min(*in.CastDuration, int64(maxTTL/time.Second))
		ttl = min(maxTTL, max(2*time.Hour, time.Duration(seconds)*time.Second+time.Hour))
	}
	if in.TTL != nil {
		if *in.TTL < 1 {
			return apierr.New(apierr.InvalidRequest, "ttl must be at least 1 second")
		}
		if *in.TTL > int64(maxTTL/time.Second) {
			return apierr.Newf(apierr.InvalidRequest, "ttl may be at most %d seconds", int64(maxTTL/time.Second)).
				With("max_ttl_seconds", int64(maxTTL/time.Second))
		}
		ttl = time.Duration(*in.TTL) * time.Second
	}
	disp := in.Disposition
	if disp == "" {
		disp = dispAttachment
	}
	if !validDisposition(disp) {
		return apierr.New(apierr.InvalidRequest, "disposition must be attachment or inline")
	}
	n, role, err := s.nodeAccess(r, r.PathValue("nod"))
	if err != nil {
		return err
	}
	if n.Kind == store.KindShortcut {
		return apierr.New(apierr.InvalidRequest, "a shortcut cannot be linked; link its target")
	}
	if n.Kind != store.KindFile {
		return apierr.New(apierr.InvalidRequest, "a folder cannot be linked; link a file inside it")
	}
	// A link that downloads is a download the no-download rule forbids; an inline link is allowed.
	restricted, err := s.downloadRestricted(r.Context(), n, role)
	if err != nil {
		return err
	}
	if restricted && !s.linkInlineAllowed(n, disp == dispInline) {
		return errDownloadRestricted()
	}
	// A signed-in person who mints a link counts as a view (decision 51): the web interface opens files through signed
	// links, so a mint is how the person reads the file there. Tokens, keys and admins record nothing (noteView).
	// A link minted ahead (view_on_read) records the view when it is first read instead, and the claim is signed in.
	viewOnRead := in.ViewOnRead && viewCounts(p, n)
	if !viewOnRead {
		s.noteView(p, n)
	}
	expires := time.Now().Add(ttl).Truncate(time.Second)
	c, err := nodeLinkClaims(r, n, disp, expires)
	if err != nil {
		return err
	}
	c.vor = viewOnRead
	base := s.cfg.PublicURL
	if s.cfg.ContentURL != "" {
		base = s.cfg.ContentURL
	}
	// A visitor's signed links are not logged one by one, so a busy link cannot flood the audit log.
	if p.Kind != auth.KindShareLink {
		details := map[string]any{"disposition": disp, "ttl_seconds": int64(ttl / time.Second),
			"expires_at": expires.Format(time.RFC3339)}
		// An external reader's mint names the reader's address and account, so the sharer's audit log says who
		// outside the account made the link (decision 188). The actor is the reader, in the item's account.
		if p.Kind == auth.KindExternal && p.Ext != nil {
			details["reader_email"] = p.Ext.ReaderEmail
			details["reader_account"] = p.Ext.ReaderAccountID
		}
		ctx := r.Context()
		s.atWrite()
		err = s.store.Write(ctx, func(tx *store.Tx) error {
			return tx.InsertAudit(ctx, s.auditEntry(r, n.AccountID, "node.link", n.ID, details, n.FolderID))
		})
		if err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, linkJSON{
		URL:         base + linkPrefix + s.links.sign(c, n.ContentTag),
		Disposition: disp,
		ExpiresAt:   expires,
	})
	return nil
}

// setLinkCORS lets any page read a signed link's answer (decision 269). A link is a capability: whoever holds it can
// fetch it without a browser, so "*" claims nothing new. The in-browser decoder's frame has an opaque origin and asks
// with Origin: null; echoing null instead would admit every sandboxed frame on the web while hiding that. No
// Access-Control-Allow-Credentials, ever: a link needs no cookie and reads none.
func setLinkCORS(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges, ETag")
}

// handleLinkPreflight answers a browser's CORS preflight for a signed link: a player that asks for a range the
// browser does not count as simple sends one first. It reads no token and no database.
func (s *Server) handleLinkPreflight(w http.ResponseWriter, r *http.Request) error {
	h := w.Header()
	setLinkCORS(h)
	h.Set("Access-Control-Allow-Methods", "GET, HEAD")
	h.Set("Access-Control-Allow-Headers", "Range")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleGetLink serves the file a signed link names. The bearer link needs no request credential and reads no cookie;
// newer links also recheck the maker's credential and the maker's current file access. The token must verify against the
// node's current content tag, must not have expired, and the account must be active.
func (s *Server) handleGetLink(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Referrer-Policy", "no-referrer")
	setLinkCORS(w.Header())
	// Charged before the token is parsed or the database is read: a flood of guesses costs
	// little, and a player's seeks come from one address.
	if err := s.rateLimitAddr("links.serve", r); err != nil {
		return err
	}
	ctx := r.Context()
	c, payload, mac, err := parseLinkToken(r.PathValue("token"))
	if err != nil {
		return linkNotFound()
	}
	// A zip link names a stored zip, not a node, so it is served before any node is read (decision 192).
	if c.disp == dispZip {
		return s.serveZipLink(w, r, c, payload, mac)
	}
	n, err := s.store.Node(ctx, c.acc, c.nod)
	if errors.Is(err, store.ErrNotFound) || (err == nil && n.Kind != store.KindFile) {
		return linkNotFound()
	}
	if err != nil {
		return err
	}
	if !s.links.verify(payload, mac, n.ContentTag) {
		return linkNotFound()
	}
	// Trashing a file does not change its SHA-256, so the link's MAC still checks. A link to a file in the trash
	// is refused here, so the link stops working the moment the file is trashed.
	self, above, err := s.store.TrashState(ctx, n.AccountID, n.ID)
	if err != nil {
		return err
	}
	if self || above {
		return linkNotFound()
	}
	if !time.Now().Before(time.Unix(c.exp, 0)) {
		return apierr.New(apierr.LinkExpired, "the link has expired; ask for a new one")
	}
	acc, err := s.store.Account(ctx, c.acc)
	if errors.Is(err, store.ErrNotFound) {
		return linkNotFound()
	}
	if err != nil {
		return err
	}
	switch acc.Status {
	case store.AccountActive:
	case store.AccountSuspended:
		return apierr.New(apierr.AccountSuspended, "the account is suspended")
	default:
		return linkNotFound()
	}
	if c.by != "" {
		role, err := s.linkMakerLive(ctx, c, n)
		if err != nil {
			return err
		}
		if c.disp == dispAttachment || c.disp == dispInline || strings.HasPrefix(c.disp, previewDispPrefix) {
			restricted, err := s.downloadRestricted(ctx, n, role)
			if err != nil {
				return err
			}
			if restricted && (strings.HasPrefix(c.disp, previewDispPrefix) || !s.linkInlineAllowed(n, c.disp == dispInline)) {
				return linkExpiredError()
			}
		}
	}
	// A thumbnail link (thumb_<size>) names a derived file, not the contents.
	if strings.HasPrefix(c.disp, thumbDispPrefix) {
		s.noteLinkView(r, c, n)
		return s.serveThumbLink(w, r, n, c.disp)
	}
	// A preview link (preview_<format>) names a converted file, which only the server signs (decision 37).
	if strings.HasPrefix(c.disp, previewDispPrefix) {
		s.noteLinkView(r, c, n)
		return s.serveConvertedLink(w, r, n, c.disp)
	}
	// With content_url set, an inline link to a no-download file is served on the content origin only (sec1, decision
	// 84). On the main origin the inline answer would become an attachment, a download the rule forbids, so the
	// link is refused there with the answer of a bad link, and no bytes are sent.
	if c.disp == dispInline && s.cfg.ContentURL != "" && !s.onContentHost(r) {
		restricted, err := s.store.NoDownloadApplies(ctx, n.AccountID, n.ID)
		if err != nil {
			return err
		}
		if restricted {
			return errBadLink
		}
	}
	s.noteLinkView(r, c, n)
	return s.serveFile(w, r, n, c.disp == dispInline, corpCrossOrigin)
}

// noteLinkView records the maker's view of n when the link carries the view-on-read claim and every check has passed.
// A HEAD request is not a view. noteView's gate keeps range requests and seeks from adding a write after the first.
func (s *Server) noteLinkView(r *http.Request, c linkClaims, n *store.Node) {
	if !c.vor || c.uid == "" || r.Method != http.MethodGet {
		return
	}
	s.noteView(&auth.Principal{Kind: auth.KindUser, ID: c.uid, UserID: c.uid, AccountID: c.acc}, n)
}

// serveZipLink sends the stored zip a zip link names. It needs no credential and reads no cookie: the token is the
// capability. The zip must be a link visitor's, ready and unexpired; the token must verify against the zip's SHA-256
// and not have expired; the account must be active; and the link that made the zip must still be open, with every root
// still reachable and unrestricted. Each failure is the answer a bad link gets, so a probe learns nothing (decision 192).
func (s *Server) serveZipLink(w http.ResponseWriter, r *http.Request, c linkClaims, payload, mac []byte) error {
	ctx := r.Context()
	z, err := s.store.Zip(ctx, c.acc, c.nod)
	if errors.Is(err, store.ErrNotFound) {
		return linkNotFound()
	}
	if err != nil {
		return err
	}
	if z.CreatedKind != string(auth.KindShareLink) || z.State != store.ZipReady || !time.Now().Before(z.ExpiresAt) {
		return linkNotFound()
	}
	if !s.links.verify(payload, mac, z.SHA256) {
		return linkNotFound()
	}
	if !time.Now().Before(time.Unix(c.exp, 0)) {
		return apierr.New(apierr.LinkExpired, "the link has expired; ask for a new one")
	}
	acc, err := s.store.Account(ctx, c.acc)
	if errors.Is(err, store.ErrNotFound) {
		return linkNotFound()
	}
	if err != nil {
		return err
	}
	switch acc.Status {
	case store.AccountActive:
	case store.AccountSuspended:
		return apierr.New(apierr.AccountSuspended, "the account is suspended")
	default:
		return linkNotFound()
	}
	maker, err := s.zipMaker(ctx, z, zipPayload{})
	if err != nil {
		return linkNotFound()
	}
	var name string
	for i, root := range z.Roots {
		n, role, err := nodeAccessWith(ctx, s.store, maker, root)
		if err != nil {
			return linkNotFound()
		}
		restricted, err := s.copyRestricted(ctx, s.store, n, role)
		if err != nil {
			return err
		}
		if restricted {
			return linkNotFound()
		}
		if i == 0 && len(z.Roots) == 1 {
			name = n.Name + ".zip"
		}
	}
	if name == "" {
		name = "download.zip"
	}
	return s.serveZipFile(w, r, z, name, corpCrossOrigin)
}

// contentGate refuses, on the content origin, every request that is not for a signed link or a clean reader asset. That
// origin has no API or session: reader assets are served by the web handler, and cookies are never used for them.
func (s *Server) contentGate(next http.Handler) http.Handler {
	if s.contentHost == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.onContentHost(r) && !isLinkPath(r.URL.Path) && !isReaderPath(r.URL) {
			s.writeError(w, r, apierr.New(apierr.NotFound, "no such endpoint"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isReaderPath accepts only unescaped, clean paths under /reader/ for the web reader's static assets.
func isReaderPath(u *url.URL) bool {
	p := u.Path
	escaped := u.EscapedPath()
	return strings.HasPrefix(p, "/reader/") && path.Clean(p) == p && !strings.Contains(p, "..") &&
		!strings.Contains(p, "//") && !strings.Contains(p, `\`) && !strings.Contains(escaped, "%")
}

// isLinkPath reports whether p is the path of one signed link, with no dot segments.
func isLinkPath(p string) bool {
	return strings.HasPrefix(p, linkPrefix) && len(p) > len(linkPrefix) && !strings.Contains(p[len(linkPrefix):], "/") &&
		!strings.Contains(p, "..") && !strings.Contains(p, "//")
}
