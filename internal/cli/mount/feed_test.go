// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// waitUntil fails the test when cond does not hold within a short time.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestRunStopsFeedsWhenContextEnds: Run returns when its context ends, and the space feeds stop with it.
func TestRunStopsFeedsWhenContextEnds(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{}
	holding := make(chan struct{})
	stopped := make(chan struct{})
	var held, once sync.Once
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		held.Do(func() { close(holding) })
		<-ctx.Done()
		once.Do(func() { close(stopped) })
		return Feed{}, ctx.Err()
	}
	f := testFS(t, api, Options{Folder: folder.ID})
	rootEntries(t, f, inoRoot)
	<-holding

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed did not stop when Run's context ended")
	}
}

// TestFeedChangeDropsListing: a change under a directory makes the next Readdir read it again.
func TestFeedChangeDropsListing(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.txt", 4)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}
	release := make(chan struct{})
	var calls atomic.Int32
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		if calls.Add(1) == 1 {
			<-release
			updated := file
			updated.Size = 8
			return Feed{Changes: []Change{{NodeID: file.ID, Node: &updated}}, Cursor: "c1"}, nil
		}
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	f := testFS(t, api, Options{Folder: folder.ID})
	rootEntries(t, f, inoRoot)
	close(release)
	key := dirKey{space: folder.ID, parent: folder.ID}
	waitUntil(t, "the changed listing to be dropped", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.dirs[key]
		return !ok
	})
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != 2 {
		t.Fatalf("Children called %d times, want 2", got)
	}
}

// TestFeedResetRestarts: a relist, a gone cursor and any other error all drop the space's listings, note it, and read
// the space again on the next access.
func TestFeedResetRestarts(t *testing.T) {
	cases := []struct {
		name string
		feed func() (Feed, error)
	}{
		{"gone", func() (Feed, error) { return Feed{}, ErrGone }},
		{"error", func() (Feed, error) { return Feed{}, errors.New("the connection dropped") }},
		{"relist", func() (Feed, error) { return Feed{Changes: []Change{{Relist: true}}, Cursor: "c1"}, nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFake()
			folder := personalFolder()
			api.folders = []Folder{folder}
			file := fileNode("a.txt", 1)
			file.ParentID = folder.RootNodeID
			api.children[folder.ID] = []Node{file}
			release := make(chan struct{})
			var calls atomic.Int32
			api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
			api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
				if calls.Add(1) == 1 {
					<-release
					return tc.feed()
				}
				<-ctx.Done()
				return Feed{}, ctx.Err()
			}
			var noted bytes.Buffer
			f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})
			rootEntries(t, f, inoRoot)
			close(release)
			key := dirKey{space: folder.ID, parent: folder.ID}
			waitUntil(t, "the reset to drop the listing", func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				_, ok := f.dirs[key]
				return !ok
			})
			waitUntil(t, "the reset note", func() bool {
				return strings.Contains(noted.String(), "restarted")
			})
			rootEntries(t, f, inoRoot)
			if got := api.calls(folder.ID); got != 2 {
				t.Fatalf("Children called %d times, want 2", got)
			}
		})
	}
}

// TestRetryAfterAppliesAndKeepsOtherListings: a refused wait is a healthy answer. Its changes are applied, only the
// touched listing is dropped, the feed waits as asked, and other listings stay cached.
func TestRetryAfterAppliesAndKeepsOtherListings(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	dirA := dirNode("A", folder.RootNodeID)
	dirB := dirNode("B", folder.RootNodeID)
	api.children[folder.ID] = []Node{dirA, dirB}
	inner := fileNode("moved.txt", 2)
	inner.ParentID = dirA.ID
	api.children[dirA.ID] = []Node{inner}

	release := make(chan struct{})
	var calls atomic.Int32
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		if calls.Add(1) == 1 {
			<-release
			changed := inner
			changed.Size = 9
			return Feed{
				Changes:    []Change{{NodeID: inner.ID, Node: &changed}},
				Cursor:     "c1",
				RetryAfter: 5 * time.Second,
			}, nil
		}
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	clock := newFakeClock()
	f := testFS(t, api, Options{Folder: folder.ID, Now: clock.Now, Sleep: clock.Sleep})

	root := rootEntries(t, f, inoRoot)
	rootEntries(t, f, root["A"].Attr.Ino)
	rootEntries(t, f, root["B"].Attr.Ino)
	close(release)
	keyA := dirKey{space: folder.ID, parent: dirA.ID}
	waitUntil(t, "A's listing to be dropped", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.dirs[keyA]
		return !ok
	})
	waitUntil(t, "the Retry-After wait", func() bool {
		for _, d := range clock.waits() {
			if d == 5*time.Second {
				return true
			}
		}
		return false
	})
	rootEntries(t, f, root["A"].Attr.Ino)
	if got := api.calls(dirA.ID); got != 2 {
		t.Fatalf("A's Children called %d times, want 2", got)
	}
	rootEntries(t, f, root["B"].Attr.Ino)
	if got := api.calls(dirB.ID); got != 1 {
		t.Fatalf("B's Children called %d times, want 1 (its listing should stay)", got)
	}
}

