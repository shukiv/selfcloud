// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// TestPruneVersionsExcludesContributorWritesFromCount: only normal versions count toward maxCount; age still removes either kind.
func TestPruneVersionsExcludesContributorWritesFromCount(t *testing.T) {
	t.Parallel()
	fx := newLockFixture(t)
	ctx := context.Background()
	base := fx.clock.Now().Add(-time.Hour)
	var normal, contributor []*Version
	for i := 0; i < 3; i++ {
		v := &Version{ID: id.New("ver"), AccountID: fx.acc, NodeID: fx.a.ID, BlobID: id.New("blb"),
			ETag: "normal", CreatedAt: base, CreatedBy: "editor", ReplacedAt: base.Add(time.Duration(i) * time.Minute),
			ReplacedBy: "editor"}
		if err := fx.s.Write(ctx, func(tx *Tx) error { return tx.InsertVersion(ctx, v) }); err != nil {
			t.Fatal(err)
		}
		normal = append(normal, v)
	}
	for i := 0; i < 5; i++ {
		v := &Version{ID: id.New("ver"), AccountID: fx.acc, NodeID: fx.a.ID, BlobID: id.New("blb"),
			ETag: "contributor", CreatedAt: base, CreatedBy: "editor", ReplacedAt: base.Add(time.Duration(i+3) * time.Minute),
			ReplacedBy: "contributor", ContributorWrite: true}
		if err := fx.s.Write(ctx, func(tx *Tx) error { return tx.InsertVersion(ctx, v) }); err != nil {
			t.Fatal(err)
		}
		contributor = append(contributor, v)
	}
	var removed int
	if err := fx.s.Write(ctx, func(tx *Tx) error {
		var err error
		removed, _, err = tx.PruneVersions(ctx, fx.acc, fx.a.ID, 2, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("count prune removed %d versions, want the oldest normal version only", removed)
	}
	for _, v := range contributor {
		if _, err := fx.s.Version(ctx, fx.acc, fx.a.ID, v.ID); err != nil {
			t.Errorf("contributor version %s was removed by count pruning: %v", v.ID, err)
		}
	}
	if _, err := fx.s.Version(ctx, fx.acc, fx.a.ID, normal[0].ID); err == nil {
		t.Errorf("oldest normal version %s survived count pruning", normal[0].ID)
	}
	cutoff := base.Add(10 * time.Minute)
	if err := fx.s.Write(ctx, func(tx *Tx) error {
		var err error
		removed, _, err = tx.PruneVersions(ctx, fx.acc, fx.a.ID, 2, &cutoff)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if removed != 7 {
		t.Errorf("age prune removed %d versions, want all seven remaining versions", removed)
	}
}
