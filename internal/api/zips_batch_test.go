// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/jobs"
	"github.com/shukiv/selfcloud/internal/store"
)

// planZipReference is the plan walk as it was before the batched reads: one access check per node. The equivalence
// tests hold the batched walk to it.
func (s *Server) planZipReference(ctx context.Context, z *store.Zip, p *auth.Principal) ([]zipEntry, int, int64, error) {
	var (
		plan    []zipEntry
		skipped int
		total   int64
	)
	// A link visitor's zip is held to the visitor byte cap, a signed-in caller's to the whole one (decision 192).
	maxBytes := int64(s.cfg.Zip.MaxBytes)
	if z.CreatedKind == string(auth.KindShareLink) {
		maxBytes = int64(s.cfg.Zip.VisitorMaxBytes)
	}
	topNames := nameSet{}
	read := 0 // every node read so far, across roots, skipped for access or not: the zip's limit is on the walk
	for _, rootID := range z.Roots {
		root, role, err := nodeAccessWith(ctx, s.store, p, rootID)
		if err != nil {
			return nil, 0, 0, err
		}
		restricted, err := s.copyRestricted(ctx, s.store, root, role)
		if err != nil {
			return nil, 0, 0, err
		}
		if restricted {
			return nil, 0, 0, errDownloadRestricted()
		}
		if root.Kind == store.KindShortcut {
			return nil, 0, 0, apierr.New(apierr.InvalidRequest, "a shortcut is not zipped; zip the item it points to")
		}
		// One row more than the budget left: a subtree that passes the limit is refused by its count, and the query never
		// reads more than that. The budget is at least 1 here, since read never passes the limit.
		tree, err := s.store.ZipTree(ctx, z.AccountID, rootID, s.cfg.Zip.MaxEntries-read+1)
		if err != nil {
			return nil, 0, 0, err
		}
		read += len(tree)
		if read > s.cfg.Zip.MaxEntries {
			return nil, 0, 0, s.entriesTooMany()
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
		type item struct {
			n    *store.Node
			path string
		}
		rootName := topNames.unique(zipComponent(root.Name))
		queue := []item{{n: root, path: rootName}}
		if err := s.addZipEntry(&plan, &total, root, rootName, maxBytes); err != nil {
			return nil, 0, 0, err
		}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			siblings := nameSet{}
			for _, c := range children[cur.n.ID] {
				if err := ctx.Err(); err != nil {
					return nil, 0, 0, err
				}
				cn, crole, err := s.zipAccess(ctx, p, c.ID)
				if err != nil {
					if !deniedAccess(err) {
						return nil, 0, 0, err
					}
					// A node the caller cannot read was not shown to it: it is left out, with what is under it.
					skipped += subtreeSize(children, c.ID)
					continue
				}
				restricted, err := s.downloadRestricted(ctx, cn, crole)
				if err != nil {
					return nil, 0, 0, err
				}
				if restricted {
					return nil, 0, 0, errDownloadRestricted()
				}
				if cn.Kind == store.KindShortcut {
					skipped++
					continue
				}
				name := siblings.unique(zipComponent(cn.Name))
				path := cur.path + "/" + name
				if len(path) > zipMaxPath {
					return nil, 0, 0, apierr.New(apierr.TooLarge, "a path in the zip is longer than 4096 bytes; rename it")
				}
				if err := s.addZipEntry(&plan, &total, cn, path, maxBytes); err != nil {
					return nil, 0, 0, err
				}
				if cn.Kind == store.KindDir {
					queue = append(queue, item{n: cn, path: path})
				}
			}
		}
	}
	return plan, skipped, total, nil
}

// planResult is what a plan says, in a form two plans can be compared by: the entries in order, the skipped count, the
// total, and the error's code and text.
type planResult struct {
	entries []string
	skipped int
	total   int64
	err     string
}

