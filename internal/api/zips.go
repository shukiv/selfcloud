// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/jobs"
	"github.com/shukiv/selfcloud/internal/names"
	"github.com/shukiv/selfcloud/internal/store"
)

// A stored zip (design section 14, slice s2, decision 35) is made by a job of kind node.zip, targeting the zip's row.
// The job reads the tree once, as a snapshot, before the first byte is written: the plan holds every entry, with the
// blob it reads, so the zip shows the tree as it was at snapshot_at. Its file is written as it goes, and the job
// yields its turn after zipYieldAfter (decision 34's model). The writer, the open file and the plan are kept in memory
// between turns, because archive/zip keeps the central directory until Close and cannot reopen a partial file. A
// restart loses them: the job then starts again from the snapshot, and removes the partial file.

const (
	jobZip = "node.zip"
	// zipMaxRoots is how many nodes one zip request may name.
	zipMaxRoots = 1000
	// zipMaxPath is the longest path an entry may have, in bytes. Longer ones fail the zip: none is cut silently.
	zipMaxPath = 4096
	// zipYieldAfter is how long a zip job runs in one turn before it yields the runner to the queue.
	zipYieldAfter = 30 * time.Second
)

// zipPayload is what a zip job carries: the caller it runs for. Its access is checked as that caller, every turn.
type zipPayload struct {
	Actor actorPayload `json:"actor"`
	// Link is the link that made the zip, for a link visitor's zip. The job re-reads that link's state every turn, so
	// the zip is made only while the link is open (decision 192). It is "" for a signed-in caller's zip.
	Link string `json:"link,omitempty"`
}

// zipMaker is the caller a zip job runs for, re-read live. A link visitor's zip runs as its link: the link must still
// exist, not be a drop link, and still be openable, and the zip must have been made after the link's current
// credentials, or the zip is refused. A signed-in caller's zip runs as the caller its payload records (decision 192).
func (s *Server) zipMaker(ctx context.Context, z *store.Zip, pl zipPayload) (*auth.Principal, error) {
	if z.CreatedKind != string(auth.KindShareLink) {
		return jobPrincipal(pl.Actor, z.AccountID), nil
	}
	linkID := pl.Link
	if linkID == "" {
		linkID = z.CreatedBy
	}
	st, err := s.store.ShareLinkStateByID(ctx, z.AccountID, linkID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierr.New(apierr.Forbidden, zipRefusedGone)
	}
	if err != nil {
		return nil, err
	}
	if st.Link.UploadOnly || !shareOpenable(st, time.Now()) {
		return nil, apierr.New(apierr.Forbidden, zipRefusedGone)
	}
	// A rotation of the link's credentials ends the zips its old ones made. A row a race left behind is refused
	// here too, so it can neither run, be linked nor be served (decision 205).
	if !z.CreatedAt.After(st.Link.CredentialsAt) {
		return nil, apierr.New(apierr.Forbidden, zipRefusedGone)
	}
	return &auth.Principal{Kind: auth.KindShareLink, ID: st.Link.ID, AccountID: st.Link.AccountID,
		Link: &auth.LinkScope{Node: st.Link.NodeID, Role: store.RoleViewer}}, nil
}

// zipEntry is one entry of a zip's plan: a directory, or a file with the node whose blob it reads.
type zipEntry struct {
	name string
	dir  bool
	node *store.Node
	mod  time.Time
}

// zipWork is a zip being made, kept in memory between the turns of its job.
type zipWork struct {
	file     *os.File
	zw       *zip.Writer
	sum      hash.Hash
	count    *zipCounter
	plan     []zipEntry
	cursor   int
	reserved int64
	skipped  int
	partPath string
	acc      string
	id       string
	caller   *auth.Principal
	roots    int
}

// zipCounter counts the bytes the zip writes, and feeds them to the hash.
type zipCounter struct {
	w io.Writer
	n int64
}

func (c *zipCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// zipRegistry is the zips being made, by zip ID. A job is run by one goroutine at a time, but requests and the sweep
// read the server beside it, so the map has a lock.
type zipRegistry struct {
	mu    sync.Mutex
	works map[string]*zipWork
	plans map[string]*zipPlanner // plans still being walked, kept between the turns of their jobs
}

func (r *zipRegistry) plan(zipID string) *zipPlanner {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.plans[zipID]
}

func (r *zipRegistry) putPlan(zipID string, pl *zipPlanner) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.plans == nil {
		r.plans = map[string]*zipPlanner{}
	}
	r.plans[zipID] = pl
}

func (r *zipRegistry) dropPlan(zipID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.plans, zipID)
}

func (r *zipRegistry) get(zipID string) *zipWork {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.works[zipID]
}

func (r *zipRegistry) put(w *zipWork) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.works == nil {
		r.works = map[string]*zipWork{}
	}
	r.works[w.id] = w
}

func (r *zipRegistry) drop(zipID string) *zipWork {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.works[zipID]
	delete(r.works, zipID)
	delete(r.plans, zipID)
	return w
}

// zipStage is the fault-injection point of a zip job. Production never sets it.
func (s *Server) zipStage(stage string) error {
	if s.zipFault != nil {
		return s.zipFault(stage)
	}
	return nil
}

// errZipDisk is the refusal when the stored zips would pass zip.max_disk.
func errZipDisk() error {
	return apierr.New(apierr.StorageFull, "the stored zips would fill the disk budget; ask again once some have expired").
		With("reason", "zip_disk")
}

// errZipAccountDisk is the refusal when one account's stored zips would pass its share of zip.max_disk. It is not
// the installation's refusal: the reason says which share is full.
func errZipAccountDisk() error {
	return apierr.New(apierr.StorageFull, "this account's stored zips would pass its disk share; ask again once some have expired").
		With("reason", "zip_account_disk")
}

// zipDiskBudgets are the disk budgets a zip is held to: the whole installation and account shares for a signed-in
// caller's zip, half of each for a link visitor's. The usage they are checked against is the full usage, so a visitor
// never crowds out the members' zips (decision 192).
func (s *Server) zipDiskBudgets(z *store.Zip) (maxDisk, maxAccount int64) {
	maxDisk = int64(s.cfg.Zip.MaxDisk)
	maxAccount = int64(s.cfg.Zip.MaxDiskPerAccount)
	if z.CreatedKind == string(auth.KindShareLink) {
		maxDisk /= 2
		maxAccount /= 2
	}
	return maxDisk, maxAccount
}

