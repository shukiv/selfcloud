// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// waitUntil fails the test when cond does not hold within pollLimit.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(pollLimit)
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.Run(ctx)
		close(done)
	}()
	rootEntries(t, f, inoRoot)
	<-holding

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

// TestFeedChangeDropsListing: after the initial cursor relist, a change under a directory makes the next
// Readdir read it again.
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
	runMount(t, f)
	rootEntries(t, f, inoRoot)
	waitUntil(t, "the initial cursor to be accepted", func() bool { return calls.Load() > 0 })
	rootEntries(t, f, inoRoot)
	n := api.calls(folder.ID)
	close(release)
	if n != 1 && n != 2 {
		t.Fatalf("Children called %d times before the change, want 1 or 2", n)
	}
	key := dirKey{space: folder.ID, parent: folder.ID}
	waitUntil(t, "the changed listing to be dropped", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.dirs[key]
		return !ok
	})
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != n+1 {
		t.Fatalf("Children called %d times after the change, want %d", got, n+1)
	}
}

func TestFeedInitialCursorDropsListingBuiltWhileStarting(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	old := fileNode("old.txt", 1)
	old.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{old}
	starting := make(chan struct{})
	release := make(chan struct{})
	started := make(chan struct{})
	api.startFn = func(ctx context.Context, _ string) (string, error) {
		close(starting)
		select {
		case <-release:
			return "c0", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		close(started)
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	f := testFS(t, api, Options{})
	runMount(t, f)
	root := rootEntries(t, f, inoRoot)
	space := root[personalFolderName].Attr.Ino
	select {
	case <-starting:
	case <-time.After(2 * time.Second):
		t.Fatal("ChangesStart did not block after Run started the feed")
	}
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatalf("Readdir errno %v", errno)
	}
	if got := api.calls(folder.ID); got != 1 {
		t.Fatalf("Children called %d times before the cursor, want 1", got)
	}
	newFile := fileNode("new.txt", 2)
	newFile.ParentID = folder.RootNodeID
	api.mu.Lock()
	api.children[folder.ID] = []Node{newFile}
	api.mu.Unlock()
	close(release)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("feed did not start after ChangesStart returned")
	}
	if _, errno := f.Lookup(context.Background(), space, "new.txt"); errno != 0 {
		t.Fatalf("Lookup new listing errno = %v", errno)
	}
	if got := api.calls(folder.ID); got != 2 {
		t.Fatalf("Children called %d times, want 2 after the initial cursor", got)
	}
	if _, errno := f.Lookup(context.Background(), space, "old.txt"); errno != syscall.ENOENT {
		t.Fatalf("old listing survived initial cursor, errno = %v", errno)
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
			var noted lockedBuffer
			f := testFS(t, api, Options{Folder: folder.ID, Notes: &noted})
			runMount(t, f)
			rootEntries(t, f, inoRoot)
			waitUntil(t, "the initial cursor to be accepted", func() bool { return calls.Load() > 0 })
			rootEntries(t, f, inoRoot)
			n := api.calls(folder.ID)
			close(release)
			if n != 1 && n != 2 {
				t.Fatalf("Children called %d times before the reset, want 1 or 2", n)
			}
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
			waitUntil(t, "the new cursor to be accepted", func() bool { return calls.Load() > 1 })
			rootEntries(t, f, inoRoot)
			if got := api.calls(folder.ID); got != n+1 {
				t.Fatalf("Children called %d times after the reset, want %d", got, n+1)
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
	runMount(t, f)

	root := rootEntries(t, f, inoRoot)
	waitUntil(t, "the initial cursor to be accepted", func() bool { return calls.Load() > 0 })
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
	runMount(t, f)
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

// TestSilentFeedFallsBackToShortTTL: once a space's feed has been silent past 2*(FeedWait+5) s, its listings are
// only trusted for ShortTTL. After absorbing the initial cursor relist, a re-read after 61 seconds of silence
// makes one more Children call.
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
	runMount(t, f)

	rootEntries(t, f, inoRoot)
	waitUntil(t, "the feed's first healthy answer", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		sp := f.spaces[folder.ID]
		return sp != nil && !sp.lastOK.IsZero()
	})
	rootEntries(t, f, inoRoot)
	n := api.calls(folder.ID)
	if n != 1 && n != 2 {
		t.Fatalf("Children called %d times before the silence, want 1 or 2", n)
	}

	clock.Advance(61 * time.Second)
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != n+1 {
		t.Fatalf("Children called %d times after the silence, want %d", got, n+1)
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
	runMount(t, f)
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
	runMount(t, f)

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
		return sp != nil && sp.gen > 1
	})
	waitUntil(t, "the feed to restart from a fresh cursor", func() bool { return feedCalls.Load() > 1 })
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

// TestListTTLWithAHealthyFeed: while a space's feed answers, its listings are trusted for ListTTL. After
// absorbing the initial cursor relist, a re-read thirty seconds later makes no Children call even though ShortTTL
// has passed.
func TestListTTLWithAHealthyFeed(t *testing.T) {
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
	f := testFS(t, api, Options{Folder: folder.ID, Now: clock.Now, Sleep: clock.Sleep,
		ListTTL: 5 * time.Minute, ShortTTL: 10 * time.Second})
	runMount(t, f)
	rootEntries(t, f, inoRoot)
	waitUntil(t, "the feed's first healthy answer", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		sp := f.spaces[folder.ID]
		return sp != nil && !sp.lastOK.IsZero()
	})
	rootEntries(t, f, inoRoot)
	n := api.calls(folder.ID)
	if n != 1 && n != 2 {
		t.Fatalf("Children called %d times before ListTTL re-read, want 1 or 2", n)
	}
	clock.Advance(30 * time.Second)
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != n {
		t.Fatalf("Children called %d times after %d before ListTTL re-read, a re-read inside ListTTL made a Children call", got, n)
	}
}

