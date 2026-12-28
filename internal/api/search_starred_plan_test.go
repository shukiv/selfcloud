// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/search"
	"github.com/shukiv/selfcloud/internal/store"
)

// TestNameQueryPlanStarredWithNoWordsStartsAtTheStars: starred=true with no words must make the caller's stars the outer
// loop, in both orders. With the account's name rows (or nodes) as the outer loop and the star an EXISTS probe, a user
// with a few stars in a large account probed stars once per row of the account and could pass the search deadline.
// Mutation: the starred test moved back to a per-row EXISTS fails this test.
func TestNameQueryPlanStarredWithNoWordsStartsAtTheStars(t *testing.T) {
	t.Parallel()
	fx := newContentFixture(t)
	fx.file(t, "budget.txt", "x")
	for _, order := range []string{"", search.OrderNewest} {
		req := &search.Request{AccountID: fx.acc.ID, Person: "someone", Starred: true, Order: order, ModifiedFrom: -1,
			ModifiedTo: -1, SizeMin: -1, SizeMax: -1, Limit: 25}
		query, args, err := req.NameSQL(search.Pos{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		err = fx.s.store.Read(context.Background(), func(q store.Querier) error {
			rows, err := q.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					return err
				}
				plan = append(plan, detail)
			}
			t.Logf("order %q plan: %s", order, strings.Join(plan, " | "))
			if len(plan) == 0 || !strings.HasPrefix(plan[0], "SEARCH sr USING") || !strings.Contains(plan[0], "(user_id=?") {
				t.Errorf("order %q: the stars are not the outer loop: %v", order, plan)
			}
			for _, d := range plan {
				if strings.HasPrefix(d, "SCAN search_names") || strings.HasPrefix(d, "SCAN n") {
					t.Errorf("order %q: the plan walks the account: %s", order, d)
				}
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestSearchStarredNoWordsBothOrders: starred=true with no words, read from the stars outward, returns exactly the
// caller's own live stars: in the search-row order and in the newest order, one page walk with a page of two meets each
// once, and another user's star, a trashed node and a node in a staged folder are left out. Mutation: the stars made the
// outer loop without the trash, staged or account tests, or the position bound dropped, fails here.
func TestSearchStarredNoWordsBothOrders(t *testing.T) {
	t.Parallel()
	fx := newNewestFixture(t)
	ids := map[string]string{}
	err := fx.s.store.Read(context.Background(), func(q store.Querier) error {
		rows, err := q.QueryContext(context.Background(), "SELECT name, id FROM nodes WHERE account_id = ? AND kind = 'file'", fx.acc.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name, id string
			if err := rows.Scan(&name, &id); err != nil {
				return err
			}
			ids[name] = id
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"solo-old.txt", "tie-1.txt", "tie-3.txt", "solo-new.txt"} {
		wantStatus(t, callSession(t, fx.s, fx.sess, "PUT", "/api/v1/nodes/"+ids[name]+"/star", nil), 204)
	}
	// tie-2 is never starred. A starred node that is then trashed is left out.
	trashed := putTyped(t, fx.s, fx.key, fx.fld.ID, "trashed.txt", "text/plain", "x")
	wantStatus(t, callSession(t, fx.s, fx.sess, "PUT", "/api/v1/nodes/"+trashed.ID+"/star", nil), 204)
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+trashed.ID, fx.key, nil), 204)
	// A star on a node in a staged folder (a copy in progress) is never a hit.
	err = fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		now := time.Now()
		if err := tx.CreateStagingFolder(context.Background(), fx.acc.ID, "fld_staged1", "nod_staged1", now); err != nil {
			return err
		}
		if err := tx.InsertNodeNoIndex(context.Background(), &store.Node{ID: "nod_staged2", AccountID: fx.acc.ID,
			FolderID: "fld_staged1", ParentID: "nod_staged1", Name: "copy.txt", NameKey: "copy.txt", Kind: store.KindFile,
			Size: 1, CreatedAt: now, ModifiedAt: now, CreatedBy: "usr_none", ModifiedBy: "usr_none"}); err != nil {
			return err
		}
		var user string
		if err := tx.Querier().QueryRowContext(context.Background(), "SELECT id FROM users WHERE account_id = ?", fx.acc.ID).Scan(&user); err != nil {
			return err
		}
		_, err := tx.Querier().ExecContext(context.Background(),
			"INSERT INTO stars (user_id, node_id, account_id, created_at) VALUES (?, 'nod_staged2', ?, 1)", user, fx.acc.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		order string
		want  []string
	}{
		{"", nil},
		{"newest", []string{"solo-new.txt", "tie-3.txt", "tie-1.txt", "solo-old.txt"}},
	} {
		base := "/api/v1/search?starred=true&kind=file"
		if c.order != "" {
			base += "&order=" + c.order
		}
		all := decode[testPage](t, callSession(t, fx.s, fx.sess, "GET", base+"&limit=50", nil))
		var names []string
		for _, h := range all.Items {
			names = append(names, h.Name)
		}
		if c.want == nil {
			// The search-row order is the order the names were indexed in: the order the files were made.
			c.want = []string{"solo-old.txt", "tie-1.txt", "tie-3.txt", "solo-new.txt"}
		}
		if strings.Join(names, "|") != strings.Join(c.want, "|") {
			t.Fatalf("order %q: starred = %q, want %q", c.order, names, c.want)
		}
		var walked []string
		cursor := ""
		for page := 0; page < 6; page++ {
			path := base + "&limit=2"
			if cursor != "" {
				path += "&cursor=" + url.QueryEscape(cursor)
			}
			p := decode[testPage](t, callSession(t, fx.s, fx.sess, "GET", path, nil))
			for _, h := range p.Items {
				walked = append(walked, h.Name)
			}
			if cursor = p.NextCursor; cursor == "" {
				break
			}
		}
		if strings.Join(walked, "|") != strings.Join(c.want, "|") {
			t.Fatalf("order %q: page walk = %q, want %q", c.order, walked, c.want)
		}
	}
}