// handleCreateZip queues a zip of the nodes named. Each root must be readable by the caller and must not be restricted
// by its no-download rule (the copy's rule). A shortcut is not zipped: zip its target.
func (s *Server) handleCreateZip(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Nodes []string `json:"nodes"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if len(in.Nodes) < 1 || len(in.Nodes) > zipMaxRoots {
		return apierr.Newf(apierr.InvalidRequest, "nodes must name between 1 and %d items", zipMaxRoots)
	}
	seen := make(map[string]bool, len(in.Nodes))
	for _, nid := range in.Nodes {
		if !id.Valid("nod", nid) {
			return apierr.New(apierr.InvalidRequest, "nodes must hold node IDs")
		}
		if seen[nid] {
			return apierr.New(apierr.InvalidRequest, "a node is named twice")
		}
		seen[nid] = true
	}
	p := principalOf(r)
	visitor := p != nil && p.Kind == auth.KindShareLink
	if visitor {
		// A visitor's zip requests are limited per client address, before any read: a busy link cannot spend the
		// signed-in callers' budget, and one address cannot flood the queue (decision 192).
		if err := s.rateLimit("zip.create.visitor", addressKey(r)); err != nil {
			return err
		}
	} else if err := s.rateLimit("zip.create", string(p.Kind)+":"+p.ID); err != nil {
		return err
	}
	acc := ""
	for _, nid := range in.Nodes {
		n, role, err := s.nodeAccess(r, nid)
		if err != nil {
			return err
		}
		if n.Kind == store.KindShortcut {
			return apierr.New(apierr.InvalidRequest, "a shortcut is not zipped; zip the item it points to").
				With("reason", "shortcut")
		}
		restricted, err := s.copyRestricted(r.Context(), s.store, n, role)
		if err != nil {
			return err
		}
		if restricted {
			return errDownloadRestricted()
		}
		acc = n.AccountID
	}
	ctx := r.Context()
	now := store.Now()
	var job *store.Job
	s.atWrite()
	var err error
	if visitor {
		err = s.store.Write(ctx, func(tx *store.Tx) error {
			j, werr := s.insertVisitorZip(ctx, tx, p, acc, in.Nodes, now)
			if werr != nil {
				return werr
			}
			job = j
			return nil
		})
	} else {
		err = s.store.Write(ctx, func(tx *store.Tx) error {
			j, werr := s.insertMemberZip(ctx, tx, p, acc, in.Nodes, now)
			if werr != nil {
				return werr
			}
			job = j
			return nil
		})
	}
	if err != nil {
		return err
	}
	s.jobs.Wake()
	w.Header().Set("Location", "/api/v1/jobs/"+job.ID)
	writeJSON(w, http.StatusAccepted, toJobJSON(job))
	return nil
}

// insertMemberZip queues a signed-in caller's zip, inside the create write, after the caller's, the account's and the
// installation's unfinished-zip caps. The visitors' zips are counted apart, so none of these caps spends their budget.
func (s *Server) insertMemberZip(ctx context.Context, tx *store.Tx, p *auth.Principal, acc string, nodes []string, now time.Time) (*store.Job, error) {
	mine, err := s.store.CountPendingZips(ctx, acc, p.ID)
	if err != nil {
		return nil, err
	}
	if mine >= s.cfg.Zip.MaxPerPrincipal {
		return nil, apierr.Newf(apierr.Conflict, "you may have %d unfinished zips at once; wait for one to finish", s.cfg.Zip.MaxPerPrincipal).
			With("reason", "too_many_zips")
	}
	all, err := s.store.CountPendingZips(ctx, acc, "")
	if err != nil {
		return nil, err
	}
	if all >= s.cfg.Zip.MaxPerAccount {
		return nil, apierr.Newf(apierr.Conflict, "the account may have %d unfinished zips at once; wait for one to finish", s.cfg.Zip.MaxPerAccount).
			With("reason", "too_many_zips_account")
	}
	total, err := s.store.CountAllPendingZips(ctx)
	if err != nil {
		return nil, err
	}
	if total >= s.cfg.Zip.MaxUnfinished {
		busy := apierr.New(apierr.RateLimited, "the server is making its maximum number of zips; ask again shortly")
		busy.RetryAfter = 30 * time.Second
		return nil, busy
	}
	return s.queueZip(ctx, tx, p, acc, nodes, now, "")
}

// insertVisitorZip queues a link visitor's zip, inside the create write. The link is re-read here: a credential
// issued before its current credentials is refused, so a create racing a rotation makes nothing (decision 205).
// A link has one live zip: the same roots reuse it, other roots are refused while it lives. The account's visitors
// share a cap of their own (decision 192).
func (s *Server) insertVisitorZip(ctx context.Context, tx *store.Tx, p *auth.Principal, acc string, nodes []string, now time.Time) (*store.Job, error) {
	st, err := tx.ShareLinkStateByID(ctx, acc, p.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("link")
	}
	if err != nil {
		return nil, err
	}
	// The presented credential must have been issued after the link's current credentials, judged on this read:
	// a rotation that landed after the credential was checked ends it here, and no zip is made for it.
	if !p.Link.IssuedAt.After(st.Link.CredentialsAt) {
		return nil, notFound("link")
	}
	// A zip made in the very millisecond of a rotation is not already void: its creation is judged at the
	// precision the store keeps and bumped past the credentials, as a credential's issue time is
	// (issueShareCredential).
	now = now.Truncate(time.Millisecond)
	if !now.After(st.Link.CredentialsAt) {
		now = st.Link.CredentialsAt.Add(time.Millisecond)
	}
	live, err := s.store.LiveZipOfLink(ctx, acc, p.ID, now)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	// Only a zip made after the link's current credentials is live for reuse: one a rotation left behind is dead.
	if live != nil && live.CreatedAt.After(st.Link.CredentialsAt) {
		if sameZipRoots(live.Roots, nodes) {
			return s.store.JobByTarget(ctx, acc, jobZip, live.ID)
		}
		return nil, apierr.New(apierr.Conflict, "this link already has a zip of other items; wait for it to expire").
			With("reason", "too_many_zips_link")
	}
	n, err := s.store.CountLiveVisitorZips(ctx, acc, now)
	if err != nil {
		return nil, err
	}
	if n >= s.cfg.Zip.VisitorMaxPerAccount {
		return nil, apierr.Newf(apierr.Conflict, "the account's visitors may have %d zips at once; wait for one to expire",
			s.cfg.Zip.VisitorMaxPerAccount).With("reason", "too_many_zips_account")
	}
	return s.queueZip(ctx, tx, p, acc, nodes, now, p.ID)
}

// queueZip inserts a pending zip and its job. link is the link that made it, for a visitor's zip, or "" for a member's.
func (s *Server) queueZip(ctx context.Context, tx *store.Tx, p *auth.Principal, acc string, nodes []string, now time.Time, link string) (*store.Job, error) {
	zipID := id.New("zip")
	z := &store.Zip{ID: zipID, AccountID: acc, CreatedBy: p.ID, CreatedKind: string(p.Kind), CreatedCred: zipCred(p),
		CreatedAt: now, Roots: nodes}
	if err := tx.InsertZip(ctx, z); err != nil {
		return nil, err
	}
	body, err := json.Marshal(zipPayload{Actor: actorOf(p), Link: link})
	if err != nil {
		return nil, err
	}
	job := &store.Job{ID: id.New("job"), AccountID: acc, Kind: jobZip, Target: zipID, Status: store.JobQueued,
		Payload: string(body), CreatedAt: now, UpdatedAt: now}
	if err := tx.InsertJob(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// sameZipRoots reports whether two root lists name the same nodes in the same order.
func sameZipRoots(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// zipOwner returns the zip of the caller's account that the caller made, or not_found. A zip is for its maker only:
// another member of the account, and an admin, get the same answer as for a zip that does not exist.
func (s *Server) zipOwner(r *http.Request) (*store.Zip, *auth.Principal, error) {
	p := principalOf(r)
	zipID := r.PathValue("zip")
	if !id.Valid("zip", zipID) || p == nil || p.AccountID == "" {
		return nil, nil, notFound("zip")
	}
	z, err := s.store.Zip(r.Context(), p.AccountID, zipID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, notFound("zip")
	}
	if err != nil {
		return nil, nil, err
	}
	if z.CreatedBy != p.ID || z.CreatedKind != string(p.Kind) || z.CreatedCred != zipCred(p) {
		return nil, nil, notFound("zip")
	}
	return z, p, nil
}

// handleGetZip sends a finished zip to its maker. Access is checked on every call, including a Range resume: each root
// must still be readable by the caller and not trashed, and the no-download rule is checked too, with the copy rule the
// create route uses (decision 117, which supersedes decision 35 on this point). So a zip the caller could not make now is
// not sent. This runs before the preconditions and Range handling, so a 304 or a 206 cannot leak the zip. A zip that is
// not ready yet answers 202.
func (s *Server) handleGetZip(w http.ResponseWriter, r *http.Request) error {
	z, p, err := s.zipOwner(r)
	if err != nil {
		return err
	}
	switch z.State {
	case store.ZipPending:
		w.Header().Set("Retry-After", "5")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, map[string]string{"state": "pending"})
		return nil
	case store.ZipReady:
	default:
		return notFound("zip")
	}
	if !z.ExpiresAt.After(store.Now()) {
		return notFound("zip")
	}
	var name string
	for i, root := range z.Roots {
		n, role, err := nodeAccessWith(r.Context(), s.store, p, root)
		if err != nil {
			return err
		}
		restricted, err := s.copyRestricted(r.Context(), s.store, n, role)
		if err != nil {
			return err
		}
		if restricted {
			return errDownloadRestricted()
		}
		if i == 0 && len(z.Roots) == 1 {
			name = n.Name + ".zip"
		}
	}
	if name == "" {
		name = "download.zip"
	}
	return s.serveZipFile(w, r, z, name, corpSameOrigin)
}

// serveZipFile sends a ready zip's file, with its validators, Range handling and disposition. corp is the
// Cross-Origin-Resource-Policy: the member route is same-origin, a signed zip link cross-origin (decision 192).
func (s *Server) serveZipFile(w http.ResponseWriter, r *http.Request, z *store.Zip, name, corp string) error {
	path, err := s.zipFiles.Path(z.AccountID, z.ID)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return apierr.Wrap(apierr.Internal, "the zip's file is missing", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return apierr.Wrap(apierr.Internal, "the zip's file cannot be read", err)
	}
	if fi.Size() != z.Size {
		return apierr.Wrap(apierr.Internal, "the zip's file does not match its size",
			fmt.Errorf("zip %s holds %d bytes, the row says %d", z.ID, fi.Size(), z.Size))
	}
	etag := `"` + z.SHA256 + `"`
	mod := z.SnapshotAt.UTC().Truncate(time.Second)
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", contentCSP)
	h.Set("Cross-Origin-Resource-Policy", corp)
	h.Set("X-Selfcloud-Skipped", strconv.Itoa(z.Skipped))
	status, err := preconditions(r, etag, mod)
	if err != nil {
		return err
	}
	if status == http.StatusNotModified {
		setValidators(h, etag, mod)
		w.WriteHeader(status)
		return nil
	}
	if err := applyRange(h, r, etag, mod, z.Size); err != nil {
		return err
	}
	setValidators(h, etag, mod)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", contentDisposition(dispAttachment, name))
	s.serveDownload(w, r, name, mod, f)
	return nil
}

// handleDeleteZip removes a finished zip now, rather than at its expiry. A zip still being made is refused.
func (s *Server) handleDeleteZip(w http.ResponseWriter, r *http.Request) error {
	z, _, err := s.zipOwner(r)
	if err != nil {
		return err
	}
	if z.State == store.ZipPending {
		return apierr.New(apierr.Conflict, "the zip is still being made; delete it when it is ready").With("reason", "zip_pending")
	}
	s.atWrite()
	err = s.store.Write(r.Context(), func(tx *store.Tx) error {
		_, err := tx.DeleteZip(r.Context(), z.AccountID, z.ID)
		return err
	})
	if err != nil {
		return err
	}
	if err := s.zipFiles.Remove(z.AccountID, z.ID); err != nil {
		s.log.Warn("cannot remove a zip file", "zip", z.ID, "account", z.AccountID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// handleCreateZipLink signs a download link to a link visitor's finished zip. Only the link that made the zip may link
// it, and only a visitor's zip has one: a signed-in caller's zip is downloaded through the member route. The zip must
// be ready and unexpired, and every root is re-checked as the maker. The link lives no longer than the visitor's
// credential or the zip itself, whichever ends first (decision 192).
func (s *Server) handleCreateZipLink(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	zipID := r.PathValue("zip")
	if !id.Valid("zip", zipID) || p == nil || p.AccountID == "" {
		return notFound("zip")
	}
	z, err := s.store.Zip(r.Context(), p.AccountID, zipID)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("zip")
	}
	if err != nil {
		return err
	}
	if z.CreatedBy != p.ID || z.CreatedKind != string(p.Kind) || z.CreatedCred != zipCred(p) {
		return notFound("zip")
	}
	if z.CreatedKind != string(auth.KindShareLink) {
		return apierr.New(apierr.Forbidden, "only a link visitor's zip has a signed zip link").With("reason", "visitor_only")
	}
	switch z.State {
	case store.ZipPending:
		e := apierr.New(apierr.Conflict, "the zip is still being made; ask for its link when it is ready").With("reason", "zip_not_ready")
		e.RetryAfter = 2 * time.Second
		return e
	case store.ZipFailed:
		return apierr.New(apierr.Conflict, "the zip could not be made; ask for a new one").With("reason", "zip_failed")
	}
	if !time.Now().Before(z.ExpiresAt) {
		return notFound("zip")
	}
	ctx := r.Context()
	maker, err := s.zipMaker(ctx, z, zipPayload{})
	if err != nil {
		return notFound("zip")
	}
	for _, root := range z.Roots {
		n, role, err := nodeAccessWith(ctx, s.store, maker, root)
		if err != nil {
			return notFound("zip")
		}
		restricted, err := s.copyRestricted(ctx, s.store, n, role)
		if err != nil {
			return err
		}
		if restricted {
			return errDownloadRestricted()
		}
	}
	life, err := signedLinkLife(r)
	if err != nil {
		return err
	}
	ttl := min(life, time.Until(z.ExpiresAt))
	expires := time.Now().Add(ttl).Truncate(time.Second)
	c := linkClaims{nod: z.ID, acc: z.AccountID, disp: dispZip, exp: expires.Unix()}
	base := s.cfg.PublicURL
	if s.cfg.ContentURL != "" {
		base = s.cfg.ContentURL
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expires_at"`
	}{URL: base + linkPrefix + s.links.sign(c, z.SHA256), ExpiresAt: expires})
	return nil
}

