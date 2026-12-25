// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The budget's sum must be answered from the covering index derived_ready_size, not by reading every ready row.
func TestReadyDerivedBytesUsesTheCoveringIndex(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	rows, err := s.r.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+readyDerivedBytesSQL)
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
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(plan, "; ")
	if !strings.Contains(got, "USING COVERING INDEX derived_ready_size") {
		t.Fatalf("budget plan = %q, want USING COVERING INDEX derived_ready_size", got)
	}
}

// plainReadySum is the sum the budget must equal, read without the budget query.
func plainReadySum(t *testing.T, s *Store) int64 {
	t.Helper()
	rows, err := s.r.QueryContext(context.Background(), `SELECT state, size FROM derived`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sum int64
	for rows.Next() {
		var state string
		var size int64
		if err := rows.Scan(&state, &size); err != nil {
			t.Fatal(err)
		}
		if state == "ready" {
			sum += size
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sum
}

// The budget figure equals a plain sum after installs, evictions, failures and deletes, in a write and outside one.
func TestReadyDerivedBytesEqualsPlainSum(t *testing.T) {
	t.Parallel()
	s, _ := searchFixture(t)
	ctx := context.Background()
	now := time.UnixMilli(1_000)
	check := func(step string, want int64) {
		t.Helper()
		plain := plainReadySum(t, s)
		if plain != want {
			t.Fatalf("%s: plain sum = %d, want %d", step, plain, want)
		}
		if got, err := s.ReadyDerivedBytes(ctx); err != nil || got != plain {
			t.Fatalf("%s: store budget = %d, %v; want %d", step, got, err, plain)
		}
		if err := s.Write(ctx, func(tx *Tx) error {
			got, err := tx.ReadyDerivedBytes(ctx)
			if err == nil && got != plain {
				err = fmt.Errorf("tx budget = %d, want %d", got, plain)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	check("empty", 0)

	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertBlob(ctx, &Blob{ID: "blb_a", AccountID: "acc_a", Size: 10, SHA256: "00", State: BlobLive,
			CreatedAt: now}); err != nil {
			return err
		}
		for i := 1; i <= 6; i++ {
			d := &Derived{ID: fmt.Sprintf("drv_%d", i), AccountID: "acc_a", BlobID: "blb_a", Kind: "thumb",
				Converter: fmt.Sprintf("c%d", i), CreatedAt: now}
			if _, err := tx.InsertDerivedPending(ctx, d); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check("pending only", 0)

	// Installs: three rows become ready.
	if err := s.Write(ctx, func(tx *Tx) error {
		for i, size := range []int64{100, 250, 4000} {
			if _, err := tx.CompleteDerived(ctx, "acc_a", fmt.Sprintf("drv_%d", i+1), size, "", now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check("after installs", 4350)

	// A failure of a pending row adds nothing; a pending row completing later adds its size.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.FailDerived(ctx, "acc_a", "drv_4", "boom", now, 1, time.Time{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("after a failure", 4350)

	// Eviction of the least used row (file already gone), then a direct delete.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.DeleteDerivedRow(ctx, "acc_a", "drv_3")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("after an eviction", 350)

	// Row delete of a blob's rows: all of the rest go.
	if err := s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.CompleteDerived(ctx, "acc_a", "drv_5", 7, "", now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check("before the blob's rows go", 357)
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.DeleteDerivedForBlob(ctx, "acc_a", "blb_a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("after the blob's rows go", 0)
}

// TestReadyDerivedBytesBenchmark times the budget query on a large table. It runs only with SELFCLOUD_DERIVED_BENCH=1,
// because it fills a database with up to 500,000 rows.
func TestReadyDerivedBytesBenchmark(t *testing.T) {
	if os.Getenv("SELFCLOUD_DERIVED_BENCH") != "1" {
		t.Skip("set SELFCLOUD_DERIVED_BENCH=1 to run")
	}
	ctx := context.Background()
	s, _ := searchFixture(t)
	if _, err := s.w.ExecContext(ctx, `INSERT INTO blobs (id, account_id, size, sha256, state, created_at)
		VALUES ('blb_a', 'acc_a', 1, '00', 'live', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.ExecContext(ctx, `DROP INDEX derived_ready_size`); err != nil {
		t.Fatal(err)
	}
	fill := func(from, to int) {
		t.Helper()
		// Ready rows from..to, plus a few thousand pending and failed rows alongside.
		if _, err := s.w.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT ? UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO derived (id, account_id, blob_id, kind, converter, state, size, created_at, last_used_at)
			SELECT 'drv_' || i, 'acc_a', 'blb_a', 'thumb', 'c' || i, 'ready', 1000 + (i % 5000), i, i FROM n`, from, to); err != nil {
			t.Fatal(err)
		}
	}
	fill(1, 200_000)
	if _, err := s.w.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 4000)
		INSERT INTO derived (id, account_id, blob_id, kind, converter, state, size, created_at, last_used_at, failed_at)
		SELECT 'drx_' || i, 'acc_a', 'blb_a', 'thumb', 'x' || i, CASE WHEN i % 2 = 0 THEN 'pending' ELSE 'failed' END,
			0, i, i, CASE WHEN i % 2 = 0 THEN NULL ELSE i END FROM n`); err != nil {
		t.Fatal(err)
	}
	timeQuery := func(label string) {
		t.Helper()
		const reps = 20
		var total time.Duration
		for i := 0; i < reps; i++ {
			start := time.Now()
			if _, err := s.ReadyDerivedBytes(ctx); err != nil {
				t.Fatal(err)
			}
			total += time.Since(start)
		}
		t.Logf("%-40s %8.3f ms per query", label, float64(total.Microseconds())/reps/1000)
	}
	withIndex := func() {
		if _, err := s.w.ExecContext(ctx, `CREATE INDEX derived_ready_size ON derived (state, size)`); err != nil {
			t.Fatal(err)
		}
	}
	withoutIndex := func() {
		if _, err := s.w.ExecContext(ctx, `DROP INDEX derived_ready_size`); err != nil {
			t.Fatal(err)
		}
	}
	for _, rows := range []int{200_000, 500_000} {
		if rows == 500_000 {
			fill(200_001, 500_000)
		}
		timeQuery(fmt.Sprintf("%d ready rows, without index", rows))
		withIndex()
		timeQuery(fmt.Sprintf("%d ready rows, with index", rows))
		if rows == 500_000 {
			// One Install-sized write: the budget query plus one insert, in one write transaction.
			var total time.Duration
			const reps = 20
			for i := 0; i < reps; i++ {
				start := time.Now()
				if err := s.Write(ctx, func(tx *Tx) error {
					if _, err := tx.ReadyDerivedBytes(ctx); err != nil {
						return err
					}
					_, err := tx.q.ExecContext(ctx, `INSERT INTO derived (id, account_id, blob_id, kind, converter, state, size,
						created_at, last_used_at) VALUES (?, 'acc_a', 'blb_a', 'thumb', ?, 'ready', 1234, 0, 0)`,
						fmt.Sprintf("drw_%d", i), fmt.Sprintf("w%d", i))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				total += time.Since(start)
			}
			t.Logf("%-40s %8.3f ms per write tx", "500000 rows, install-sized, with index", float64(total.Microseconds())/reps/1000)
			withoutIndex()
			total = 0
			for i := 0; i < reps; i++ {
				start := time.Now()
				if err := s.Write(ctx, func(tx *Tx) error {
					if _, err := tx.ReadyDerivedBytes(ctx); err != nil {
						return err
					}
					_, err := tx.q.ExecContext(ctx, `INSERT INTO derived (id, account_id, blob_id, kind, converter, state, size,
						created_at, last_used_at) VALUES (?, 'acc_a', 'blb_a', 'thumb', ?, 'ready', 1234, 0, 0)`,
						fmt.Sprintf("drv_w%d", i), fmt.Sprintf("v%d", i))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				total += time.Since(start)
			}
			t.Logf("%-40s %8.3f ms per write tx", "500000 rows, install-sized, without index", float64(total.Microseconds())/reps/1000)
		} else {
			withoutIndex()
		}
	}
}
