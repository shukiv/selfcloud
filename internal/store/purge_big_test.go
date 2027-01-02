// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !race

package store

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPurgeBig(t *testing.T) {
	if testing.Short() || os.Getenv("SELFCLOUD_PURGE_BIG") != "1" {
		t.Skip("set SELFCLOUD_PURGE_BIG=1")
	}
	measurePurge(t, purgeTreeFixture(t, 100, 99, 1))
	s := purgeTreeFixture(t, 100, 99, 1)
	ctx := context.Background()
	start := time.Now()
	if err := s.Write(ctx, func(tx *Tx) error {
		_, _, err := tx.PurgeNode(ctx, "acc_a", "tree")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("single write %v", time.Since(start))
}