// releaseLinkZips removes the zips a link made, in the transaction that ends the link or rotates its credentials:
// their rows go with it. The zip IDs it returns still have their files; the caller removes them with discardZipFiles
// once the transaction has committed, as a drop link's open uploads are released (decisions 192, 205).
func (s *Server) releaseLinkZips(ctx context.Context, tx *store.Tx, accountID, linkID string) ([]string, error) {
	ids, err := s.store.ZipIDsOfLink(ctx, accountID, linkID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := tx.DeleteZip(ctx, accountID, id); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// discardZipFiles removes the files of zips whose rows a committed write has already removed. A file that cannot be
// removed is logged and left for the zip sweep's orphan pass (decision 192).
func (s *Server) discardZipFiles(accountID string, zipIDs []string) {
	for _, id := range zipIDs {
		if err := s.zipFiles.Remove(accountID, id); err != nil {
			s.log.Warn("cannot remove a zip file", "zip", id, "error", err)
		}
	}
}

// runZipJob makes a zip. It is safe to run again from the start: a job whose state is gone starts over.
func (s *Server) runZipJob(ctx context.Context, job *store.Job) error {
	z, err := s.store.Zip(ctx, job.AccountID, job.Target)
	if errors.Is(err, store.ErrNotFound) {
		// The row is gone (its link ended): the plan and the open file kept for it are released.
		if w := s.zips.drop(job.Target); w != nil && w.file != nil {
			_ = w.file.Close()
		}
		return nil
	}
	if err != nil {
		return err
	}
	switch z.State {
	case store.ZipReady:
		return nil
	case store.ZipFailed:
		return errors.New("the zip failed: " + z.Error)
	}
	var pl zipPayload
	if err := json.Unmarshal([]byte(job.Payload), &pl); err != nil {
		return fmt.Errorf("zip job payload: %w", err)
	}
	// The maker is re-read live at the start of every turn: a link visitor's zip is made only while its link is open.
	p, err := s.zipMaker(ctx, z, pl)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.zipFailed(ctx, z, s.zips.get(z.ID), err)
	}
	defer s.zipRecover(ctx, z)
	// Each turn checks the caller first, as a copy's batch does: a caller revoked since the last turn gets no zip.
	if err := s.zipGuard(ctx, z, p); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.zipFailed(ctx, z, s.zips.get(z.ID), err)
	}
	work := s.zips.get(z.ID)
	if work == nil {
		work, err = s.startZip(ctx, z, p)
		if err != nil {
			if errors.Is(err, jobs.ErrYield) {
				return err // the plan walk used its turn; the next turn goes on where it stopped
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.zipFailed(ctx, z, nil, err)
		}
	}
	// A turn writes at least one entry before it may yield, so a job always makes progress, however small zipYield is.
	deadline := time.Now().Add(s.zipYield)
	turnStart := work.cursor
	for work.cursor < len(work.plan) {
		if err := ctx.Err(); err != nil {
			return err // a shutdown keeps the row pending; the next start makes the zip again
		}
		if work.cursor > turnStart && time.Now().After(deadline) {
			if err := s.zipGuard(ctx, z, p); err != nil {
				return s.zipFailed(ctx, z, work, err)
			}
			return jobs.ErrYield
		}
		if err := s.zipStage("entry"); err != nil {
			return s.zipFailed(ctx, z, work, err)
		}
		if err := s.writeZipEntry(z.AccountID, work, work.plan[work.cursor]); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.zipFailed(ctx, z, work, err)
		}
		work.cursor++
	}
	if err := s.zipGuard(ctx, z, p); err != nil {
		return s.zipFailed(ctx, z, work, err)
	}
	if err := s.zipStage("publish"); err != nil {
		return s.zipFailed(ctx, z, work, err)
	}
	return s.publishZip(ctx, z, work)
}

