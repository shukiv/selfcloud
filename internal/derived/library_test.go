// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"strconv"
	"testing"
)

func TestBulkTagsQueueLimits(t *testing.T) {
	// Large enough that the three-quarter bound does not refuse first.
	q := newQueue(400, perAccountQueue)
	enqueue := func(acc string, i int, bulk bool) bool {
		j := job{tags: true, bulk: bulk, accountID: acc, blobID: acc + strconv.Itoa(i)}
		if !q.reserve(j) {
			return false
		}
		q.push(j)
		return true
	}
	for i := range 100 {
		if !enqueue("a", i, true) {
			t.Fatalf("refused A at %d", i)
		}
	}
	if enqueue("a", 100, true) {
		t.Fatal("admitted a 101st bulk job for one account")
	}
	if !enqueue("a", 101, false) {
		t.Fatal("bulk reads spent the lazy allowance")
	}
	for i := range 99 {
		if !enqueue("b", i, true) {
			t.Fatalf("refused B at %d", i)
		}
	}
	if enqueue("c", 0, true) {
		t.Fatal("admitted bulk at 200 waiting tag reads")
	}
	if j, ok := q.pop(); !ok || j.bulk {
		t.Fatalf("first job = %+v, want lazy", j)
	}
	if !enqueue("c", 0, true) {
		t.Fatal("a pop did not free capacity")
	}
}

func TestBulkTagsLeaveAQuarterOfASmallQueue(t *testing.T) {
	for _, tc := range []struct{ limit, bulk int }{{1, 0}, {2, 1}, {8, 6}, {16, 12}} {
		q := newQueue(tc.limit, perAccountQueue)
		admitted := 0
		for i := range tc.limit {
			if j := (job{tags: true, bulk: true, accountID: "a", blobID: "b" + strconv.Itoa(i)}); q.reserve(j) {
				q.push(j)
				admitted++
			}
		}
		if admitted != tc.bulk {
			t.Fatalf("limit %d admitted %d bulk reads, want %d", tc.limit, admitted, tc.bulk)
		}
		if !q.reserve(job{accountID: "other", blobID: "thumb"}) {
			t.Fatalf("limit %d: a thumbnail found no place after the bulk reads", tc.limit)
		}
	}
}

func TestLazyTagsBeforeThumbnailsBeforeBulk(t *testing.T) {
	f := newFixture(t, 8)
	blob := func() string { return f.putBlob(f.acc, []byte("song")) }
	bulk, thumb, promoted, lazy := blob(), blob(), blob(), blob()
	if err := f.pool.RequestBulkTags(f.ctx, f.acc, bulk); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Request(f.ctx, f.acc, thumb, 64, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.RequestBulkTags(f.ctx, f.acc, promoted); err != nil {
		t.Fatal(err)
	}
	for _, bl := range []string{lazy, promoted} {
		if _, err := f.pool.RequestTags(f.ctx, f.acc, bl, nil); err != nil {
			t.Fatal(err)
		}
	}
	if f.queued() != 4 {
		t.Fatalf("got %d jobs after promotion", f.queued())
	}
	for _, want := range []string{lazy, promoted, thumb, bulk} {
		got, ok := f.pool.q.pop()
		if !ok || got.blobID != want {
			t.Fatalf("got %+v, want %s", got, want)
		}
	}
}
