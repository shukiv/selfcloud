// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/engine"
)

const lifecycleMountID = "0123456789ab"

func noHTTP(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }

func TestRemoveRefusesWhileFilesWait(t *testing.T) {
	mounts, auth, _, _ := setupLifecycle(t, false, noHTTP)
	eng := mounts.engine.(*countingEngine)
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	if err := mounts.Mount(lifecycleMountID); err != nil {
		t.Fatal(err)
	}
	eng.spooled = 2
	err := mounts.Remove(lifecycleMountID)
	if err == nil || err.Error() != "pendingUploads:2" {
		t.Fatalf("Remove error = %v, want pendingUploads:2", err)
	}
	if len(mounts.List()) != 1 {
		t.Fatal("mount left the config")
	}
	if !mounts.States()[lifecycleMountID].Mounted || eng.stops != 0 {
		t.Fatalf("mount was stopped: stops=%d", eng.stops)
	}
}

func TestRemoveRefusesWhenAFileLandsDuringUnmount(t *testing.T) {
	mounts, auth, _, _ := setupLifecycle(t, false, noHTTP)
	eng := mounts.engine.(*countingEngine)
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	if err := mounts.Mount(lifecycleMountID); err != nil {
		t.Fatal(err)
	}
	eng.spooledSeq = []int{0, 1}
	err := mounts.Remove(lifecycleMountID)
	if err == nil || err.Error() != "pendingUploads:1" {
		t.Fatalf("Remove error = %v, want pendingUploads:1", err)
	}
	if len(mounts.List()) != 1 {
		t.Fatal("mount left the config")
	}
	if eng.stops != 1 {
		t.Fatalf("stops = %d, want 1", eng.stops)
	}
}

func TestRemoveWithoutWaitingFilesRemoves(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	if err := mounts.Remove(lifecycleMountID); err != nil {
		t.Fatal(err)
	}
	if len(mounts.List()) != 0 {
		t.Fatal("mount still in the config")
	}
}

func TestRemoveReturnsSpooledError(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	eng := mounts.engine.(*countingEngine)
	boom := errors.New("disk gone")
	eng.spooledErr = boom
	if err := mounts.Remove(lifecycleMountID); !errors.Is(err, boom) {
		t.Fatalf("Remove error = %v, want %v", err, boom)
	}
	if len(mounts.List()) != 1 {
		t.Fatal("config changed")
	}
}

type pendingRunning struct {
	mu               sync.Mutex
	st               engine.State
	states, summarys int
}

func (r *pendingRunning) Stop(context.Context) error { return nil }
func (r *pendingRunning) State() engine.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states++
	return r.st
}
func (r *pendingRunning) Summary() engine.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.summarys++
	st := r.st
	st.Files = nil
	return st
}
func (r *pendingRunning) calls() (states, summarys int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.states, r.summarys
}
func (r *pendingRunning) set(st engine.State) { r.mu.Lock(); r.st = st; r.mu.Unlock() }

func TestPendingTotalSumsRunningMounts(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	mounts.running["a"] = &pendingRunning{st: engine.State{Mounted: true, Pending: 2}}
	mounts.running["b"] = &pendingRunning{st: engine.State{Mounted: true, Pending: 3, Blocked: 1}}
	if got := mounts.PendingTotal(); got != 5 {
		t.Fatalf("PendingTotal = %d, want 5", got)
	}
}

func TestWatcherEmitsOnlyOnChange(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	run := &pendingRunning{st: engine.State{Mounted: true}}
	mounts.running["a"] = run
	emitted := make(chan string, 10)
	mounts.emit = func(name string, _ any) { emitted <- name }
	tick := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { mounts.watchPending(ctx, tick); close(done) }()
	step := func() { tick <- time.Time{}; tick <- time.Time{} } // second send returns only after the first tick was handled
	step()
	select {
	case <-emitted:
		t.Fatal("emitted with nothing changed")
	default:
	}
	run.set(engine.State{Mounted: true, Pending: 1})
	step()
	select {
	case name := <-emitted:
		if name != "mounts" {
			t.Fatalf("event %q", name)
		}
	default:
		t.Fatal("no event after the pending count changed")
	}
	step()
	select {
	case <-emitted:
		t.Fatal("emitted again on an unchanged tick")
	default:
	}
	run.set(engine.State{Mounted: true, Pending: 1, Notes: []string{"conflict copy made"}})
	step()
	select {
	case <-emitted:
	default:
		t.Fatal("no event after a new note")
	}
	cancel()
	<-done
}

func TestWatcherBuildsNoPathsOnUnchangedTick(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	run := &pendingRunning{st: engine.State{Mounted: true}}
	mounts.running["a"] = run
	emitted := make(chan string, 10)
	mounts.emit = func(name string, _ any) { emitted <- name }
	tick := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { mounts.watchPending(ctx, tick); close(done) }()
	step := func() { tick <- time.Time{}; tick <- time.Time{} } // second send returns only after the first tick was handled
	step()
	step()
	if states, summarys := run.calls(); states != 0 || summarys < 3 {
		t.Fatalf("unchanged ticks: State() called %d times (want 0), Summary() %d times", states, summarys)
	}
	if len(emitted) != 0 {
		t.Fatal("emitted with nothing changed")
	}
	run.set(engine.State{Mounted: true, Pending: 1})
	step()
	if len(emitted) != 1 {
		t.Fatalf("emits after a change = %d, want 1", len(emitted))
	}
	if states, _ := run.calls(); states != 1 {
		t.Fatalf("State() called %d times after one change, want 1", states)
	}
	cancel()
	<-done
}

func TestWatcherEmitsWhenOnlyANoteChanges(t *testing.T) {
	mounts, _, _, _ := setupLifecycle(t, false, noHTTP)
	run := &pendingRunning{st: engine.State{Mounted: true, Pending: 2, Notes: []string{"first"}}}
	mounts.running["a"] = run
	emitted := make(chan string, 10)
	mounts.emit = func(name string, _ any) { emitted <- name }
	tick := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { mounts.watchPending(ctx, tick); close(done) }()
	step := func() { tick <- time.Time{}; tick <- time.Time{} }
	step()
	if len(emitted) != 0 {
		t.Fatal("emitted with nothing changed")
	}
	run.set(engine.State{Mounted: true, Pending: 2, Notes: []string{"first", "conflict copy made"}})
	step()
	if len(emitted) != 1 {
		t.Fatalf("emits after a new note = %d, want 1", len(emitted))
	}
	step()
	if len(emitted) != 1 {
		t.Fatalf("emits after an unchanged tick = %d, want still 1", len(emitted))
	}
	cancel()
	<-done
}
