// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestMembersOnlyViolations: the selector returns exactly the live below-root rows of a members-only space whose
// subject holds no live row on the root, the rule checkMembersOnly applies when a row is written.
func TestMembersOnlyViolations(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	ctx := context.Background()
	a := newAccountRow(t, s, "A")
	mk := func(email string) *User { return newUserRow(t, s, a, email, "") }
	direct, viaGroup, outsider, rootExpired, belowExpired := mk("d@example.com"), mk("g@example.com"),
		mk("o@example.com"), mk("r@example.com"), mk("b@example.com")
	grpIn := &Group{ID: id.New("grp"), AccountID: a, Name: "In", NameKey: "in", CreatedAt: Now(), UpdatedAt: Now()}
	grpOut := &Group{ID: id.New("grp"), AccountID: a, Name: "Out", NameKey: "out", CreatedAt: Now(), UpdatedAt: Now()}

	team := newFolderRow(t, s, a, "Team", "team")
	open := newFolderRow(t, s, a, "Open", "open")
	root, _ := s.RootNode(ctx, a, team.ID)
	openRoot, _ := s.RootNode(ctx, a, open.ID)
	child := func(folder, parent, name string) string {
		n := &Node{ID: id.New("nod"), AccountID: a, FolderID: folder, ParentID: parent, Name: name, NameKey: name,
			Kind: KindDir, CreatedAt: Now(), ModifiedAt: Now(), CreatedBy: direct.ID, ModifiedBy: direct.ID}
		if err := s.Write(ctx, func(tx *Tx) error { return tx.InsertNode(ctx, n) }); err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	below, openBelow := child(team.ID, root.ID, "below"), child(open.ID, openRoot.ID, "below")
	past := time.Now().Add(-time.Hour)
	set := func(node, kind, subj string, exp *time.Time) {
		t.Helper()
		if err := s.Write(ctx, func(tx *Tx) error {
			return tx.SetPermission(ctx, &Permission{NodeID: node, AccountID: a, SubjectKind: kind, SubjectID: subj,
				Role: RoleViewer, CreatedAt: Now(), CreatedBy: "k", ExpiresAt: exp})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, g := range []*Group{grpIn, grpOut} {
			if err := tx.InsertGroup(ctx, g); err != nil {
				return err
			}
		}
		if err := tx.AddGroupMember(ctx, &GroupMember{GroupID: grpIn.ID, UserID: viaGroup.ID, CreatedAt: Now()}); err != nil {
			return err
		}
		team.MembersOnly = true
		return tx.UpdateFolderSettings(ctx, team)
	}); err != nil {
		t.Fatal(err)
	}
	// Members: a direct row, a group row, and a root row that has expired.
	set(root.ID, SubjectUser, direct.ID, nil)
	set(root.ID, SubjectGroup, grpIn.ID, nil)
	set(root.ID, SubjectUser, rootExpired.ID, &past)
	for _, u := range []*User{direct, viaGroup, outsider, rootExpired, belowExpired} {
		set(below, SubjectUser, u.ID, nil)
	}
	set(below, SubjectGroup, grpIn.ID, nil)
	set(below, SubjectGroup, grpOut.ID, nil)
	set(root.ID, SubjectUser, belowExpired.ID, nil)
	set(below, SubjectUser, belowExpired.ID, &past) // an expired row below grants nothing: not listed
	// A space without members_only is never listed.
	set(openBelow, SubjectUser, outsider.ID, nil)

	names := func(rows []*MembersOnlyRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.NodeID+"/"+r.SubjectKind+"/"+r.SubjectID)
		}
		sort.Strings(out)
		return out
	}
	want := names([]*MembersOnlyRow{
		{Permission: Permission{NodeID: below, SubjectKind: SubjectUser, SubjectID: outsider.ID}},
		{Permission: Permission{NodeID: below, SubjectKind: SubjectUser, SubjectID: rootExpired.ID}},
		{Permission: Permission{NodeID: below, SubjectKind: SubjectGroup, SubjectID: grpOut.ID}},
	})
	check := func(sc MembersOnlyScope, limit int, wantN []string) {
		t.Helper()
		got, err := s.MembersOnlyViolations(ctx, sc, time.Now(), limit)
		if err != nil {
			t.Fatal(err)
		}
		g := names(got)
		if len(g) != len(wantN) {
			t.Fatalf("scope %+v: got %v, want %v", sc, g, wantN)
		}
		for i := range g {
			if g[i] != wantN[i] {
				t.Fatalf("scope %+v: got %v, want %v", sc, g, wantN)
			}
		}
		for _, r := range got {
			if r.FolderID != team.ID {
				t.Errorf("folder = %q, want %q", r.FolderID, team.ID)
			}
		}
	}
	check(MembersOnlyScope{}, 0, want)
	check(MembersOnlyScope{AccountID: a}, 0, want)
	check(MembersOnlyScope{AccountID: a, FolderID: team.ID}, 0, want)
	check(MembersOnlyScope{AccountID: a, FolderID: open.ID}, 0, nil)
	check(MembersOnlyScope{AccountID: "acc_other"}, 0, nil)
	check(MembersOnlyScope{NodeID: below, SubjectKind: SubjectUser, SubjectID: outsider.ID}, 0,
		[]string{below + "/user/" + outsider.ID})
	check(MembersOnlyScope{NodeID: below, SubjectKind: SubjectUser, SubjectID: direct.ID}, 0, nil)
	if got, err := s.MembersOnlyViolations(ctx, MembersOnlyScope{}, time.Now(), 2); err != nil || len(got) != 2 {
		t.Errorf("limit 2: %d rows, %v", len(got), err)
	}
}

// TestMembersOnlyPlanDrivesFromPermissions: the selector scans permissions, which are far fewer than nodes, and
// neither walks the nodes of a space nor sorts in a temporary b-tree.
func TestMembersOnlyPlanDrivesFromPermissions(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	for name, sc := range map[string]MembersOnlyScope{
		"all accounts": {},
		"one account":  {AccountID: "acc_a"},
		"one space":    {AccountID: "acc_a", FolderID: "fld_a"},
		"one row":      {AccountID: "acc_a", FolderID: "fld_a", NodeID: "nod_a", SubjectKind: SubjectUser, SubjectID: "usr_a"},
	} {
		query, args := membersOnlySQL(sc, time.Now(), 200)
		p := explainPlan(t, s, query, args...)
		if !strings.Contains(p, "pm") || !strings.HasPrefix(p, "SEARCH pm") && !strings.HasPrefix(p, "SCAN pm") {
			t.Errorf("%s: plan %q does not start with permissions", name, p)
		}
		if strings.Contains(p, "nodes_folder") || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("%s: plan %q walks the nodes of a space or sorts", name, p)
		}
	}
}