func resultOf(plan []zipEntry, skipped int, total int64, err error) planResult {
	r := planResult{skipped: skipped, total: total}
	if err != nil { // a failed plan hands back nothing, as planZip does
		r = planResult{}
		plan = nil
	}
	for _, e := range plan {
		id := ""
		if e.node != nil {
			id = e.node.ID
		}
		r.entries = append(r.entries, fmt.Sprintf("%s|%t|%s|%s", e.name, e.dir, id, e.mod.Format(time.RFC3339Nano)))
	}
	if err != nil {
		r.err = err.Error()
		if ae := apierr.From(err); ae != nil {
			r.err = string(ae.Code) + ": " + ae.Message
		}
	}
	return r
}

// planBoth plans the zip of roots as p twice, the old way and the new, and the new way in turns that yield at once.
func planBoth(t *testing.T, fx *sharingFixture, p *auth.Principal, roots ...string) (old, now, turns planResult, pages int) {
	t.Helper()
	ctx := context.Background()
	z := &store.Zip{ID: "zip-test", AccountID: fx.acc.ID, Roots: roots, CreatedKind: string(p.Kind)}
	old = resultOf(fx.s.planZipReference(ctx, z, p))
	pl := fx.s.newZipPlanner(z, p)
	done, err := pl.run(ctx, time.Time{})
	if err == nil && !done {
		t.Fatal("a walk with no deadline did not finish")
	}
	now = resultOf(pl.plan, pl.skipped, pl.total, err)
	pages = pl.accessReads
	// A deadline in the past: every turn does one step and yields, and the walk goes on where it stopped.
	pl = fx.s.newZipPlanner(z, p)
	yields := 0
	for i := 0; i < 100000; i++ {
		done, err = pl.run(ctx, time.Now().Add(-time.Hour))
		if err != nil || done {
			break
		}
		yields++
	}
	if err == nil && yields < 2 {
		t.Fatalf("the plan yielded %d times with a spent budget; want several", yields)
	}
	turns = resultOf(pl.plan, pl.skipped, pl.total, err)
	return old, now, turns, pages
}

func wantSamePlans(t *testing.T, name string, old, now, turns planResult) {
	t.Helper()
	if !reflect.DeepEqual(old, now) {
		t.Errorf("%s: batched plan differs from the old one:\n old %+v\n new %+v", name, old, now)
	}
	if !reflect.DeepEqual(old, turns) {
		t.Errorf("%s: plan taken in turns differs from the old one:\n old %+v\n new %+v", name, old, turns)
	}
}

// zipMixedTree adds to /a: many readable files, a deeper folder, a shortcut, and returns the node of a folder to make
// unreadable by a fault.
func zipMixedTree(t *testing.T, fx *sharingFixture) (blocked, blockedFile string) {
	t.Helper()
	mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/many")
	gone := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/gone/inner")
	mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/b/deeper/deepest")
	var file nodeJSON
	for i := 0; i < 40; i++ {
		f := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/a/many/f%02d.txt", i), "x")
		if i == 7 {
			file = f
		}
	}
	putNode(t, fx.s, fx.key, fx.fld.ID, "/a/gone/inner/leaf.txt", "x")
	putNode(t, fx.s, fx.key, fx.fld.ID, "/a/gone/loose.txt", "x")
	putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/deeper/deepest/z.txt", "z")
	namedShortcut(t, fx, fx.a.ID, fx.deep.ID, "pointer")
	trashed := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/trashed.txt", "t")
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+trashed.ID, fx.key, nil), 204)
	goneDir := parentOf(t, fx, gone.ID)
	return goneDir, file.ID
}

