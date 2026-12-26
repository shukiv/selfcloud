// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/webhook"
)

// leaseFixture claims one delivery, holds every send slot with another account, sets the fake clock to `left` before the
// claim's lease end, and starts the lane's attempt, which waits for a slot. It returns the job, a function that frees one
// slot, and the attempt's result channel.
func leaseFixture(t *testing.T, left time.Duration) (*workerFixture, *store.WebhookJob, func(), chan bool) {
	t.Helper()
	wf := newWorkerFixture(t)
	wf.create(t, map[string]any{"url": wf.url("/lease"), "events": []string{"file.created"}})
	wf.emit(t, "a")
	jobs, err := wf.s.store.ClaimWebhookJobs(context.Background(), wf.now(), webhookLease, 1, "")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim = %d, %v", len(jobs), err)
	}
	j := jobs[0]
	for i := 0; i < webhookSendSlots; i++ {
		if !wf.w.slots.acquire(context.Background(), "other") {
			t.Fatal("cannot fill the slots")
		}
	}
	wf.advanceTo(time.UnixMilli(j.Lease).Add(-left))
	res := make(chan bool, 1)
	go func() { res <- wf.w.attempt(context.Background(), j) }()
	time.Sleep(100 * time.Millisecond) // the attempt is now waiting for a slot
	return wf, j, func() { wf.w.slots.release("other") }, res
}

func sentCount(wf *workerFixture, eventID string) int {
	n := 0
	for _, d := range wf.rc.received() {
		if d.Header.Get("Selfcloud-Event-ID") == eventID {
			n++
		}
	}
	return n
}

// A lane granted its slot after its lease has ended, or within the send timeout of its end, sends nothing; the delivery is
// then claimed again after the lease and sent exactly once in all.
func TestWorkerLaneWithoutLeaseLeftDoesNotSend(t *testing.T) {
	t.Parallel()
	for name, left := range map[string]time.Duration{
		"after the lease end":     -time.Second,
		"within the send timeout": webhook.Timeout / 2,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wf, j, free, res := leaseFixture(t, left)
			free()
			select {
			case sent := <-res:
				if sent {
					t.Fatal("the attempt reports an outcome, want no send")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the attempt did not end")
			}
			if n := sentCount(wf, j.EventID); n != 0 {
				t.Fatalf("the lane sent %d requests with no lease left, want 0", n)
			}
			// The lane gave its slot back.
			wf.w.slots.release("other")
			wf.advance(webhookLease + time.Second)
			wf.drain(t)
			if n := sentCount(wf, j.EventID); n != 1 {
				t.Fatalf("the delivery was sent %d times in all, want 1", n)
			}
		})
	}
}

// A lane granted its slot well inside its lease sends as before.
func TestWorkerLaneWithLeaseLeftSends(t *testing.T) {
	t.Parallel()
	wf, j, free, res := leaseFixture(t, webhookLease/2)
	free()
	select {
	case <-res:
	case <-time.After(5 * time.Second):
		t.Fatal("the attempt did not end")
	}
	if n := sentCount(wf, j.EventID); n != 1 {
		t.Fatalf("the delivery was sent %d times, want 1", n)
	}
}
