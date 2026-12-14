// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"
)

func TestReadingPositionRoundTrip(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	ctx := context.Background()
	if _, found, err := s.ReadingPositionOf(ctx, "usr_b", "nod_n"); err != nil || found {
		t.Fatalf("empty position: found = %v, err = %v", found, err)
	}
	at := time.Unix(80_000, 0)
	for _, p := range []ReadingPosition{{Locator: "chapter-1", Fraction: .2}, {Locator: "chapter-2", Fraction: .75}} {
		if err := s.Write(ctx, func(tx *Tx) error { return tx.SetReadingPosition(ctx, "acc_n", "usr_b", "nod_n", p, at) }); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Minute)
	}
	got, found, err := s.ReadingPositionOf(ctx, "usr_b", "nod_n")
	if err != nil || !found || got.Locator != "chapter-2" || got.Fraction != .75 || !got.UpdatedAt.Equal(time.Unix(80_000, 0).Add(time.Minute)) {
		t.Fatalf("position = %+v, found %v, err %v", got, found, err)
	}
}

func TestReadingPositionCascadesAndChecks(t *testing.T) {
	t.Parallel()
	for name, del := range map[string]string{"user": "DELETE FROM users WHERE id = 'usr_b'", "node": "DELETE FROM nodes WHERE id = 'nod_n'", "account": "DELETE FROM accounts WHERE id = 'acc_n'"} {
		t.Run(name, func(t *testing.T) {
			s := openTest(t)
			seedNotify(t, s)
			ctx := context.Background()
			if err := s.Write(ctx, func(tx *Tx) error {
				return tx.SetReadingPosition(ctx, "acc_n", "usr_b", "nod_n", ReadingPosition{Locator: "x", Fraction: .5}, time.Unix(1, 0))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.w.ExecContext(ctx, del); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := s.r.QueryRowContext(ctx, "SELECT COUNT(*) FROM reading_positions").Scan(&n); err != nil || n != 0 {
				t.Fatalf("rows after %s delete = %d, %v", name, n, err)
			}
		})
	}
	s := openTest(t)
	seedNotify(t, s)
	for _, in := range []struct {
		locator  string
		fraction float64
	}{{string(make([]byte, 1025)), .5}, {"x", 1.5}} {
		_, err := s.w.ExecContext(context.Background(), `INSERT INTO reading_positions (user_id,node_id,account_id,locator,fraction,updated_at) VALUES ('usr_b','nod_n','acc_n',?,?,0)`, in.locator, in.fraction)
		if err == nil {
			t.Errorf("CHECK accepted locator bytes %d fraction %v", len(in.locator), in.fraction)
		}
	}
}