// TestZipPlanBatchedMatchesPerNode: for a user and for an account key, the plan read in pages is the plan read node by
// node: the same entries in the same order, the same skipped count, the same errors, a node refused for the caller
// left out with what is under it, and a shortcut and a trashed node left out.
func TestZipPlanBatchedMatchesPerNode(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	blocked, blockedFile := zipMixedTree(t, fx)
	fx.setPerm(t, fx.a.ID, fx.ann.ID, "viewer")
	principals := map[string]*auth.Principal{
		"viewer":      userOf(fx.acc.ID, fx.ann.ID),
		"account key": {Kind: auth.KindAccountKey, ID: "key", AccountID: fx.acc.ID},
	}
	faults := map[string]func(string) error{
		"none": nil,
		"folder and file refused": func(id string) error {
			switch id {
			case blocked:
				return apierr.New(apierr.Forbidden, "not for you")
			case blockedFile:
				return apierr.New(apierr.NotFound, "no such node")
			}
			return nil
		},
		"a store failure": func(id string) error {
			if id == blockedFile {
				return fmt.Errorf("the store failed")
			}
			return nil
		},
	}
	names := make([]string, 0, len(principals))
	for n := range principals {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, pn := range names {
		for fn, fault := range faults {
			fx.s.zipWalkFault = fault
			old, now, turns, _ := planBoth(t, fx, principals[pn], fx.a.ID)
			fx.s.zipWalkFault = nil
			wantSamePlans(t, pn+"/"+fn, old, now, turns)
			if fn == "none" && (old.err != "" || len(old.entries) < 50 || old.skipped < 1) {
				t.Errorf("%s: reference plan %d entries, %d skipped, error %q; want a real tree with the shortcut skipped",
					pn, len(old.entries), old.skipped, old.err)
			}
			if fn == "folder and file refused" && (old.err != "" || old.skipped < 6) {
				t.Errorf("%s: reference plan skipped %d, error %q; want the refused folder and its contents counted", pn, old.skipped, old.err)
			}
			if fn == "a store failure" && old.err == "" {
				t.Errorf("%s: the store failure did not fail the reference plan", pn)
			}
		}
	}
}

// TestZipPlanNoDownloadFailsLikeBefore: a no-download folder deeper down fails the plan of a viewer, and not that of a
// contributor, the same way as before, whether the rule is on a folder or a file.
func TestZipPlanNoDownloadFailsLikeBefore(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	zipMixedTree(t, fx)
	deeper := decode[nodeJSON](t, call(t, fx.s, "POST", "/api/v1/folders/"+fx.fld.ID+"/directories", fx.key,
		map[string]any{"path": "/a/b/deeper", "parents": true})) // exists already: answered 200 with the folder
	wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+deeper.ID, fx.key, map[string]any{"no_download": true}), 200)
	for _, role := range []string{"viewer", "commenter", "contributor"} {
		fx.setPerm(t, fx.a.ID, fx.ann.ID, role)
		old, now, turns, _ := planBoth(t, fx, userOf(fx.acc.ID, fx.ann.ID), fx.a.ID)
		wantSamePlans(t, role, old, now, turns)
		if restrictedRole := role != "contributor"; restrictedRole != strings.Contains(old.err, "download_restricted") {
			t.Errorf("%s: reference error %q", role, old.err)
		}
	}
}

// TestZipRestrictedMatchesDownloadRestricted: for every node of a tree where a folder and a file carry the rule, the
// batched read says what downloadRestricted says, for each role, whether the walk's subtree is clean or covered.
func TestZipRestrictedMatchesDownloadRestricted(t *testing.T) {
	parallelUnlessRace(t)
	for _, covered := range []bool{false, true} {
		fx := zipFixture(t)
		zipMixedTree(t, fx)
		if covered {
			wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+fx.c.ID, fx.key, map[string]any{"no_download": true}), 200)
		}
		ctx := context.Background()
		z := &store.Zip{ID: "zip-test", AccountID: fx.acc.ID, Roots: []string{fx.a.ID}}
		pl := fx.s.newZipPlanner(z, userOf(fx.acc.ID, fx.ann.ID))
		w := &zipWalk{rootID: fx.a.ID, rootFolder: fx.fld.ID}
		tree, err := fx.s.store.ZipTree(ctx, fx.acc.ID, fx.a.ID, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range tree {
			for _, role := range []string{"viewer", "commenter", "contributor", "manager"} {
				want, err := fx.s.downloadRestricted(ctx, n, role)
				if err != nil {
					t.Fatal(err)
				}
				got, err := pl.restricted(ctx, w, n, role)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("covered=%t node %s role %s: batched %t, per node %t", covered, n.Name, role, got, want)
				}
			}
		}
	}
}

