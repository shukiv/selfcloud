// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// sharedFixture is filteredFixture with one member (usr_a) who holds a viewer permission on four nodes: a.pdf, b.docx,
// c.jpg and the folder. None of them is a folder root, so the root-reach rule does not hide them.
func sharedFixture(t *testing.T) *Store {
	t.Helper()
	s := filteredFixture(t)
	for _, q := range []string{
		`INSERT INTO users (id, account_id, email, email_key, role, status, created_at, updated_at)
			VALUES ('usr_a', 'acc_a', 'a@test.invalid', 'a@test.invalid', 'member', 'active', 0, 0)`,
		`INSERT INTO permissions (node_id, account_id, subject_kind, subject_id, role, created_at) VALUES
			('nod_pdf', 'acc_a', 'user', 'usr_a', 'viewer', 1000),
			('nod_docx', 'acc_a', 'user', 'usr_a', 'viewer', 1000),
			('nod_jpg', 'acc_a', 'user', 'usr_a', 'viewer', 1000),
			('nod_dir', 'acc_a', 'user', 'usr_a', 'viewer', 1000)`,
	} {
		if err := exec(s, q); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// TestSharedPageNeverNarrowsByFilter: the page reads every shared node whatever the filter, the caller applies Match after
// its reach check, and the zero filter keeps all four.
func TestSharedPageNeverNarrowsByFilter(t *testing.T) {
	t.Parallel()
	s := sharedFixture(t)
	ctx := context.Background()
	f := ListFilter{Group: "pdf"}
	shared, err := s.SharedNodesPage(ctx, "acc_a", "usr_a", false, false, f, Page{Limit: 10})
	if err != nil || len(shared) != 4 {
		t.Fatalf("a pdf-filtered page reads %d nodes, %v; want all 4", len(shared), err)
	}
	var ids []string
	for _, sn := range shared {
		n, err := s.Node(ctx, "acc_a", sn.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		if f.Match(n) {
			ids = append(ids, sn.NodeID)
		}
	}
	if !reflect.DeepEqual(ids, []string{"nod_pdf"}) {
		t.Errorf("pdf: %v", ids)
	}
}

// TestSharedPageCursor: SharedCursorOf continues the page after a row in both orders, and the cursor opens only under the
// filter it was issued with.
func TestSharedPageCursor(t *testing.T) {
	t.Parallel()
	s := sharedFixture(t)
	ctx := context.Background()
	for _, byRecent := range []bool{false, true} {
		all, err := s.SharedNodesPage(ctx, "acc_a", "usr_a", false, byRecent, ListFilter{}, Page{Limit: 10})
		if err != nil || len(all) != 4 {
			t.Fatalf("byRecent %v: %d nodes, %v", byRecent, len(all), err)
		}
		rest, err := s.SharedNodesPage(ctx, "acc_a", "usr_a", false, byRecent, ListFilter{},
			Page{Limit: 10, Cursor: SharedCursorOf(all[0], byRecent, ListFilter{})})
		if err != nil || !reflect.DeepEqual(rest, all[1:]) {
			t.Errorf("byRecent %v: after the first row: %v, %v; want %v", byRecent, rest, err, all[1:])
		}
		image := ListFilter{Group: "image"}
		if _, err := s.SharedNodesPage(ctx, "acc_a", "usr_a", false, byRecent, image,
			Page{Limit: 1, Cursor: SharedCursorOf(all[0], byRecent, ListFilter{})}); !errors.Is(err, ErrBadCursor) {
			t.Errorf("byRecent %v: plain cursor with image: %v, want ErrBadCursor", byRecent, err)
		}
	}
	// SharedNodes pages on with its own cursor.
	first, next, err := s.SharedNodes(ctx, "acc_a", "usr_a", false, false, Page{Limit: 1})
	if err != nil || len(first) != 1 || next == "" {
		t.Fatalf("first page: %v %q %v", first, next, err)
	}
}
