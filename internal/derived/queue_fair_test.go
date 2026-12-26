// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"fmt"
	"testing"
)

func fairQueue(t *testing.T, workers int) *queue {
	t.Helper()
	q := newQueue(100, 50)
	q.setWorkers(workers)
	return q
}

func fairPush(t *testing.T, q *queue, acc string, n int) {
	t.Helper()
	for i := range n {
		j := job{accountID: acc, blobID: fmt.Sprintf("%s%d", acc, i), derivedID: fmt.Sprintf("%s%d", acc, i)}
		if !q.reserve(j) {
			t.Fatalf("reserve %s%d refused", acc, i)
		}
		q.push(j)
	}
}

func fairPop(t *testing.T, q *queue) job {
	t.Helper()
	j, ok := q.pop()
	if !ok {
		t.Fatal("pop found no job")
	}
	return j
}

func TestFairSecondPopSkipsAccountAtCap(t *testing.T) {
	q := fairQueue(t, 2)
	fairPush(t, q, "A", 4)
	if j := fairPop(t, q); j.accountID != "A" {
		t.Fatalf("first pop = %s", j.accountID)
	}
	// B arrives while A's job runs: plain rotation would hand A's second job to the other worker.
	fairPush(t, q, "B", 1)
	if j := fairPop(t, q); j.accountID != "B" {
		t.Fatalf("second pop = %s, want B while A runs a job", j.accountID)
	}
}

func TestFairWorkConserving(t *testing.T) {
	q := fairQueue(t, 2)
	fairPush(t, q, "A", 3)
	if a, b := fairPop(t, q), fairPop(t, q); a.derivedID != "A0" || b.derivedID != "A1" {
		t.Fatalf("pops = %s %s", a.derivedID, b.derivedID)
	}
}

func TestFairAccountEligibleAgainAfterDone(t *testing.T) {
	q := fairQueue(t, 2)
	fairPush(t, q, "A", 4)
	fairPush(t, q, "B", 2)
	a := fairPop(t, q)
	b := fairPop(t, q)
	if a.accountID != "A" || b.accountID != "B" {
		t.Fatalf("pops = %s %s", a.accountID, b.accountID)
	}
	q.done(a)
	// B is at its cap now and A is free: A goes next although B is first in rotation.
	if j := fairPop(t, q); j.accountID != "A" {
		t.Fatalf("pop after done = %s, want A", j.accountID)
	}
}

func TestFairOneWorkerFollowsRotation(t *testing.T) {
	q := fairQueue(t, 1)
	fairPush(t, q, "A", 2)
	fairPush(t, q, "B", 2)
	var got []string
	for range 4 {
		j := fairPop(t, q)
		got = append(got, j.derivedID)
		q.done(j)
		if n := q.running[j.accountID]; n != 0 {
			t.Fatalf("running count %d after done", n)
		}
	}
	if fmt.Sprint(got) != "[A0 B0 A1 B1]" {
		t.Fatalf("order = %v", got)
	}
	if len(q.running) != 0 {
		t.Fatalf("running = %v", q.running)
	}
}

func TestFairPanicStillDecrements(t *testing.T) {
	q := fairQueue(t, 2)
	fairPush(t, q, "A", 1)
	j := fairPop(t, q)
	func() {
		defer func() { _ = recover() }()
		q.run(j, func(job) { panic("boom") })
	}()
	if len(q.running) != 0 {
		t.Fatalf("running = %v after panic", q.running)
	}
}

func TestFairTokenBalance(t *testing.T) {
	for _, workers := range []int{0, 1, 2, 4} {
		q := fairQueue(t, workers)
		if workers == 0 {
			q.maxRunning = 0
		}
		want := map[string]bool{}
		for i, acc := range []string{"A", "A", "B", "A", "C", "B", "A"} {
			j := job{accountID: acc, blobID: fmt.Sprintf("b%d", i), derivedID: fmt.Sprintf("d%d", i), tags: i%3 == 0}
			if !q.reserve(j) {
				t.Fatalf("reserve %d refused", i)
			}
			q.push(j)
			want[j.derivedID] = true
		}
		for range 7 {
			<-q.ready
			j, ok := q.pop()
			if !ok || !want[j.derivedID] {
				t.Fatalf("workers %d: pop = %v %v", workers, j.derivedID, ok)
			}
			delete(want, j.derivedID)
		}
		if _, ok := q.pop(); ok || len(want) != 0 {
			t.Fatalf("workers %d: leftover %v", workers, want)
		}
	}
}

// Every caller of pop ends the job with run, so the running map empties once the jobs are done.
func TestFairRunLeavesNoRunningEntries(t *testing.T) {
	q := newQueue(100, 50) // the shape ConvertPool uses: no setWorkers
	for _, acc := range []string{"A", "B", "C"} {
		fairPush(t, q, acc, 3)
	}
	for range 9 {
		q.run(fairPop(t, q), func(job) {})
	}
	if len(q.running) != 0 {
		t.Fatalf("running = %v", q.running)
	}
}