// TestUnknownParentChangesDropNothing: a thousand changes under a folder that was never listed leave the cached
// listings and the space's generation alone.
func TestUnknownParentChangesDropNothing(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.txt", 1)
	file.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{file}
	f := testFS(t, api, Options{Folder: folder.ID})
	runMount(t, f)
	rootEntries(t, f, inoRoot)

	f.mu.Lock()
	sp := f.spaces[folder.ID]
	f.mu.Unlock()
	unknown := id.New("nod")
	feed := Feed{}
	for i := 0; i < 1000; i++ {
		n := Node{ID: id.New("nod"), ParentID: unknown, Name: "u.txt", Kind: "file", ETag: `"v1"`, Size: 1}
		feed.Changes = append(feed.Changes, Change{NodeID: n.ID, Node: &n})
	}
	f.applyFeed(sp, feed)

	f.mu.Lock()
	_, still := f.dirs[dirKey{space: folder.ID, parent: folder.ID}]
	gen := sp.gen
	f.mu.Unlock()
	if !still {
		t.Fatal("a change under an unlisted parent dropped the listing")
	}
	if gen != 0 {
		t.Fatalf("the space's generation is %d, want 0", gen)
	}
	rootEntries(t, f, inoRoot)
	if got := api.calls(folder.ID); got != 1 {
		t.Fatalf("Children called %d times, want the cached listing", got)
	}
}

// TestManyGenBumpsServeTheListingUncached: a listing that kept changing during every attempt is returned once, not
// kept, and not turned into EIO.
func TestManyGenBumpsServeTheListingUncached(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	file := fileNode("a.txt", 1)
	file.ParentID = folder.RootNodeID

	var f *FS
	var calls atomic.Int32
	api.childrenFn = func(ctx context.Context, parent string) ([]Node, error) {
		if calls.Add(1) <= 3 {
			f.mu.Lock()
			f.spaces[folder.ID].gen++
			f.mu.Unlock()
		}
		return []Node{file}, nil
	}
	f = testFS(t, api, Options{Folder: folder.ID})

	entries, errno := f.Readdir(context.Background(), inoRoot)
	if errno != 0 {
		t.Fatalf("Readdir errno %v, want the fetched listing", errno)
	}
	if len(entries) != 1 || entries[0].Name != "a.txt" {
		t.Fatalf("entries %+v, want a.txt", entries)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("Children called %d times, want 3", got)
	}
	f.mu.Lock()
	_, cached := f.dirs[dirKey{space: folder.ID, parent: folder.ID}]
	f.mu.Unlock()
	if cached {
		t.Fatal("the listing was cached although the space kept changing")
	}
}