// TestZipPlanAccessReadsGrowWithPages: for 2,000 children the access reads are a few pages, not a read per node, and the
// no-download state is read in a few queries.
func TestZipPlanAccessReadsGrowWithPages(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	const n = 2000
	wide := mkdirs(t, fx.s, fx.key, fx.fld.ID, "/a/wide")
	// Seeded in the store, in one write: 2,000 requests would take minutes under the race detector.
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("f%04d.txt", i)
			if err := tx.InsertNodeNoIndex(context.Background(), &store.Node{
				ID: id.New("nod"), AccountID: fx.acc.ID, FolderID: fx.fld.ID, ParentID: wide.ID, Name: name, NameKey: name,
				Kind: store.KindFile, MimeType: "text/plain", CreatedAt: store.Now(), ModifiedAt: store.Now(),
				CreatedBy: fx.acc.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fx.setPerm(t, fx.a.ID, fx.ann.ID, "viewer")
	ctx := context.Background()
	z := &store.Zip{ID: "zip-test", AccountID: fx.acc.ID, Roots: []string{fx.a.ID}}
	pl := fx.s.newZipPlanner(z, userOf(fx.acc.ID, fx.ann.ID))
	statements := 0
	pl.wrap = func(q store.Querier) store.Querier {
		return &countStatements{Querier: q, n: &statements}
	}
	faults := 0
	fx.s.zipWalkFault = func(string) error { faults++; return nil }
	done, err := pl.run(ctx, time.Time{})
	fx.s.zipWalkFault = nil
	if err != nil || !done {
		t.Fatalf("plan done=%t err=%v", done, err)
	}
	if len(pl.plan) < n {
		t.Fatalf("plan holds %d entries, want at least %d", len(pl.plan), n)
	}
	if faults < n {
		t.Errorf("the walk asked after %d nodes; it must still reach each one", faults)
	}
	pages := (n+5)/zipAccessPage + 1
	if pl.accessReads > pages+1 {
		t.Errorf("%d access reads for %d children; want about %d pages", pl.accessReads, n, pages)
	}
	if statements > 2*pl.accessReads+4 {
		t.Errorf("%d statements for the access reads of %d children (%d pages)", statements, n, pl.accessReads)
	}
	if pl.restrictReads > 3 {
		t.Errorf("%d no-download reads for %d children; want a few for the whole subtree", pl.restrictReads, n)
	}
	t.Logf("%d children: %d access reads (pages), %d statements, %d no-download reads (before: about %d statements)",
		n, pl.accessReads, statements, pl.restrictReads, 6*n)
}

// countStatements counts the statements run on a querier.
type countStatements struct {
	store.Querier
	n *int
}

func (c *countStatements) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	*c.n++
	return c.Querier.QueryContext(ctx, q, args...)
}

func (c *countStatements) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	*c.n++
	return c.Querier.QueryRowContext(ctx, q, args...)
}

func (c *countStatements) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	*c.n++
	return c.Querier.ExecContext(ctx, q, args...)
}