// TestLongPollCap: with six spaces, no more than two feeds hold a wait above zero.
func TestLongPollCap(t *testing.T) {
	api := newFake()
	folders := []Folder{personalFolder()}
	for i := 0; i < 5; i++ {
		folders = append(folders, teamFolder("Team"+string(rune('A'+i))))
	}
	api.folders = folders
	var mu sync.Mutex
	var inFlight, maxInFlight, total int
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _ string, _ string, wait int) (Feed, error) {
		mu.Lock()
		total++
		if wait > 0 {
			inFlight++
			if inFlight > maxInFlight {
				maxInFlight = inFlight
			}
		}
		mu.Unlock()
		<-ctx.Done()
		mu.Lock()
		if wait > 0 {
			inFlight--
		}
		mu.Unlock()
		return Feed{}, ctx.Err()
	}
	f := testFS(t, api, Options{})
	rootEntries(t, f, inoRoot)
	waitUntil(t, "the six feeds to call once each", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return total >= 6
	})
	mu.Lock()
	got := maxInFlight
	mu.Unlock()
	if got > 2 {
		t.Fatalf("%d feeds held a wait above zero, want at most 2", got)
	}
}

// TestSilentFeedFallsBackToShortTTL: once a space's feed has been silent past 2*(FeedWait+5) s, its listings are only
// trusted for ShortTTL, so a plain re-read asks the server again.
func TestSilentFeedFallsBackToShortTTL(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.txt", 1)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}
	var calls atomic.Int32
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		if calls.Add(1) == 1 {
			return Feed{Cursor: "c1"}, nil
		}
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	clock := newFakeClock()
	f := testFS(t, api, Options{Folder: folder.ID, Now: clock.Now, Sleep: clock.Sleep})

	rootEntries(t, f, inoRoot)
	waitUntil(t, "the feed's first healthy answer", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		sp := f.spaces[folder.ID]
		return sp != nil && !sp.lastOK.IsZero()
	})
	if got := api.calls(folder.ID); got != 1 {
		t.Fatalf("Children called %d times, want 1", got)
	}

	clock.Advance(61 * time.Second)
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != 2 {
		t.Fatalf("Children called %d times after the silence, want 2", got)
	}
}

// TestSpaceLeavingStopsFeed: a space that a fresh root listing no longer shows has its feed stopped.
func TestSpaceLeavingStopsFeed(t *testing.T) {
	api := newFake()
	personal := personalFolder()
	team := teamFolder("Team")
	api.folders = []Folder{personal, team}
	teamStopped := make(chan struct{})
	var started atomic.Int32
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, folderID, _ string, _ int) (Feed, error) {
		started.Add(1)
		<-ctx.Done()
		if folderID == team.ID {
			close(teamStopped)
		}
		return Feed{}, ctx.Err()
	}
	clock := newFakeClock()
	f := testFS(t, api, Options{Now: clock.Now, Sleep: clock.Sleep})
	rootEntries(t, f, inoRoot)
	waitUntil(t, "the two feeds to start", func() bool { return started.Load() >= 2 })

	api.mu.Lock()
	api.folders = []Folder{personal}
	api.mu.Unlock()
	clock.Advance(11 * time.Second)
	rootEntries(t, f, inoRoot)
	select {
	case <-teamStopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the team space's feed did not stop")
	}
}

// TestListingAcrossAResetIsNotServed: a listing the server sends while a relist resets the space is thrown away and
// read again, so the caller never sees the page the change has already made stale.
func TestListingAcrossAResetIsNotServed(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	oldFile := fileNode("old.txt", 1)
	oldFile.ParentID = folder.RootNodeID
	newFile := fileNode("new.txt", 2)
	newFile.ParentID = folder.RootNodeID

	entered := make(chan struct{})
	childrenRelease := make(chan struct{})
	feedStarted := make(chan struct{})
	feedRelease := make(chan struct{})
	var childCalls atomic.Int32
	api.childrenFn = func(ctx context.Context, parent string) ([]Node, error) {
		if childCalls.Add(1) == 1 {
			close(entered)
			<-childrenRelease
			return []Node{oldFile}, nil
		}
		return []Node{newFile}, nil
	}
	var feedCalls atomic.Int32
	api.startFn = func(context.Context, string) (string, error) { return "c0", nil }
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		if feedCalls.Add(1) == 1 {
			close(feedStarted)
			<-feedRelease
			return Feed{Changes: []Change{{Relist: true}}, Cursor: "c1"}, nil
		}
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	clock := newFakeClock()
	f := testFS(t, api, Options{Folder: folder.ID, MetaTimeout: 5 * time.Second, Now: clock.Now, Sleep: clock.Sleep})

	type result struct {
		entries []Entry
		errno   syscall.Errno
	}
	done := make(chan result, 1)
	go func() {
		entries, errno := f.Readdir(context.Background(), inoRoot)
		done <- result{entries, errno}
	}()
	<-entered
	<-feedStarted
	close(feedRelease)
	waitUntil(t, "the reset to reach the space", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		sp := f.spaces[folder.ID]
		return sp != nil && sp.gen > 0
	})
	close(childrenRelease)
	got := <-done
	if got.errno != 0 {
		t.Fatal(got.errno)
	}
	if len(got.entries) != 1 || got.entries[0].Name != "new.txt" {
		t.Fatalf("entries = %+v, want the listing read after the reset", got.entries)
	}
	if n := childCalls.Load(); n != 2 {
		t.Fatalf("Children called %d times, want 2", n)
	}
}