// TestFeedsOnlyWhileRunIsLive: a listing before Run or after Run returns starts no feed; only Run's live context does.
func TestFeedsOnlyWhileRunIsLive(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	api.children[folder.ID] = []Node{}
	var starts atomic.Int32
	api.startFn = func(context.Context, string) (string, error) {
		starts.Add(1)
		return "c0", nil
	}
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	clock := newFakeClock()
	f := testFS(t, api, Options{Folder: folder.ID, Now: clock.Now, Sleep: clock.Sleep})

	rootEntries(t, f, inoRoot)
	if got := starts.Load(); got != 0 {
		t.Fatalf("a feed started before Run (%d starts)", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.Run(ctx)
		close(done)
	}()
	waitUntil(t, "the feed to start under Run", func() bool { return starts.Load() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}

	clock.Advance(11 * time.Second)
	rootEntries(t, f, inoRoot)
	time.Sleep(20 * time.Millisecond)
	if got := starts.Load(); got != 1 {
		t.Fatalf("a feed restarted after Run returned (%d starts)", got)
	}
}

func TestFeedRestartDropsListingBuiltDuringBackoff(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	old := fileNode("old.txt", 1)
	old.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{old}
	var starts atomic.Int32
	api.startFn = func(context.Context, string) (string, error) {
		if starts.Add(1) == 1 {
			return "initial", nil
		}
		return "restarted", nil
	}
	var changes atomic.Int32
	api.changesFn = func(ctx context.Context, _, _ string, _ int) (Feed, error) {
		if changes.Add(1) == 1 {
			return Feed{}, errors.New("feed stopped")
		}
		<-ctx.Done()
		return Feed{}, ctx.Err()
	}
	backoff := make(chan struct{})
	release := make(chan struct{})
	sleep := func(ctx context.Context, _ time.Duration) error {
		select {
		case <-backoff:
		default:
			close(backoff)
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f := testFS(t, api, Options{Folder: folder.ID, Sleep: sleep})
	runMount(t, f)
	space := uint64(inoRoot)
	// A failed first listing starts the feed and caches nothing. Once the feed sits in its backoff its
	// resets are done, so the next listing is built during the backoff, by exactly one call.
	api.mu.Lock()
	api.childrenErr[folder.ID] = errors.New("listing unavailable")
	api.mu.Unlock()
	if _, errno := f.Readdir(context.Background(), space); errno == 0 {
		t.Fatal("Readdir succeeded while the listing failed")
	}
	select {
	case <-backoff:
	case <-time.After(2 * time.Second):
		t.Fatal("feed did not enter backoff")
	}
	api.mu.Lock()
	delete(api.childrenErr, folder.ID)
	api.mu.Unlock()
	callsBase := api.calls(folder.ID)
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatal(errno)
	}
	if got := api.calls(folder.ID); got != callsBase+1 {
		t.Fatalf("Children called %d times for the backoff listing, want %d", got, callsBase+1)
	}
	if _, errno := f.Lookup(context.Background(), space, "old.txt"); errno != 0 {
		t.Fatal(errno)
	}
	newFile := fileNode("new.txt", 2)
	newFile.ParentID = folder.RootNodeID
	api.mu.Lock()
	api.children[folder.ID] = []Node{newFile}
	api.mu.Unlock()
	spaceGen := func() uint64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.spaces[folder.ID].gen
	}
	genBefore := spaceGen()
	close(release)
	waitUntil(t, "feed restart", func() bool { return starts.Load() >= 2 })
	waitUntil(t, "restart listing invalidation", func() bool { return spaceGen() > genBefore })
	callsBefore := api.calls(folder.ID)
	if _, errno := f.Lookup(context.Background(), space, "new.txt"); errno != 0 {
		t.Fatalf("Lookup after restart errno = %v", errno)
	}
	if _, errno := f.Lookup(context.Background(), space, "old.txt"); errno != syscall.ENOENT {
		t.Fatalf("old listing survived restart, errno = %v", errno)
	}
	if got := api.calls(folder.ID); got != callsBefore+1 {
		t.Fatalf("Children called %d times across the restart Lookup, want %d (one rebuilt listing)", got, callsBefore+1)
	}
	f.Close()
}

func TestFeedChangePreservesPendingSpoolSize(t *testing.T) {
	api := newFake()
	folder := personalFolder()
	api.folders = []Folder{folder}
	node := fileNode("edited.txt", 3)
	node.ParentID = folder.RootNodeID
	api.children[folder.ID] = []Node{node}
	f := testFS(t, api, Options{Folder: folder.ID, SpoolQuiet: time.Hour, Sleep: blockSpoolUploadUntilClose, FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	defer f.Close()
	space := uint64(inoRoot)
	rootEntries(t, f, space)
	if _, errno := f.Readdir(context.Background(), space); errno != 0 {
		t.Fatal(errno)
	}
	attr, errno := f.Lookup(context.Background(), space, node.Name)
	if errno != 0 {
		t.Fatal(errno)
	}
	writeHandle, errno := f.OpenWrite(context.Background(), attr.Ino, true)
	if errno != 0 {
		t.Fatal(errno)
	}
	const spoolSize = 11
	if _, errno = f.Write(writeHandle, 0, []byte("pending-data"[:spoolSize])); errno != 0 {
		t.Fatal(errno)
	}
	if errno = f.Release(writeHandle); errno != 0 {
		t.Fatal(errno)
	}
	changed := node
	changed.Size = 2
	api.mu.Lock()
	api.children[folder.ID] = []Node{changed}
	api.mu.Unlock()
	f.mu.Lock()
	sp := f.spaces[folder.ID]
	f.mu.Unlock()
	if f.applyFeed(sp, Feed{Changes: []Change{{NodeID: node.ID, Node: &changed}}}) {
		t.Fatal("ordinary size change requested a relist")
	}
	updated, errno := f.Lookup(context.Background(), space, node.Name)
	if errno != 0 || updated.Size != spoolSize {
		t.Fatalf("Lookup size = %d, %v; want %d", updated.Size, errno, spoolSize)
	}
	got, errno := f.Getattr(context.Background(), attr.Ino)
	if errno != 0 || got.Size != spoolSize {
		t.Fatalf("Getattr size = %d, %v; want %d", got.Size, errno, spoolSize)
	}
}