// zipRefusedGone is the refusal of a zip whose caller is no longer live. Like the copy's, it is the job's failure.
const zipRefusedGone = "the caller of this zip no longer has access; no zip was made"

// zipGuard checks that the caller is still live, and that every root is still readable and not restricted. It runs at
// the start and the end of each turn, and before publish, as copyGuard does for a copy: a caller who lost access
// mid-job gets no zip.
func (s *Server) zipGuard(ctx context.Context, z *store.Zip, p *auth.Principal) error {
	// A link visitor has no delegation to check: its liveness is the link's, re-read by zipMaker each turn and before
	// publish. Its roots are still checked against the link's scope (decision 192).
	if p.Kind != auth.KindShareLink {
		if err := callerActive(ctx, s.store, p, z.AccountID, zipRefusedGone); err != nil {
			return err
		}
	}
	for _, root := range z.Roots {
		n, role, err := nodeAccessWith(ctx, s.store, p, root)
		if err != nil {
			return err
		}
		restricted, err := s.copyRestricted(ctx, s.store, n, role)
		if err != nil {
			return err
		}
		if restricted {
			return errDownloadRestricted()
		}
	}
	return nil
}

// startZip reads the snapshot, checks the disk budget, and opens the partial file. Nothing is written before the
// snapshot is complete and within its limits.
// startZipWrite makes the zip's start write. The pieces still arriving hold the disk in memory. Their lock is taken
// before the write, never inside it, so the bytes read here are the ones the pieces hold while the zip reserves. The
// lock is released by a deferred call, so a panic in the write does not leave it held.
func (s *Server) startZipWrite(ctx context.Context, z *store.Zip, total int64, entries, skipped int, now time.Time) error {
	s.oneFlight.mu.Lock()
	defer s.oneFlight.mu.Unlock()
	maxDisk, maxAccount := s.zipDiskBudgets(z)
	fits := func(ready, reserved int64) bool { return ready+reserved+total <= maxDisk }
	return s.store.Write(ctx, func(tx *store.Tx) error {
		// A restarted run counts its own earlier reservation nowhere (decision 120): it is released first, inside this
		// write, and the write rolls back if it is refused.
		if err := tx.ClearZipReservation(ctx, z.ID); err != nil {
			return err
		}
		ready, reserved, err := tx.ZipDiskUse(ctx)
		if err != nil {
			return err
		}
		if !fits(ready, reserved) {
			return errZipDisk()
		}
		aReady, aReserved, err := tx.ZipDiskUseOf(ctx, z.AccountID)
		if err != nil {
			return err
		}
		if aReady+aReserved+total > maxAccount {
			return errZipAccountDisk()
		}
		// The disk must hold what every unfinished writer still needs and this zip's full reservation (decision 120).
		// It is checked before the reservation is written, so a refused zip reserves nothing.
		if err := s.checkDiskTx(ctx, tx, z.AccountID, total, s.oneFlight.total, false); err != nil {
			return err
		}
		return tx.SetZipSnapshot(ctx, z.ID, total, entries, skipped, now)
	})
}

