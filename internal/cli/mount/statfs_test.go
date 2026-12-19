// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"testing"
	"time"
)

func statIdle(f *FS) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.statBusy
}

// TestStatfsRefusedShowsFixedNumbers: a refused quota route still answers, with large fixed numbers, and no error.
func TestStatfsRefusedShowsFixedNumbers(t *testing.T) {
	api := newFake()
	api.usageErr = ErrForbidden
	clock := newFakeClock()
	f := testFS(t, api, Options{Now: clock.Now})
	total, free := f.Statfs()
	if total != statFixedTotal || free != statFixedTotal {
		t.Fatalf("Statfs = %d, %d; want the fixed numbers", total, free)
	}
	waitUntil(t, "the refused quota read to finish", func() bool { return api.usageCount() == 1 && statIdle(f) })
	if total, free := f.Statfs(); total != statFixedTotal || free != statFixedTotal {
		t.Fatalf("Statfs after the refusal = %d, %d; want the fixed numbers", total, free)
	}
	if n := api.usageCount(); n != 1 {
		t.Fatalf("the quota route was read %d times; want one", n)
	}
	clock.Advance(59 * time.Minute)
	f.Statfs()
	if n := api.usageCount(); n != 1 {
		t.Fatalf("the refused quota route was read again before an hour (%d calls)", n)
	}
	clock.Advance(time.Minute)
	f.Statfs()
	waitUntil(t, "the quota retry after an hour", func() bool { return api.usageCount() == 2 && statIdle(f) })
}

// TestStatfsSlowRouteIsNotWaitedFor: a quota route that never answers does not hold statfs.
func TestStatfsSlowRouteIsNotWaitedFor(t *testing.T) {
	api := newFake()
	release := make(chan struct{})
	api.usageFn = func(ctx context.Context) (Usage, error) {
		select {
		case <-release:
			return Usage{Limited: true, Total: 1 << 20, Free: 1 << 19}, nil
		case <-ctx.Done():
			return Usage{}, ctx.Err()
		}
	}
	f := testFS(t, api, Options{MetaTimeout: 100 * time.Millisecond})
	start := time.Now()
	f.Statfs()
	if d := time.Since(start); d > f.o.MetaTimeout {
		t.Fatalf("Statfs took %v, longer than MetaTimeout", d)
	}
	waitUntil(t, "the slow quota read to time out", func() bool { return api.usageCount() == 1 && statIdle(f) })
	if total, _ := f.Statfs(); total != statFixedTotal {
		t.Fatalf("Statfs after the timeout = %d; want the fixed number", total)
	}
	close(release)
}

// TestStatfsCachesForAMinute: a known value is served, and the quota is read again only after a minute.
func TestStatfsCachesForAMinute(t *testing.T) {
	api := newFake()
	api.usageFn = func(ctx context.Context) (Usage, error) {
		return Usage{Limited: true, Total: 1000, Free: 400}, nil
	}
	clock := newFakeClock()
	f, err := New(api, Options{CacheDir: t.TempDir(), Identity: "statfs-test", CacheMax: 10 << 20,
		Now: clock.Now, Sleep: clock.Sleep, MetaTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	f.Statfs()
	waitUntil(t, "the first quota read", func() bool { return api.usageCount() == 1 && statIdle(f) })
	waitUntil(t, "the cached quota", func() bool {
		total, free := f.Statfs()
		return total == 1000 && free == 400
	})
	if n := api.usageCount(); n != 1 {
		t.Fatalf("a second statfs within the minute read the route again (%d calls)", n)
	}
	clock.Advance(61 * time.Second)
	f.Statfs()
	waitUntil(t, "the second quota read", func() bool { return api.usageCount() == 2 })
}
