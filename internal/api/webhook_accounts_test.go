// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/webhook"
)

// gatedReceiver answers a path under /a only after the test releases it or hold has passed, and every other path at once. It counts the
// sends in flight and the sends answered, per path.
type gatedReceiver struct {
	wf      *workerFixture
	mu      sync.Mutex
	release chan struct{}
	hold    time.Duration
	inA     int
	maxA    int
	started map[string]time.Time
	counts  map[string]int
}

func newGatedReceiver(t *testing.T, wf *workerFixture) *gatedReceiver {
	t.Helper()
	g := &gatedReceiver{wf: wf, hold: time.Second, release: make(chan struct{}), started: map[string]time.Time{}, counts: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		isA := strings.HasPrefix(r.URL.Path, "/a")
		g.mu.Lock()
		if _, ok := g.started[r.URL.Path]; !ok {
			g.started[r.URL.Path] = time.Now()
		}
		g.counts[r.URL.Path]++
		if isA {
			g.inA++
			if g.inA > g.maxA {
				g.maxA = g.inA
			}
		}
		g.mu.Unlock()
		if isA {
			select {
			case <-g.release:
			case <-time.After(g.hold):
			case <-r.Context().Done():
			}
			g.mu.Lock()
			g.inA--
			g.mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	// Registered after the server, so it runs first: blocked handlers return before the server closes.
	t.Cleanup(srv.Close)
	t.Cleanup(g.open)
	g.wf.rc.srv = srv
	return g
}

// open lets every blocked send answer. It is safe to call twice.
func (g *gatedReceiver) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

func (g *gatedReceiver) startedAt(path string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.started[path]
	return at, ok
}

// waitFor polls until cond is true, or fails the test after d.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// slowAccountFixture sets up account A with n endpoints (paths /a0...), each owed one delivery, and a second account
// whose queueB function emits an event for its one endpoint (/b). The test calls queueB when it wants B's delivery to
// arrive.
func slowAccountFixture(t *testing.T, n int) (*workerFixture, *gatedReceiver, func()) {
	t.Helper()
	wf := newWorkerFixture(t)
	g := newGatedReceiver(t, wf)
	for i := 0; i < n; i++ {
		wf.create(t, map[string]any{"url": wf.url("/a" + strconv.Itoa(i)), "events": []string{"file.created"}})
	}
	wf.emit(t, "slow")
	other, key := newAccount(t, wf.s, adminKey(t, wf.s), "Beta")
	rec := call(t, wf.s, "POST", "/api/v1/accounts/"+other.ID+"/webhooks", key,
		map[string]any{"url": wf.url("/b"), "events": []string{"file.created"}})
	wantStatus(t, rec, 201)
	queueB := func() {
		if err := wf.s.store.Write(context.Background(), func(tx *store.Tx) error {
			return tx.EmitEvent(context.Background(), other.ID, "file.created", wf.now(),
				webhook.File{ID: "nod_b", FolderID: "fld_x", Kind: "file", Size: 3, Name: "b", ParentID: "fld_x"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	return wf, g, queueB
}

// runWorker runs the server's worker until the test ends.
func runWorker(t *testing.T, wf *workerFixture) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		wf.s.runWebhooks(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// An account whose receivers are slow does not hold up another account: A's 50 endpoints fill the slots, then B's
// delivery arrives. It is sent when the first of A's sends ends (one tick plus that send), not after A's lanes drain.
func TestWorkerSlowReceiversOfOneAccountDoNotHoldUpAnother(t *testing.T) {
	t.Parallel()
	wf, g, queueB := slowAccountFixture(t, 50)
	runWorker(t, wf)
	// A's sends fill the slots first; B's delivery is queued after that.
	waitFor(t, 8*time.Second, "A to fill the send slots", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.inA >= webhookSendSlots
	})
	start := time.Now()
	queueB()
	var at time.Time
	waitFor(t, 8*time.Second, "account B's delivery to be sent while A is blocked", func() bool {
		var ok bool
		at, ok = g.startedAt("/b")
		return ok
	})
	// One tick to claim, and the first of A's sends to end and free a slot.
	if waited := at.Sub(start); waited > g.hold+2*webhookTick+500*time.Millisecond {
		t.Fatalf("B's delivery started %v after it was queued, want within a tick plus one of A's sends", waited)
	}
	g.mu.Lock()
	sentA := len(g.counts) - 1 // paths seen so far, B's included
	g.mu.Unlock()
	if sentA >= 50 {
		t.Fatal("every send of A had started when B was sent, the test shows nothing")
	}
}

// With no other account waiting, an account may use every slot; once another account queues, a freed slot goes to it,
// not to the account that already has webhookAccountSlots sends in flight, and sends already in flight are not cut.
func TestSlotGateFreedSlotGoesToTheWaitingAccount(t *testing.T) {
	t.Parallel()
	g := newSlotGate(webhookSendSlots, webhookAccountSlots)
	ctx := context.Background()
	for i := 0; i < webhookSendSlots; i++ {
		if !g.acquire(ctx, "a") {
			t.Fatal("a lone account must reach every slot")
		}
	}
	granted := make(chan string, 4)
	for _, acct := range []string{"a", "b"} {
		go func() {
			if g.acquire(ctx, acct) {
				granted <- acct
			}
		}()
		time.Sleep(50 * time.Millisecond) // a queues first, then b
	}
	g.release("a")
	select {
	case got := <-granted:
		if got != "b" {
			t.Fatalf("the freed slot went to %q, want b", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nobody got the freed slot")
	}
	select {
	case got := <-granted:
		t.Fatalf("a second slot was granted to %q with none free", got)
	case <-time.After(100 * time.Millisecond):
	}
	// b finishes: nobody else waits but a, which may take the slot again.
	g.release("b")
	select {
	case got := <-granted:
		if got != "a" {
			t.Fatalf("got %q, want a", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a did not get the slot once b stopped waiting")
	}
}

// While A's sends are blocked, B is served; after the release every delivery of both accounts is sent exactly once, and A
// never has more sends in flight than the slots.
func TestWorkerSlowAccountDeliversEverythingOnceAfterRelease(t *testing.T) {
	t.Parallel()
	wf, g, queueB := slowAccountFixture(t, 20)
	runWorker(t, wf)
	waitFor(t, 8*time.Second, "A to fill the send slots", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.inA >= webhookSendSlots
	})
	queueB()
	waitFor(t, 8*time.Second, "B to be sent", func() bool { _, ok := g.startedAt("/b"); return ok })
	g.open()
	waitFor(t, 20*time.Second, "every delivery to be sent", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.counts) == 21
	})
	time.Sleep(1500 * time.Millisecond)
	g.mu.Lock()
	defer g.mu.Unlock()
	for path, n := range g.counts {
		if n != 1 {
			t.Errorf("%s was sent %d times, want 1", path, n)
		}
	}
	if g.maxA > webhookSendSlots {
		t.Errorf("A had %d sends in flight, want at most %d", g.maxA, webhookSendSlots)
	}
}

// Two accounts that both have more waiters than the per-account share fill every slot: an account at its share is passed
// over only while a waiter of another account below its share could take the slot instead. A third account holds every
// slot while both queue, then lets them go one by one.
func TestSlotGateTwoBusyAccountsUseEverySlot(t *testing.T) {
	t.Parallel()
	g := newSlotGate(webhookSendSlots, webhookAccountSlots)
	ctx := context.Background()
	for i := 0; i < webhookSendSlots; i++ {
		if !g.acquire(ctx, "z") {
			t.Fatal("z must get every free slot")
		}
	}
	var mu sync.Mutex
	got := map[string]int{}
	for i := 0; i < 8; i++ {
		for _, acct := range []string{"a", "b"} {
			go func() {
				if g.acquire(ctx, acct) {
					mu.Lock()
					got[acct]++
					mu.Unlock()
				}
			}()
			time.Sleep(10 * time.Millisecond) // a and b queue alternately, all waiting
		}
	}
	for i := 0; i < webhookSendSlots; i++ {
		g.release("z")
	}
	waitFor(t, 2*time.Second, "the slots to fill", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got["a"]+got["b"] == webhookSendSlots
	})
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if got["a"]+got["b"] != webhookSendSlots {
		t.Fatalf("granted %v, want %d slots in use", got, webhookSendSlots)
	}
	for acct, n := range got {
		if n > webhookSendSlots-webhookAccountSlots {
			t.Fatalf("account %s holds %d slots while the other waits below its share", acct, n)
		}
	}
}
