// SPDX-License-Identifier: AGPL-3.0-or-later

package sweep

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/blob"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

type membersOnlyWorld struct {
	st               *store.Store
	w                *Sweeper
	acc, folder      string
	root, below      string
	outsider, member string
}

func newMembersOnlyWorld(t *testing.T) *membersOnlyWorld {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "selfcloud.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	acc := &store.Account{ID: id.New("acc"), Name: "A", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now}
	folder := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "Team", NameKey: "team", MembersOnly: true,
		CreatedAt: now, UpdatedAt: now}
	mkUser := func(email string) *store.User {
		return &store.User{ID: id.New("usr"), AccountID: acc.ID, Email: email, EmailKey: email, Locale: "en",
			Role: store.RoleMember, Status: store.UserPending, CreatedAt: now, UpdatedAt: now}
	}
	member, outsider := mkUser("m@example.com"), mkUser("o@example.com")
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		if err := tx.InsertFolder(ctx, folder, "usr_test"); err != nil {
			return err
		}
		if err := tx.InsertUser(ctx, member); err != nil {
			return err
		}
		if err := tx.InsertUser(ctx, outsider); err != nil {
			return err
		}
		return tx.UpdateFolderSettings(ctx, folder)
	}); err != nil {
		t.Fatal(err)
	}
	root, err := st.RootNode(ctx, acc.ID, folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	dirNode := &store.Node{ID: id.New("nod"), AccountID: acc.ID, FolderID: folder.ID, ParentID: root.ID, Name: "d", NameKey: "d",
		Kind: store.KindDir, CreatedAt: now, ModifiedAt: now, CreatedBy: "usr_test", ModifiedBy: "usr_test"}
	if err := st.Write(ctx, func(tx *store.Tx) error { return tx.InsertNode(ctx, dirNode) }); err != nil {
		t.Fatal(err)
	}
	return &membersOnlyWorld{st: st, w: New(Options{Store: st, Blobs: blobs, DeleteGrace: time.Hour}), acc: acc.ID,
		folder: folder.ID, root: root.ID, below: dirNode.ID, member: member.ID, outsider: outsider.ID}
}

func (m *membersOnlyWorld) set(t *testing.T, node, user string, exp *time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := m.st.Write(ctx, func(tx *store.Tx) error {
		return tx.SetPermission(ctx, &store.Permission{NodeID: node, AccountID: m.acc, SubjectKind: store.SubjectUser,
			SubjectID: user, Role: store.RoleViewer, CreatedAt: store.Now(), CreatedBy: "k", ExpiresAt: exp})
	}); err != nil {
		t.Fatal(err)
	}
}

func (m *membersOnlyWorld) has(t *testing.T, node, user string) bool {
	t.Helper()
	rows, err := m.st.NodePermissions(context.Background(), m.acc, node)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rows {
		if p.SubjectID == user {
			return true
		}
	}
	return false
}

func (m *membersOnlyWorld) audits(t *testing.T) int {
	t.Helper()
	entries, _, err := m.st.AuditLog(context.Background(), m.acc, "", false, store.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Action == "node.sharing_removed" && e.ActorKind == "system" && e.Details["reason"] == "members_only" {
			n++
		}
	}
	return n
}

// TestSweepPrunesRowsOfSubjectsWithoutTheRoot: a row that already broke the rule is removed, with an audit entry under
// the system actor; a member's row stays; an expired row below is not touched or counted.
func TestSweepPrunesRowsOfSubjectsWithoutTheRoot(t *testing.T) {
	m := newMembersOnlyWorld(t)
	past := time.Now().Add(-time.Hour)
	m.set(t, m.root, m.member, nil)
	m.set(t, m.below, m.member, nil)
	m.set(t, m.below, m.outsider, nil)
	res, err := m.w.Once(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.MembersOnly != 1 || res.Failed != 0 {
		t.Errorf("pass = %+v; want one row removed, none failed", res)
	}
	if m.has(t, m.below, m.outsider) || !m.has(t, m.below, m.member) || m.audits(t) != 1 {
		t.Error("the sweep did not remove exactly the outsider's row with one audit entry")
	}

	// An expired row below grants nothing: it is neither deleted nor counted.
	m2 := newMembersOnlyWorld(t)
	m2.set(t, m2.below, m2.outsider, &past)
	res, err = m2.w.Once(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.MembersOnly != 0 || m2.audits(t) != 0 {
		t.Errorf("an expired row below was counted: %+v", res)
	}
}

// TestSweepPrunesBelowRowsWhenTheRootExpires: a root row expires, writing nothing; the pass whose clock is past the
// expiry removes the rows below it.
func TestSweepPrunesBelowRowsWhenTheRootExpires(t *testing.T) {
	m := newMembersOnlyWorld(t)
	at := time.Now().Add(time.Hour)
	m.set(t, m.root, m.member, &at)
	m.set(t, m.below, m.member, nil)
	res, err := m.w.Once(context.Background(), time.Now())
	if err != nil || res.MembersOnly != 0 || !m.has(t, m.below, m.member) {
		t.Fatalf("before the expiry: %+v, %v, row kept = %v", res, err, m.has(t, m.below, m.member))
	}
	res, err = m.w.Once(context.Background(), at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if res.MembersOnly != 1 || m.has(t, m.below, m.member) || m.audits(t) != 1 {
		t.Errorf("after the expiry: %+v, row kept = %v, audits = %d", res, m.has(t, m.below, m.member), m.audits(t))
	}
}

// TestSweepKeepsARowWhoseSubjectIsAMemberAgain: the candidate list is taken, then the subject is given a root row; the
// per-row transaction reads the row again and leaves it alone.
func TestSweepKeepsARowWhoseSubjectIsAMemberAgain(t *testing.T) {
	m := newMembersOnlyWorld(t)
	ctx := context.Background()
	m.set(t, m.below, m.outsider, nil)
	rows, err := m.st.MembersOnlyViolations(ctx, store.MembersOnlyScope{}, time.Now(), membersOnlyBatch)
	if err != nil || len(rows) != 1 {
		t.Fatalf("listing = %d rows, %v", len(rows), err)
	}
	m.set(t, m.root, m.outsider, nil) // a re-grant that raced the sweep
	if err := m.w.pruneMembersOnlyRow(ctx, rows[0], time.Now()); err != store.ErrNotFound {
		t.Errorf("per-row prune = %v; want ErrNotFound", err)
	}
	if !m.has(t, m.below, m.outsider) || m.audits(t) != 0 {
		t.Error("a re-granted subject lost its row")
	}
}