func (s *Server) startZip(ctx context.Context, z *store.Zip, p *auth.Principal) (*zipWork, error) {
	// The walk of the tree takes turns as the write loop does: it keeps its place between them.
	pl := s.zips.plan(z.ID)
	if pl == nil {
		pl = s.newZipPlanner(z, p)
		s.zips.putPlan(z.ID, pl)
	}
	pl.z, pl.p = z, p
	done, err := pl.run(ctx, time.Now().Add(s.zipYield))
	if err != nil || !done {
		if err != nil {
			s.zips.dropPlan(z.ID)
			return nil, err
		}
		return nil, jobs.ErrYield
	}
	s.zips.dropPlan(z.ID)
	plan, skipped, total := pl.plan, pl.skipped, pl.total
	now := store.Now()
	fits := func(ready, reserved int64) bool { return ready+reserved+total <= int64(s.cfg.Zip.MaxDisk) }
	if ready, reserved, err := s.store.ZipDiskUse(ctx); err != nil {
		return nil, err
	} else if !fits(ready, reserved) {
		// Expired zips go first. Only the sweep's own pass removes them, so the same rule runs here.
		if _, err := s.zipFiles.Sweep(ctx, now, 1000); err != nil {
			s.log.Error("zip sweep before a zip", "error", err)
		}
	}
	s.atWrite()
	// The pieces still arriving hold the disk in memory. Their lock is taken before the write, never inside it,
	// so the bytes read here are the ones the pieces hold while the zip reserves.
	err = s.startZipWrite(ctx, z, total, len(plan), skipped, now)
	if err != nil {
		return nil, err
	}
	part, err := s.zipFiles.PartPath(z.AccountID, z.ID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dirOf(part), 0o700); err != nil {
		return nil, fmt.Errorf("zips: %w", err)
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("zips: %w", err)
	}
	sum := sha256.New()
	count := &zipCounter{w: io.MultiWriter(f, sum)}
	work := &zipWork{file: f, zw: zip.NewWriter(count), sum: sum, count: count, plan: plan, reserved: total,
		skipped: skipped, partPath: part, acc: z.AccountID, id: z.ID, caller: p, roots: len(z.Roots)}
	s.zips.put(work)
	return work, nil
}

func dirOf(path string) string {
	if i := strings.LastIndexByte(path, os.PathSeparator); i >= 0 {
		return path[:i]
	}
	return "."
}

// zipAccessPage is how many nodes one batched access read covers (reachRoles).
const zipAccessPage = 500

// zipItem is a folder of the plan, with the path its entries take.
type zipItem struct {
	n    *store.Node
	path string
}

// zipPlanner is the plan of one zip as it is made. It keeps its place between turns (a turn ends at the yield budget),
// so a long walk never holds the job worker for more than one budget. A restart loses it, and the job starts over.
type zipPlanner struct {
	s        *Server
	z        *store.Zip
	p        *auth.Principal
	maxBytes int64
	plan     []zipEntry
	skipped  int
	total    int64
	topNames nameSet
	read     int // every node read so far, across roots, skipped for access or not: the zip's limit is on the walk
	root     int // the index of the next root to start
	w        *zipWalk
	// wrap, set by a test, wraps the querier of each batched access read.
	wrap func(store.Querier) store.Querier
	// accessReads and restrictReads count the batched access reads and the no-download reads the walk made.
	accessReads, restrictReads int
}

// zipWalk is the walk of one root: its tree, the folders still to visit and the place in the folder being visited.
type zipWalk struct {
	rootID, rootFolder string
	children           map[string][]*store.Node
	queue              []zipItem
	head               int
	cur                zipItem
	kids               []*store.Node
	ki                 int
	siblings           nameSet
	open               bool
	// roles and fetched hold the batched access reads of this turn: the role of each node fetched, "" for one the caller
	// does not reach.
	roles   map[string]string
	fetched map[string]bool
	// dlKnown and dlClean: no node of the root's subtree, no ancestor of it, and not the root's folder restricts downloads.
	dlKnown, dlClean bool
	folderNoDL       map[string]bool
}

func (s *Server) newZipPlanner(z *store.Zip, p *auth.Principal) *zipPlanner {
	// A link visitor's zip is held to the visitor byte cap, a signed-in caller's to the whole one (decision 192).
	maxBytes := int64(s.cfg.Zip.MaxBytes)
	if z.CreatedKind == string(auth.KindShareLink) {
		maxBytes = int64(s.cfg.Zip.VisitorMaxBytes)
	}
	return &zipPlanner{s: s, z: z, p: p, maxBytes: maxBytes, topNames: nameSet{}}
}

// planZip walks the tree of every root, as the caller, and returns the plan: every entry, in an order where a folder
// comes before its contents. A node the caller cannot read is left out and counted; a node the no-download rule
// restricts for the caller fails the zip, as a copy does; a shortcut is left out and counted, and never followed.
// Trashed nodes are not reached. The limits are checked as the plan grows, so a refused zip writes nothing. It runs
// the whole walk in one turn; the job runs it a turn at a time (zipPlanner.run).
func (s *Server) planZip(ctx context.Context, z *store.Zip, p *auth.Principal) ([]zipEntry, int, int64, error) {
	pl := s.newZipPlanner(z, p)
	if _, err := pl.run(ctx, time.Time{}); err != nil {
		return nil, 0, 0, err
	}
	return pl.plan, pl.skipped, pl.total, nil
}

