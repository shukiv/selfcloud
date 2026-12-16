// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestBookAnnotationCRUDAndOrder(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	seedNotify(t, s)
	ctx := context.Background()
	at := time.UnixMilli(1200)
	first, second := BookAnnotation{ID: id.New("ann"), Locator: "cfi-1", Color: "yellow", Quote: "one"},
		BookAnnotation{ID: id.New("ann"), Locator: "cfi-2", Color: "blue", Quote: "two"}
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.AddBookAnnotation(ctx, "acc_n", "usr_b", "nod_n", first, at); err != nil {
			return err
		}
		return tx.AddBookAnnotation(ctx, "acc_n", "usr_b", "nod_n", second, at)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.BookAnnotationsOf(ctx, "usr_b", "nod_n")
	wantFirst, wantSecond := first.ID, second.ID
	if wantSecond < wantFirst {
		wantFirst, wantSecond = wantSecond, wantFirst
	}
	if err != nil || len(got) != 2 || got[0].ID != wantFirst || got[1].ID != wantSecond {
		t.Fatalf("ordered annotations = %+v, %v", got, err)
	}
	updatedAt := at.Add(time.Second)
	var updated BookAnnotation
	if err := s.Write(ctx, func(tx *Tx) error {
		var found bool
		var err error
		updated, found, err = tx.UpdateBookAnnotation(ctx, "usr_b", "nod_n", first.ID, nil, stringPointer("changed"), updatedAt)
		if err == nil && !found {
			t.Fatalf("annotation was not found for update")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if updated.Note != "changed" || updated.Color != "yellow" || !updated.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("updated annotation = %+v", updated)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		deleted, err := tx.DeleteBookAnnotation(ctx, "usr_b", "nod_n", first.ID)
		if err == nil && !deleted {
			t.Fatalf("annotation was not found for delete")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.BookAnnotationsOf(ctx, "usr_b", "nod_n")
	if err != nil || len(got) != 1 || got[0].ID != second.ID {
		t.Fatalf("after delete = %+v, %v", got, err)
	}
}

func TestBookAnnotationCascadesAndChecks(t *testing.T) {
	t.Parallel()
	for name, del := range map[string]string{"user": "DELETE FROM users WHERE id = 'usr_b'", "node": "DELETE FROM nodes WHERE id = 'nod_n'", "account": "DELETE FROM accounts WHERE id = 'acc_n'"} {
		t.Run(name, func(t *testing.T) {
			s := openTest(t)
			seedNotify(t, s)
			ctx := context.Background()
			if err := s.Write(ctx, func(tx *Tx) error {
				return tx.AddBookAnnotation(ctx, "acc_n", "usr_b", "nod_n", BookAnnotation{ID: id.New("ann"), Locator: "x", Color: "yellow", Quote: "q"}, time.UnixMilli(1))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.w.ExecContext(ctx, del); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := s.r.QueryRowContext(ctx, "SELECT COUNT(*) FROM book_annotations").Scan(&count); err != nil || count != 0 {
				t.Fatalf("rows after %s delete = %d, %v", name, count, err)
			}
		})
	}
	s := openTest(t)
	seedNotify(t, s)
	for _, values := range []struct{ locator, color, quote string }{{"", "yellow", "q"}, {"x", "red", "q"}} {
		_, err := s.w.ExecContext(context.Background(), `INSERT INTO book_annotations
			(id,user_id,node_id,account_id,locator,color,quote,note,created_at,updated_at) VALUES (?,?,?,?,?,?,?,'',0,0)`,
			id.New("ann"), "usr_b", "nod_n", "acc_n", values.locator, values.color, values.quote)
		if err == nil {
			t.Errorf("CHECK accepted locator %q and color %q", values.locator, values.color)
		}
	}
}

func stringPointer(value string) *string { return &value }
