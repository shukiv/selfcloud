// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"strings"
	"testing"
)

// TestLabelCountsSQLDoesNotScan reads the plan of the field-count query: it must reach each table through an index, so
// the cost follows the account's own fields and not every value of the installation.
func TestLabelCountsSQLDoesNotScan(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	rows, err := s.r.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+labelCountsSQL, "acc_a", "acc_a")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
		for _, bad := range []string{"SCAN v", "SCAN lf", "SCAN n", "SCAN f", "SCAN node_labels", "SCAN label_fields", "SCAN nodes", "SCAN folders"} {
			if detail == bad || strings.HasPrefix(detail, bad+" ") {
				t.Errorf("label counts scan a table: %q\nplan: %v", detail, plan)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(plan) == 0 {
		t.Fatal("no query plan")
	}
	t.Logf("plan: %v", plan)
}

// TestLabelFieldCountsAreOwnAndLeaveOutStagedCopies: two accounts with values on their own fields each see only their
// own counts, and the values of a node in a staged folder are not counted.
func TestLabelFieldCountsAreOwnAndLeaveOutStagedCopies(t *testing.T) {
	t.Parallel()
	s, _ := labelSchemaFixture(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO accounts (id, name, status, created_at, updated_at) VALUES ('acc_b', 'B', 'active', 0, 0)`,
		`INSERT INTO folders (id, account_id, name, name_key, created_at, updated_at) VALUES ('fld_b', 'acc_b', 'Docs', 'docs', 0, 0)`,
		`INSERT INTO folders (id, account_id, name, name_key, staged, created_at, updated_at) VALUES ('fld_s', 'acc_a', 'Stage', 'stage', 1, 0, 0)`,
		`INSERT INTO nodes (id, account_id, folder_id, parent_id, name, name_key, kind, created_at, modified_at)
			VALUES ('nod_b', 'acc_b', 'fld_b', NULL, '', '', 'dir', 0, 0), ('nod_s', 'acc_a', 'fld_s', NULL, '', '', 'dir', 0, 0)`,
		`INSERT INTO label_fields (id, account_id, name, name_key, type, created_at, updated_at)
			VALUES ('lbf_b', 'acc_b', 'Note', 'note', 'text', 0, 0)`,
		`INSERT INTO node_labels (node_id, field_id, account_id, value_text, set_at) VALUES
			('nod_root', 'lbf_text', 'acc_a', 'a', 0), ('nod_s', 'lbf_text', 'acc_a', 'staged', 0),
			('nod_b', 'lbf_b', 'acc_b', 'b', 0)`,
	} {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for acc, want := range map[string]map[string]int{"acc_a": {"lbf_text": 1, "lbf_status": 0}, "acc_b": {"lbf_b": 1}} {
		list, err := s.LabelFields(ctx, acc, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != len(want) {
			t.Fatalf("%s: %d fields, want %d", acc, len(list), len(want))
		}
		for _, f := range list {
			if f.Values != want[f.ID] {
				t.Errorf("%s: field %s values = %d, want %d", acc, f.ID, f.Values, want[f.ID])
			}
		}
	}
}
