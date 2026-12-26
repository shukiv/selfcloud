// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"
)

// TestListFilterMatchAgreesWithWhere: Match keeps exactly the nodes that Where keeps in SQL, for every kind, group and
// modified bound of the fixture, so a list that applies Match after the reach check shows what the SQL filter showed.
func TestListFilterMatchAgreesWithWhere(t *testing.T) {
	t.Parallel()
	s := filteredFixture(t)
	ctx := context.Background()
	rows, err := s.r.QueryContext(ctx, `SELECT id, account_id FROM nodes`)
	if err != nil {
		t.Fatal(err)
	}
	var all []*Node
	for rows.Next() {
		var id, acc string
		if err := rows.Scan(&id, &acc); err != nil {
			t.Fatal(err)
		}
		n, err := s.Node(ctx, acc, id)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	cases := []ListFilter{
		{},
		{Kind: KindDir},
		{Kind: KindFile},
		{Kind: KindShortcut},
		{Group: "pdf"},
		{Group: "wordprocessing"},
		{Group: "image"},
		{Group: "video"},
		{ModAfter: i64p(1000)},
		{ModAfter: i64p(1001)},
		{ModBefore: i64p(2000)},
		{ModBefore: i64p(1000)},
		{ModAfter: i64p(1000), ModBefore: i64p(3000)},
		{Group: "image", ModAfter: i64p(2000)},
		{Group: "pdf", ModAfter: i64p(2000)},
		{Kind: KindDir, ModAfter: i64p(0)},
		{Kind: KindFile, Group: "pdf", ModBefore: i64p(1001)},
	}
	for _, f := range cases {
		fsql, fargs := f.Where("n")
		qrows, err := s.r.QueryContext(ctx, `SELECT n.id FROM nodes n WHERE 1 = 1`+fsql, fargs...)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for qrows.Next() {
			var id string
			if err := qrows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			want = append(want, id)
		}
		qrows.Close()
		var got []string
		for _, n := range all {
			if f.Match(n) {
				got = append(got, n.ID)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("filter %+v: Match keeps %v, Where keeps %v", f, got, want)
		}
	}
}

// TestListFilterMatchCases: the edges Where has, read from a node held in memory: a bound is inclusive at the start and
// exclusive at the end, a group needs a file, a nil node matches nothing.
func TestListFilterMatchCases(t *testing.T) {
	t.Parallel()
	file := &Node{Kind: KindFile, TypeGroup: "pdf", ModifiedAt: time.UnixMilli(1000)}
	dir := &Node{Kind: KindDir, ModifiedAt: time.UnixMilli(1000)}
	// A folder that carries a group must still not match a group filter, as the SQL's kind = 'file' guard says.
	dirWithGroup := &Node{Kind: KindDir, TypeGroup: "pdf", ModifiedAt: time.UnixMilli(1000)}
	for _, c := range []struct {
		name string
		f    ListFilter
		n    *Node
		want bool
	}{
		{"zero filter keeps a file", ListFilter{}, file, true},
		{"zero filter keeps a folder", ListFilter{}, dir, true},
		{"nil node", ListFilter{}, nil, false},
		{"kind dir keeps a folder", ListFilter{Kind: KindDir}, dir, true},
		{"kind dir drops a file", ListFilter{Kind: KindDir}, file, false},
		{"group keeps its file", ListFilter{Group: "pdf"}, file, true},
		{"group drops another group", ListFilter{Group: "image"}, file, false},
		{"group drops a folder", ListFilter{Group: "pdf"}, dirWithGroup, false},
		{"after is inclusive", ListFilter{ModAfter: i64p(1000)}, file, true},
		{"after drops earlier", ListFilter{ModAfter: i64p(1001)}, file, false},
		{"before is exclusive", ListFilter{ModBefore: i64p(1000)}, file, false},
		{"before keeps earlier", ListFilter{ModBefore: i64p(1001)}, file, true},
	} {
		if got := c.f.Match(c.n); got != c.want {
			t.Errorf("%s: Match = %v, want %v", c.name, got, c.want)
		}
	}
}