// run walks until the plan is whole (true), the turn's deadline has passed (false, and run goes on where it stopped),
// or an error. A turn does at least one step before it yields, so a plan always makes progress. A zero deadline never
// yields.
func (pl *zipPlanner) run(ctx context.Context, deadline time.Time) (bool, error) {
	steps := 0
	due := func() bool { return steps > 0 && !deadline.IsZero() && time.Now().After(deadline) }
	if pl.w != nil {
		// The access of an earlier turn is not trusted in this one.
		pl.w.roles, pl.w.fetched = nil, nil
		pl.w.dlKnown, pl.w.dlClean, pl.w.folderNoDL = false, false, nil
	}
	for {
		if pl.w == nil {
			if pl.root >= len(pl.z.Roots) {
				return true, nil
			}
			if due() {
				return false, nil
			}
			if err := pl.begin(ctx, pl.z.Roots[pl.root]); err != nil {
				return false, err
			}
			steps++
		}
		w := pl.w
		for {
			if !w.open {
				if w.head >= len(w.queue) {
					pl.w, pl.root = nil, pl.root+1
					break
				}
				w.cur, w.queue[w.head] = w.queue[w.head], zipItem{}
				w.head++
				w.kids, w.ki, w.siblings, w.open = w.children[w.cur.n.ID], 0, nameSet{}, true
			}
			for w.ki < len(w.kids) {
				if err := ctx.Err(); err != nil {
					return false, err
				}
				if due() {
					return false, nil
				}
				if err := pl.child(ctx, w, w.kids[w.ki]); err != nil {
					return false, err
				}
				w.ki++
				steps++
			}
			w.open = false
		}
	}
}

// begin starts the walk of one root: the root's own access, its tree and its entry.
func (pl *zipPlanner) begin(ctx context.Context, rootID string) error {
	s, z, p := pl.s, pl.z, pl.p
	root, role, err := nodeAccessWith(ctx, s.store, p, rootID)
	if err != nil {
		return err
	}
	restricted, err := s.copyRestricted(ctx, s.store, root, role)
	if err != nil {
		return err
	}
	if restricted {
		return errDownloadRestricted()
	}
	if root.Kind == store.KindShortcut {
		return apierr.New(apierr.InvalidRequest, "a shortcut is not zipped; zip the item it points to")
	}
	// One row more than the budget left: a subtree that passes the limit is refused by its count, and the query never
	// reads more than that. The budget is at least 1 here, since read never passes the limit.
	tree, err := s.store.ZipTree(ctx, z.AccountID, rootID, s.cfg.Zip.MaxEntries-pl.read+1)
	if err != nil {
		return err
	}
	pl.read += len(tree)
	if pl.read > s.cfg.Zip.MaxEntries {
		return s.entriesTooMany()
	}
	children := map[string][]*store.Node{}
	for _, n := range tree {
		if n.ID != rootID {
			children[n.ParentID] = append(children[n.ParentID], n)
		}
	}
	for k := range children {
		sort.Slice(children[k], func(i, j int) bool { return children[k][i].NameKey < children[k][j].NameKey })
	}
	// The root's own entry, then its contents breadth first, so a folder precedes its children.
	rootName := pl.topNames.unique(zipComponent(root.Name))
	if err := s.addZipEntry(&pl.plan, &pl.total, root, rootName, pl.maxBytes); err != nil {
		return err
	}
	pl.w = &zipWalk{rootID: rootID, rootFolder: root.FolderID, children: children,
		queue: []zipItem{{n: root, path: rootName}}}
	return nil
}

// batched says whether the caller's access to the children is read a page at a time: for a user, or an account key.
func (pl *zipPlanner) batched() bool {
	return pl.p != nil && (pl.p.Kind == auth.KindUser || pl.p.Kind == auth.KindAccountKey)
}

// access is the access of the caller to node c: zipAccess's answer, read a page at a time where it can be.
func (pl *zipPlanner) access(ctx context.Context, w *zipWalk, c *store.Node) (*store.Node, string, error) {
	if !pl.batched() {
		return pl.s.zipAccess(ctx, pl.p, c.ID)
	}
	if err := pl.s.zipFaultOf(c.ID); err != nil {
		return nil, "", err
	}
	if !w.fetched[c.ID] {
		if err := pl.fetch(ctx, w); err != nil {
			return nil, "", err
		}
	}
	role := w.roles[c.ID]
	if store.RoleRank(role) == 0 {
		return nil, "", nodeNotFound()
	}
	return c, role, nil
}

// fetch reads the roles of the next page of nodes not read yet: the rest of the folder being visited, then the folders
// queued behind it, in the order the walk reaches them. Nodes under a folder that is left out are never reached, so
// they are never asked for.
func (pl *zipPlanner) fetch(ctx context.Context, w *zipWalk) error {
	if w.roles == nil {
		w.roles, w.fetched = map[string]string{}, map[string]bool{}
	}
	ids := make([]string, 0, zipAccessPage)
	add := func(list []*store.Node) {
		for _, n := range list {
			if len(ids) == zipAccessPage {
				return
			}
			if !w.fetched[n.ID] {
				w.fetched[n.ID] = true
				ids = append(ids, n.ID)
			}
		}
	}
	add(w.kids[w.ki:])
	for i := w.head; i < len(w.queue) && len(ids) < zipAccessPage; i++ {
		add(w.children[w.queue[i].n.ID])
	}
	pl.accessReads++
	roles, err := reachRolesBatch(ctx, pl.s.store, pl.p, ids, pl.wrap)
	if err != nil {
		return err
	}
	for id, role := range roles {
		w.roles[id] = role
	}
	return nil
}

