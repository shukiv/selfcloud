// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// pendingFile queues a derived row on a new blob of the fixture's account and writes a temporary file of size bytes for
// it, as a worker does just before Install.
func (f *fixture) pendingFile(size int) (derivedID, tmp string) {
	f.t.Helper()
	bl := f.putBlob(f.acc, []byte(id.New("src")))
	derivedID = id.New("drv")
	err := f.st.Write(f.ctx, func(tx *store.Tx) error {
		_, err := tx.InsertDerivedPending(f.ctx, &store.Derived{ID: derivedID, AccountID: f.acc, BlobID: bl, Kind: convKind,
			Converter: convKey, CreatedAt: time.Now()})
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	tmp, err = f.cache.Files().TmpPath(derivedID)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(f.cache.Files().Root(), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(tmp, make([]byte, size), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return derivedID, tmp
}

// testSHA is a well-formed digest: the table accepts only an empty or a 64-character one.
var testSHA = strings.Repeat("a", 64)

func (f *fixture) install(derivedID, tmp string, size int) installOutcome {
	return f.cache.Install(f.ctx, f.acc, derivedID, tmp, int64(size), testSHA, 0)
}

func (f *fixture) readyTotal() int64 {
	f.t.Helper()
	n, err := f.st.ReadyDerivedBytes(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestConcurrentInstallsNearTheCapAreSoftThenEvictedBack: two installs finishing at once with room for one may both
// pass the check, so the total may pass the cap by the installs in flight; the next install sees it over, evicts, and
// the total ends at or below the cap.
func TestConcurrentInstallsNearTheCapAreSoftThenEvictedBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 8)
	f.cache.maxBytes = 150 // room for one file of 100
	type job struct{ id, tmp string }
	jobs := []job{{}, {}}
	for i := range jobs {
		jobs[i].id, jobs[i].tmp = f.pendingFile(100)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f.install(j.id, j.tmp, 100)
		}()
	}
	close(start)
	wg.Wait()
	// Both may be ready (soft), or one was dropped; never more than the installs in flight over the cap.
	if n := f.readyTotal(); n > 150+100 {
		t.Fatalf("total %d after two concurrent installs, want at most the cap plus one in-flight file (250)", n)
	}
	t.Logf("total after the concurrent pair: %d (cap 150)", f.readyTotal())
	third, tmp := f.pendingFile(100)
	if got := f.install(third, tmp, 100); got != installDone {
		t.Fatalf("the next install: outcome %d, want done after eviction", got)
	}
	if n := f.readyTotal(); n > 150 {
		t.Errorf("total %d after the next install, want at most the cap 150", n)
	}
}

// TestInstallOverTheCapEvictsLeastRecentlyUsedThenCompletes: one install over the cap evicts the oldest ready file, not
// the newer ones, and then completes.
func TestInstallOverTheCapEvictsLeastRecentlyUsedThenCompletes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 8)
	f.cache.maxBytes = 250
	var ids []string
	for range 2 {
		d, tmp := f.pendingFile(100)
		if got := f.install(d, tmp, 100); got != installDone {
			t.Fatalf("setup install: %d", got)
		}
		ids = append(ids, d)
		time.Sleep(10 * time.Millisecond) // last_used_at has millisecond resolution
	}
	d, tmp := f.pendingFile(100)
	if got := f.install(d, tmp, 100); got != installDone {
		t.Fatalf("install over the cap: outcome %d, want done", got)
	}
	if _, err := f.st.DerivedByID(f.ctx, f.acc, ids[0]); err == nil {
		t.Errorf("the least recently used file was kept")
	}
	for _, keep := range []string{ids[1], d} {
		if r, err := f.st.DerivedByID(f.ctx, f.acc, keep); err != nil || r.State != store.DerivedReady {
			t.Errorf("file %s: %+v, %v; want ready", keep, r, err)
		}
	}
	if n := f.readyTotal(); n != 200 {
		t.Errorf("total %d, want 200", n)
	}
}

// TestInstallWriteDoesNotReadTheSum: the budget sum is read before the write, not inside it. A write is held open that
// adds a big ready row, uncommitted. An install started meanwhile reads the committed total (small) and passes; once
// the write commits, the install's own write completes without reading the sum again, so the big row is not evicted.
// A sum read inside the write would see the big row, find the budget over, and evict it. The test waits on the cache's
// budgetRead seam, which Install calls right after its read, so the commit comes only after the read: no timing.
func TestInstallWriteDoesNotReadTheSum(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 8)
	f.cache.maxBytes = 1000
	d, tmp := f.pendingFile(100) // made first: it needs the writer
	bigID := id.New("drv")
	bigBlob := f.putBlob(f.acc, []byte("big"))
	inserted, release, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		held <- f.st.Write(f.ctx, func(tx *store.Tx) error {
			if _, err := tx.InsertDerivedPending(f.ctx, &store.Derived{ID: bigID, AccountID: f.acc, BlobID: bigBlob,
				Kind: convKind, Converter: convKey, CreatedAt: time.Now().Add(-time.Hour)}); err != nil {
				return err
			}
			if _, err := tx.CompleteDerived(f.ctx, f.acc, bigID, 950, testSHA, time.Now().Add(-time.Hour)); err != nil {
				return err
			}
			close(inserted)
			<-release
			return nil
		})
	}()
	select {
	case <-inserted:
	case err := <-held:
		t.Fatalf("the held write ended before it was held: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the held write never started")
	}
	read := make(chan struct{}, 2)
	f.cache.budgetRead = func() { read <- struct{}{} }
	out := make(chan installOutcome, 1)
	go func() { out <- f.install(d, tmp, 100) }()
	select {
	case <-read:
	case got := <-out:
		t.Fatalf("the install finished (%d) without reading the budget before the write", got)
	case <-time.After(30 * time.Second):
		t.Fatal("the install never read the budget before its write")
	}
	select {
	case got := <-out:
		t.Fatalf("the install finished (%d) while the writer was held", got)
	default:
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if got := <-out; got != installDone {
		t.Fatalf("install outcome %d, want done", got)
	}
	if r, err := f.st.DerivedByID(f.ctx, f.acc, bigID); err != nil || r.State != store.DerivedReady {
		t.Errorf("the big row: %+v, %v; the write evicted it, so it read the sum", r, err)
	}
}
