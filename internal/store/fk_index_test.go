// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// fkParentsWithoutIndex lists the parents whose children may lack an index on the foreign key, each with the place that
// removes a parent row. These removals are rare: one row per account, user, label field or endpoint.
var fkParentsWithoutIndex = map[string]string{
	"accounts":          "store/accounts.go:316, one row per account removal",
	"users":             "store/users.go:351, one row per user removal",
	"label_choices":     "store/labels.go:154, a label field's choices, admin action",
	"webhook_endpoints": "store/webhooks.go:243, one row per endpoint removal",
}

// TestEveryForeignKeyHasAChildIndex fails when a child table has a foreign key whose columns lead no index: removing the
// parent row then scans the whole child table inside the write transaction.
func TestEveryForeignKeyHasAChildIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)

	tables := queryStrings(t, s, ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	for _, m := range fkGaps(t, s, ctx, tables) {
		t.Error(m)
	}
}

// fkGaps returns one line per foreign key of the tables whose columns lead no usable index, sorted.
func fkGaps(t *testing.T, s *Store, ctx context.Context, tables []string) []string {
	t.Helper()
	var missing []string
	for _, table := range tables {
		// Group a composite key's columns by foreign key id, in column order.
		type fk struct {
			parent string
			cols   []string
		}
		fks := map[int]*fk{}
		rows, err := s.r.QueryContext(ctx, `SELECT id, "table", "from" FROM pragma_foreign_key_list(?) ORDER BY id, seq`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id int
			var parent, from string
			if err := rows.Scan(&id, &parent, &from); err != nil {
				t.Fatal(err)
			}
			if fks[id] == nil {
				fks[id] = &fk{parent: parent}
			}
			fks[id].cols = append(fks[id].cols, from)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()

		leads := indexLeads(t, s, ctx, table)
		for _, f := range fks {
			if _, ok := fkParentsWithoutIndex[f.parent]; ok {
				continue
			}
			want := strings.Join(f.cols, ",")
			found := false
			for _, lead := range leads {
				if lead == want || strings.HasPrefix(lead, want+",") {
					found = true
					break
				}
			}
			if !found {
				missing = append(missing, fmt.Sprintf("%s(%s) -> %s: no index leads with the child columns", table, want, f.parent))
			}
		}
	}
	sort.Strings(missing)
	return missing
}

// whereClause captures the WHERE text of a CREATE INDEX statement.
var whereClause = regexp.MustCompile(`(?is)\swhere\s(.*)$`)

// indexLeads returns every index of the table, and its primary key, as a comma-joined column list.
func indexLeads(t *testing.T, s *Store, ctx context.Context, table string) []string {
	t.Helper()
	var out []string
	// A partial index serves a foreign-key child lookup (col = ?) only when its WHERE is exactly "<first column> IS NOT NULL".
	for _, name := range queryStrings(t, s, ctx, `SELECT name FROM pragma_index_list(?) WHERE partial = 0`, table) {
		out = append(out, strings.Join(queryStrings(t, s, ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, name), ","))
	}
	for _, name := range queryStrings(t, s, ctx, `SELECT name FROM pragma_index_list(?) WHERE partial = 1`, table) {
		cols := queryStrings(t, s, ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, name)
		sql := queryStrings(t, s, ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, name)
		if len(cols) == 0 || len(sql) != 1 {
			continue
		}
		m := whereClause.FindStringSubmatch(sql[0])
		if m == nil {
			continue
		}
		got := strings.ToLower(strings.Join(strings.Fields(m[1]), " "))
		for _, q := range []string{cols[0], `"` + cols[0] + `"`, "`" + cols[0] + "`"} {
			if got == strings.ToLower(q)+" is not null" {
				out = append(out, strings.Join(cols, ","))
				break
			}
		}
	}
	// A rowid table's INTEGER PRIMARY KEY is not in index_list, but table_info gives its columns in key order.
	if pk := queryStrings(t, s, ctx, `SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`, table); len(pk) > 0 {
		out = append(out, strings.Join(pk, ","))
	}
	return out
}

func queryStrings(t *testing.T, s *Store, ctx context.Context, q string, args ...any) []string {
	t.Helper()
	rows, err := s.r.QueryContext(ctx, q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestParentRemovalsSearchChildren runs EXPLAIN QUERY PLAN on the statements the store uses to remove a parent row and
// requires every child lookup to be a SEARCH: a SCAN reads the whole child table once per removed row.
func TestParentRemovalsSearchChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	// own is the table a statement reads to pick its rows, when no index serves its filter: that read happens once per
	// statement, not once per removed row, so it may be a SCAN. Every child lookup must still be a SEARCH.
	statements := []struct{ name, stmt, own string }{
		{"nodes (store/trash.go:238)", "DELETE FROM nodes WHERE account_id = ? AND id = ?", ""},
		{"versions (store/versions.go:126)", "DELETE FROM versions WHERE account_id = ? AND id = ?", ""},
		{"comments (store/comments.go:125)", "DELETE FROM comments WHERE account_id = ? AND id = ?", ""},
		{"access_requests (store/access_requests.go:172)", "DELETE FROM access_requests WHERE account_id = ? AND user_id = ?", ""},
		{"access_requests, bulk (store/access_requests.go:229)", `DELETE FROM access_requests WHERE status <> 'pending' AND decided_at < ?`, "access_requests"},
		{"folders (store/copy_jobs.go:448)", `DELETE FROM folders WHERE account_id = ? AND id = ? AND staged = 1`, ""},
	}
	for _, c := range statements {
		args := make([]any, strings.Count(c.stmt, "?"))
		for i := range args {
			args[i] = "a"
		}
		rows, err := s.w.QueryContext(ctx, "EXPLAIN QUERY PLAN "+c.stmt, args...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN") && (c.own == "" || !strings.HasPrefix(detail, "SCAN "+c.own)) {
				t.Errorf("%s: plan line %q: want SEARCH", c.name, detail)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
}

// TestPartialIndexOnlyCountsIsNotNull proves a partial index counts only with "WHERE col IS NOT NULL".
func TestPartialIndexOnlyCountsIsNotNull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	for _, q := range []string{
		`CREATE TABLE pidx_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE pidx_child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES pidx_parent(id))`,
		`CREATE INDEX pidx_child_pos ON pidx_child (parent_id) WHERE parent_id > 0`,
	} {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	want := "pidx_child(parent_id) -> pidx_parent: no index leads with the child columns"
	if got := fkGaps(t, s, ctx, []string{"pidx_child"}); len(got) != 1 || got[0] != want {
		t.Fatalf("WHERE parent_id > 0: gaps = %q, want [%q]", got, want)
	}
	if _, err := s.w.ExecContext(ctx, `CREATE INDEX pidx_child_nn ON pidx_child (parent_id) WHERE parent_id IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if got := fkGaps(t, s, ctx, []string{"pidx_child"}); len(got) != 0 {
		t.Fatalf("WHERE parent_id IS NOT NULL: gaps = %q, want none", got)
	}
}