// restricted is downloadRestricted for a child of the walk. A caller above commenter is never restricted. For a viewer
// or commenter the rule is read once for the whole subtree (the root, its ancestors and every node below it); only when
// it covers something is the node asked about on its own, as downloadRestricted does.
func (pl *zipPlanner) restricted(ctx context.Context, w *zipWalk, c *store.Node, role string) (bool, error) {
	if store.RoleRank(role) > store.RoleRank(store.RoleCommenter) {
		return false, nil
	}
	if !pl.batched() {
		return pl.s.downloadRestricted(ctx, c, role)
	}
	st := pl.s.store
	if !w.dlKnown {
		pl.restrictReads += 2
		covered, err := st.NoDownloadApplies(ctx, pl.z.AccountID, w.rootID)
		if err == nil && !covered {
			covered, err = st.SubtreeHasNoDownload(ctx, pl.z.AccountID, w.rootID)
		}
		if err != nil {
			return false, err
		}
		w.dlKnown, w.dlClean = true, !covered
	}
	if !w.dlClean {
		pl.restrictReads++
		return pl.s.downloadRestricted(ctx, c, role)
	}
	// Nothing in the chain of c carries the flag; what is left is c's own team space.
	if c.FolderID == w.rootFolder {
		return false, nil
	}
	if on, ok := w.folderNoDL[c.FolderID]; ok {
		return on, nil
	}
	pl.restrictReads++
	f, err := st.Folder(ctx, pl.z.AccountID, c.FolderID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if w.folderNoDL == nil {
		w.folderNoDL = map[string]bool{}
	}
	w.folderNoDL[c.FolderID] = err == nil && f.NoDownloadForViewers
	return w.folderNoDL[c.FolderID], nil
}

// child plans one node under the folder being visited.
func (pl *zipPlanner) child(ctx context.Context, w *zipWalk, c *store.Node) error {
	s := pl.s
	cn, crole, err := pl.access(ctx, w, c)
	if err != nil {
		if !deniedAccess(err) {
			return err
		}
		// A node the caller cannot read was not shown to it: it is left out, with what is under it.
		pl.skipped += subtreeSize(w.children, c.ID)
		return nil
	}
	restricted, err := pl.restricted(ctx, w, cn, crole)
	if err != nil {
		return err
	}
	if restricted {
		return errDownloadRestricted()
	}
	if cn.Kind == store.KindShortcut {
		pl.skipped++
		return nil
	}
	name := w.siblings.unique(zipComponent(cn.Name))
	path := w.cur.path + "/" + name
	if len(path) > zipMaxPath {
		return apierr.New(apierr.TooLarge, "a path in the zip is longer than 4096 bytes; rename it")
	}
	if err := s.addZipEntry(&pl.plan, &pl.total, cn, path, pl.maxBytes); err != nil {
		return err
	}
	if cn.Kind == store.KindDir {
		w.queue = append(w.queue, zipItem{n: cn, path: path})
	}
	return nil
}

// addZipEntry appends one entry to the plan, and refuses the zip when it passes a limit.
// entriesTooMany is the refusal of a zip that holds, or walks, more nodes than zip.max_entries.
func (s *Server) entriesTooMany() error {
	return apierr.Newf(apierr.TooLarge, "a zip may hold at most %d entries", s.cfg.Zip.MaxEntries).
		With("limit_entries", s.cfg.Zip.MaxEntries)
}

func (s *Server) addZipEntry(plan *[]zipEntry, total *int64, n *store.Node, path string, maxBytes int64) error {
	if len(*plan)+1 > s.cfg.Zip.MaxEntries {
		return s.entriesTooMany()
	}
	if n.Kind == store.KindDir {
		*plan = append(*plan, zipEntry{name: path + "/", dir: true, mod: n.ModifiedAt.UTC()})
		return nil
	}
	if *total+n.Size > maxBytes {
		return apierr.Newf(apierr.TooLarge, "a zip may hold at most %d bytes of files", maxBytes).
			With("limit_bytes", maxBytes)
	}
	*total += n.Size
	*plan = append(*plan, zipEntry{name: path, node: n, mod: n.ModifiedAt.UTC()})
	return nil
}

// writeZipEntry writes one entry. A file is read from its blob, the one the snapshot named: its size and its SHA-256
// must match the node and the blob, or the zip fails. The bytes are read in pieces, never whole.
func (s *Server) writeZipEntry(accountID string, w *zipWork, e zipEntry) error {
	hdr := &zip.FileHeader{Name: e.name, Modified: e.mod}
	if e.dir {
		hdr.Method = zip.Store
		_, err := w.zw.CreateHeader(hdr)
		return err
	}
	n := e.node
	hdr.Method = zip.Deflate
	if n.SHA256 == "" {
		return errors.New("a file has no checksum to check, so it cannot be zipped")
	}
	f, err := s.blobs.Open(accountID, n.BlobID)
	if err != nil {
		return errors.New("a file's contents are missing")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return errors.New("a file's contents cannot be read")
	}
	if fi.Size() != n.Size {
		return errors.New("a file's contents do not match its size")
	}
	h := sha256.New()
	dst, err := w.zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(dst, io.TeeReader(f, h), n.Size); err != nil {
		return errors.New("a file's contents could not be read in full")
	}
	if hex.EncodeToString(h.Sum(nil)) != n.SHA256 {
		return errors.New("a file's contents do not match its checksum")
	}
	return nil
}

// publishZip closes the archive, moves the file into place and marks the zip ready, in one write, after the disk budget
// is checked with the zip's real size.
func (s *Server) publishZip(ctx context.Context, z *store.Zip, w *zipWork) error {
	if err := w.zw.Close(); err != nil {
		return s.zipFailed(ctx, z, w, err)
	}
	if err := w.file.Sync(); err != nil {
		return s.zipFailed(ctx, z, w, errors.New("the zip could not be written to disk"))
	}
	if err := w.file.Close(); err != nil {
		return s.zipFailed(ctx, z, w, errors.New("the zip could not be written to disk"))
	}
	size := w.count.n
	sha := hex.EncodeToString(w.sum.Sum(nil))
	final, err := s.zipFiles.Path(z.AccountID, z.ID)
	if err != nil {
		return s.zipFailed(ctx, z, w, err)
	}
	if err := os.Rename(w.partPath, final); err != nil {
		return s.zipFailed(ctx, z, w, errors.New("the zip could not be put in place"))
	}
	now := store.Now()
	expires := now.Add(time.Duration(s.cfg.Zip.TTL))
	maxDisk, maxAccount := s.zipDiskBudgets(z)
	s.atWrite()
	err = s.store.Write(ctx, func(tx *store.Tx) error {
		// The maker is checked inside the write that publishes, so a revoke is seen before the zip is ready. A link
		// visitor's maker is its link, re-read live; a signed-in caller's is its delegation (decision 192).
		if w.caller.Kind == auth.KindShareLink {
			if _, err := s.zipMaker(ctx, z, zipPayload{}); err != nil {
				return err
			}
		} else if err := callerActive(ctx, tx, w.caller, z.AccountID, zipRefusedGone); err != nil {
			return err
		}
		ready, reserved, err := tx.ZipDiskUse(ctx)
		if err != nil {
			return err
		}
		others := reserved - w.reserved
		if ready+others+size > maxDisk {
			return errZipDisk()
		}
		aReady, aReserved, err := tx.ZipDiskUseOf(ctx, z.AccountID)
		if err != nil {
			return err
		}
		if aReady+(aReserved-w.reserved)+size > maxAccount {
			return errZipAccountDisk()
		}
		ok, err := tx.CompleteZip(ctx, z.ID, size, sha, expires)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("the zip was not pending when it was finished")
		}
		details := map[string]any{"nodes": w.roots, "entries": len(w.plan), "skipped": w.skipped, "bytes": size}
		if w.caller.Impersonator != "" {
			details = impersonated(w.caller, details)
		}
		return tx.InsertAudit(ctx, &store.AuditEntry{AccountID: z.AccountID, ActorKind: string(w.caller.Kind),
			ActorID: w.caller.ID, Action: "node.zip", Target: z.ID, Time: now, Details: details})
	})
	if err != nil {
		_ = os.Remove(final)
		return s.zipFailed(ctx, z, nil, err)
	}
	s.zips.drop(z.ID)
	return nil
}