// TestZipPlanYieldsDuringTheWalk: with a spent budget the job's first turn ends in the plan walk, before any entry is
// written, and the plan goes on at the next turn where it stopped.
func TestZipPlanYieldsDuringTheWalk(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	zipMixedTree(t, fx)
	fx.s.zipYield = time.Nanosecond
	job := createZip(t, fx, nil, fx.a.ID)
	stored, err := fx.s.store.Job(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries := 0
	fx.s.zipFault = func(stage string) error {
		if stage == "entry" {
			entries++
		}
		return nil
	}
	if err := fx.s.runZipJob(context.Background(), stored); err != jobs.ErrYield {
		t.Fatalf("first turn returned %v; want a yield", err)
	}
	if entries != 0 || fx.s.zips.get(job.Target) != nil {
		t.Fatalf("the first turn wrote %d entries or opened the zip; it should have ended inside the plan", entries)
	}
	if fx.s.zips.plan(job.Target) == nil {
		t.Fatal("the yielded plan was not kept")
	}
	for i := 0; i < 1000; i++ {
		err := fx.s.runZipJob(context.Background(), stored)
		if err == nil {
			break
		}
		if err != jobs.ErrYield {
			t.Fatalf("turn %d: %v", i, err)
		}
	}
	fx.s.zipFault = nil
	fx.s.zipYield = 0
	wantStatus(t, getZip(t, fx, nil, job.Target, nil), 200)
	if fx.s.zips.plan(job.Target) != nil {
		t.Error("a finished plan stays in the registry")
	}
}

// parentOf is the parent of a node, read from the store.
func parentOf(t *testing.T, fx *sharingFixture, id string) string {
	t.Helper()
	n, err := fx.s.store.Node(context.Background(), fx.acc.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return n.ParentID
}

// TestZipPlanDropsNoDownloadCacheBetweenTurns: the no-download state read in one turn is not trusted in the next. A rule
// set on a folder the walk has not reached, between two turns, fails the plan at that folder, as the old walk would.
func TestZipPlanDropsNoDownloadCacheBetweenTurns(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	zipMixedTree(t, fx)
	fx.setPerm(t, fx.a.ID, fx.ann.ID, "viewer")
	deeper := decode[nodeJSON](t, call(t, fx.s, "POST", "/api/v1/folders/"+fx.fld.ID+"/directories", fx.key,
		map[string]any{"path": "/a/b/deeper", "parents": true}))
	ctx := context.Background()
	z := &store.Zip{ID: "zip-test", AccountID: fx.acc.ID, Roots: []string{fx.a.ID}}
	pl := fx.s.newZipPlanner(z, userOf(fx.acc.ID, fx.ann.ID))
	var err error
	set := false
	for i := 0; i < 100000; i++ {
		var done bool
		done, err = pl.run(ctx, time.Now().Add(-time.Hour)) // every turn does one step and yields
		if err != nil || done {
			break
		}
		if !set && pl.w != nil && pl.w.dlKnown {
			wantStatus(t, call(t, fx.s, "PATCH", "/api/v1/nodes/"+deeper.ID, fx.key, map[string]any{"no_download": true}), 200)
			set = true
		}
	}
	if !set {
		t.Fatal("the no-download state was never read before the end of the walk")
	}
	if ae := apierr.From(err); ae == nil || ae.Code != apierr.DownloadRestricted {
		t.Fatalf("plan error %v; want download_restricted for the folder set between turns", err)
	}
}

// TestZipRowDeletedReleasesItsPlan: a zip whose row is deleted (its link ended) while its plan is kept loses the plan
// and the work at its next turn.
func TestZipRowDeletedReleasesItsPlan(t *testing.T) {
	parallelUnlessRace(t)
	fx := zipFixture(t)
	zipMixedTree(t, fx)
	fx.s.zipYield = time.Nanosecond
	job := createZip(t, fx, nil, fx.a.ID)
	stored, err := fx.s.store.Job(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.runZipJob(context.Background(), stored); err != jobs.ErrYield {
		t.Fatalf("first turn returned %v; want a yield", err)
	}
	if fx.s.zips.plan(job.Target) == nil {
		t.Fatal("the yielded plan was not kept")
	}
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.DeleteZip(context.Background(), fx.acc.ID, job.Target)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := fx.s.runZipJob(context.Background(), stored); err != nil {
		t.Fatalf("turn after the row was deleted returned %v; want nil", err)
	}
	if fx.s.zips.plan(job.Target) != nil || fx.s.zips.get(job.Target) != nil {
		t.Error("the plan or the work of a deleted zip is still kept")
	}
}
