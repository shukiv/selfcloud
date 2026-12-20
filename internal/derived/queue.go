// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"slices"
	"sync"
)

const (
	// maxWaitingTags is how many tag reads, lazy and bulk, may wait before a bulk read is refused (decision 284). At a
	// limit of 266 or less (the default is 256) the three-quarter bound in reserve refuses bulk reads first.
	maxWaitingTags = 200
	// maxAccountBulk is how many bulk reads of one account may wait. Bulk reads do not spend perAccount.
	maxAccountBulk = 100
)

// queue holds the jobs waiting for a worker. It is round-robin across accounts: each account with work waits in
// turn, so one account's backlog does not hold the workers while another account waits (design decision 33).
// Jobs wait in three lanes, each round-robin on its own, and a worker takes from the first lane that has a job: lazy
// tag reads (someone is looking at the file), then every other job (thumbnails, conversions), then bulk tag reads
// (a library visit or an upload, decision 284). A running job is never interrupted.
//
// A request reserves a place before it writes anything. A reservation counts against the total and against its
// account until the job is popped or the reservation is released, so a request that finds the queue full costs no
// writer lock, and a reserved request that fails after reserving releases the place without a compensating write.
type queue struct {
	mu         sync.Mutex
	limit      int            // most reservations and queued jobs at once, over all accounts
	perAccount int            // most reservations and queued non-bulk jobs of one account
	total      int            // reservations plus queued jobs
	tags       int            // reservations plus queued tag reads, lazy and bulk
	counts     map[string]int // reservations plus queued non-bulk jobs, per account
	bulkCounts map[string]int // reservations plus queued bulk jobs, per account
	lazy       lane
	normal     lane
	bulk       lane
	// promoted has an entry for each reserved or queued bulk job, true once a lazy request for its blob moved it to the
	// lazy lane. A lazy request can come between the pending row's commit and the push, so the mark is kept from the
	// reservation on. Blob IDs are unique across accounts.
	promoted map[string]bool
	// ready holds one token per queued job. Its capacity is the limit, which is never exceeded, so a push never waits.
	ready chan struct{}
}

// lane is one priority's jobs, per account, and the accounts with jobs in the order they are served.
type lane struct {
	jobs   map[string][]job
	active []string
}

func newQueue(limit, perAccount int) *queue {
	return &queue{limit: limit, perAccount: perAccount,
		counts: map[string]int{}, bulkCounts: map[string]int{}, promoted: map[string]bool{},
		ready: make(chan struct{}, limit)}
}

// reserve takes a place for a job. It reports false, and takes nothing, when the total or the account's share is full.
// A bulk read is also refused once three quarters of the limit are taken (always leaving at least one place), so
// thumbnails and lazy reads of every account keep a quarter of a small queue; while maxWaitingTags tag reads wait;
// while its account has maxAccountBulk bulk reads waiting; and while its blob already has a bulk place.
func (q *queue) reserve(j job) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.total >= q.limit {
		return false
	}
	if j.bulk {
		if _, reserved := q.promoted[j.blobID]; reserved || q.total >= q.limit-max(q.limit/4, 1) ||
			q.tags >= maxWaitingTags || q.bulkCounts[j.accountID] >= maxAccountBulk {
			return false
		}
		q.bulkCounts[j.accountID]++
		q.promoted[j.blobID] = false
	} else {
		if q.counts[j.accountID] >= q.perAccount {
			return false
		}
		q.counts[j.accountID]++
	}
	if j.tags {
		q.tags++
	}
	q.total++
	return true
}

// release gives back a place that was reserved and not pushed.
func (q *queue) release(j job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.releaseLocked(j)
}

func (q *queue) releaseLocked(j job) {
	q.total--
	if j.tags {
		q.tags--
	}
	counts := q.counts
	if j.bulk {
		counts = q.bulkCounts
		delete(q.promoted, j.blobID)
	}
	counts[j.accountID]--
	if counts[j.accountID] == 0 {
		delete(counts, j.accountID)
	}
}

func (l *lane) push(j job) {
	if l.jobs == nil {
		l.jobs = map[string][]job{}
	}
	acc := j.accountID
	if len(l.jobs[acc]) == 0 {
		l.active = append(l.active, acc)
	}
	l.jobs[acc] = append(l.jobs[acc], j)
}

// push queues a job for a reserved place. The place stays counted until the job is popped.
func (q *queue) push(j job) {
	q.mu.Lock()
	switch {
	case j.bulk && !q.promoted[j.blobID]:
		q.bulk.push(j)
	case j.tags:
		q.lazy.push(j)
	default:
		q.normal.push(j)
	}
	q.mu.Unlock()
	q.ready <- struct{}{}
}

// promote moves a waiting bulk read of blob to the lazy lane, when someone asks for it, without another token,
// reservation or write. The read stays counted against its account's bulk allowance until it is popped.
func (q *queue) promote(acc, blob string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if promoted, ok := q.promoted[blob]; !ok || promoted {
		return
	}
	q.promoted[blob] = true
	list := q.bulk.jobs[acc]
	for i, j := range list {
		if j.blobID != blob {
			continue
		}
		q.lazy.push(j)
		if len(list) == 1 {
			delete(q.bulk.jobs, acc)
			k := slices.Index(q.bulk.active, acc)
			q.bulk.active = slices.Delete(q.bulk.active, k, k+1)
		} else {
			q.bulk.jobs[acc] = slices.Delete(list, i, i+1)
		}
		return
	}
}

// pop takes the next job in turn from the first lane that has one. It is called once for each token received from ready.
func (q *queue) pop() (job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, l := range []*lane{&q.lazy, &q.normal, &q.bulk} {
		if len(l.active) == 0 {
			continue
		}
		acc := l.active[0]
		l.active = l.active[1:]
		list := l.jobs[acc]
		j := list[0]
		if len(list) == 1 {
			delete(l.jobs, acc)
		} else {
			l.jobs[acc] = list[1:]
			l.active = append(l.active, acc)
		}
		q.releaseLocked(j)
		return j, true
	}
	return job{}, false
}