// zipFailed records a zip as failed, removes its files, and returns err for the job. A shutdown is not a failure: the
// caller returns the context's error instead, and the zip is made again on the next start.
func (s *Server) zipFailed(ctx context.Context, z *store.Zip, w *zipWork, cause error) error {
	if w != nil && w.file != nil {
		_ = w.file.Close()
	}
	s.zips.drop(z.ID)
	if err := s.zipFiles.Remove(z.AccountID, z.ID); err != nil {
		s.log.Error("cannot remove a failed zip's files", "zip", z.ID, "error", err)
	}
	reason := "the zip could not be made"
	if ae := apierr.From(cause); ae != nil && ae.Message != "" {
		reason = ae.Message
	} else if cause != nil && !errors.Is(cause, context.Canceled) && !errors.Is(cause, context.DeadlineExceeded) {
		reason = cause.Error()
	}
	// The code and reason of a refusal are kept apart from the text, so the job route can name them to the interface.
	var code, errReason string
	var refusal *apierr.Error
	if errors.As(cause, &refusal) {
		code = string(refusal.Code)
		errReason, _ = refusal.Details["reason"].(string)
	}
	s.atWrite()
	if err := s.store.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		return tx.FailZip(ctx, z.ID, code, errReason, reason)
	}); err != nil {
		s.log.Error("cannot record a failed zip", "zip", z.ID, "error", err)
	}
	return cause
}

// zipComponent makes one path element of a zip from a node name. Node names are checked when they are made, so this
// changes nothing for a name the server accepted; it is the second line of defence for any name that reaches it. A
// path separator, a colon, one of < > " | ? *, a control character, a format character (bidi overrides included) or a
// line separator becomes "_", apart from the four marks a name may hold: those pass through. A last dot or space
// becomes "_", and a Windows device name (CON, NUL, COM1 and the like) gets "_" after the part before its first dot,
// because a zip is opened anywhere and Windows would drop or refuse those. A name that is "." or ".." becomes "_",
// so no entry can climb out of the zip's top folder.
func zipComponent(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case strings.ContainsRune(`/\:<>"|?*`, r):
			b.WriteByte('_')
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			if names.StripMarks(string(r)) == "" {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		default:
			b.WriteRune(r)
		}
	}
	out := norm.NFC.String(b.String())
	if out == "" || out == "." || out == ".." {
		return "_"
	}
	out = noTrailingDotOrSpace(cutBytes(out, 255))
	if i := deviceNameEnd(out); i >= 0 {
		out = noTrailingDotOrSpace(cutBytes(out[:i]+"_"+out[i:], 255))
	}
	return out
}

// noTrailingDotOrSpace swaps a last '.' or ' ' for "_", at the same length: Windows drops both.
func noTrailingDotOrSpace(s string) string {
	if n := len(s); n > 0 && (s[n-1] == '.' || s[n-1] == ' ') {
		return s[:n-1] + "_"
	}
	return s
}

// deviceNameEnd gives where "_" goes in s when the part before its first dot (trailing spaces ignored, ASCII case
// ignored) is a Windows device name, or -1.
func deviceNameEnd(s string) int {
	end := len(s)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		end = i
	}
	base := strings.ToUpper(strings.TrimRight(s[:end], " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return end
	}
	if len(base) > 3 && (base[:3] == "COM" || base[:3] == "LPT") {
		switch rest := base[3:]; rest {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "\u00b9", "\u00b2", "\u00b3":
			return end
		}
	}
	return -1
}

// cutBytes shortens s to at most n bytes, at a character boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// nameSet gives sibling names distinct keys: a second "Report" becomes "Report (1)", and a name that folds to an
// existing key is treated as the same name. The key is the name case-folded and in NFC, without the four marks a name
// may hold, as the store's keys are.
type nameSet map[string]bool

func foldKey(s string) string { return names.Key(s) }

func (ns nameSet) unique(name string) string {
	if !ns[foldKey(name)] {
		ns[foldKey(name)] = true
		return name
	}
	stem, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		stem, ext = name[:i], name[i:]
	}
	for k := 1; ; k++ {
		cand := fitName(stem, ext, fmt.Sprintf(" (%d)", k))
		if !ns[foldKey(cand)] {
			ns[foldKey(cand)] = true
			return cand
		}
	}
}

// fitName joins stem, suffix and extension into at most 255 bytes. The suffix is kept. When the stem and the extension
// do not fit, the extension is cut first, to leave at least one byte of stem, and then the stem.
func fitName(stem, ext, suffix string) string {
	room := 255 - len(suffix)
	if len(stem)+len(ext) > room {
		if len(ext) > room-1 {
			ext = cutBytes(ext, room-1)
		}
		stem = cutBytes(stem, room-len(ext))
	}
	return stem + suffix + ext
}

// deniedAccess reports whether an access error is a refusal of the caller (the node is not there for it, or it may not
// read it), as opposed to a failure of the server.
func deniedAccess(err error) bool {
	ae := apierr.From(err)
	return ae != nil && (ae.Code == apierr.NotFound || ae.Code == apierr.Forbidden)
}

// subtreeSize counts id and every node under it in children.
func subtreeSize(children map[string][]*store.Node, id string) int {
	n := 0
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n++
		for _, c := range children[cur] {
			stack = append(stack, c.ID)
		}
	}
	return n
}

// zipAccess is nodeAccessWith for the walk. A test sets zipWalkFault to make a node fail as if the store failed.
func (s *Server) zipAccess(ctx context.Context, p *auth.Principal, nodeID string) (*store.Node, string, error) {
	if err := s.zipFaultOf(nodeID); err != nil {
		return nil, "", err
	}
	return nodeAccessWith(ctx, s.store, p, nodeID)
}

// zipFaultOf is the test's fault for one node of the walk, or nil.
func (s *Server) zipFaultOf(nodeID string) error {
	if s.zipWalkFault != nil {
		return s.zipWalkFault(nodeID)
	}
	return nil
}

// zipRecover runs when a zip job panics. The work is released and the row failed, the same as for any other failure;
// then the panic goes on, so the runner records the job as it does for every panic.
func (s *Server) zipRecover(ctx context.Context, z *store.Zip) {
	if r := recover(); r != nil {
		_ = s.zipFailed(ctx, z, s.zips.get(z.ID), fmt.Errorf("the zip job panicked: %v", r))
		panic(r)
	}
}

// zipCred is the credential a zip is made with: the fingerprint of the delegated token it came in on, or "" for any
// other credential. Two tokens of one user are told apart by their mint, so a token reads only its own zips.
func zipCred(p *auth.Principal) string {
	if p == nil || p.Token == nil {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%d|%d|%t|%t|%s|%s|%s", p.ID, p.UserID, p.Token.MintedBy, p.Token.IssuedAt.UnixNano(),
		p.Token.ExpiresAt.UnixNano(), p.Token.All, p.Token.Write, p.Token.Node, p.Token.Audience,
		strings.Join(p.Token.Folders, ","))
	return hex.EncodeToString(h.Sum(nil))
}
