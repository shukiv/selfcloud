// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestReliefAccountsListsOnlyAccountsWithAnOrphanReliefMayFree: only an account with an orphan whose delete_after is not
// after the bound is listed, and the plan reads blobs through blobs_state, never by a scan of blobs.
func TestReliefAccountsListsOnlyAccountsWithAnOrphanReliefMayFree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTest(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	mkAcc := func(name string) *Account {
		return &Account{ID: id.New("acc"), Name: name, Status: AccountActive, CreatedAt: now, UpdatedAt: now}
	}
	old, recent, live := mkAcc("old"), mkAcc("recent"), mkAcc("live")
	blob := func(acc *Account, name, state string, after *time.Time) *Blob {
		return &Blob{ID: id.New("blb"), AccountID: acc.ID, Size: 10, SHA256: name, State: state, DeleteAfter: after, CreatedAt: now}
	}
	early, late := now.Add(-time.Hour), now.Add(time.Hour)
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, a := range []*Account{old, recent, live} {
			if err := tx.InsertAccount(ctx, a); err != nil {
				return err
			}
		}
		for _, b := range []*Blob{
			blob(old, "a", BlobOrphan, &early), blob(old, "b", BlobOrphan, &late),
			blob(recent, "c", BlobOrphan, &late), blob(live, "d", BlobLive, nil),
		} {
			if err := tx.InsertBlob(ctx, b); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReliefAccounts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{old.ID}; !slices.Equal(got, want) {
		t.Fatalf("ReliefAccounts = %v, want %v", got, want)
	}
	var plan []string
	for _, st := range accountPlan(t, s, reliefAccountsSQL, []any{millis(now)}) {
		plan = append(plan, st.detail)
	}
	text := strings.Join(plan, " | ")
	t.Log("plan:", text)
	if !strings.Contains(text, "INDEX blobs_state") || strings.Contains(text, "SCAN blobs") {
		t.Fatalf("plan = %s, want a search through blobs_state and no SCAN blobs", text)
	}
}
