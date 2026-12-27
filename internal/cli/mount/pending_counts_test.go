// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import "testing"

func pendingFS(t *testing.T, o Options) *FS {
	t.Helper()
	o.CacheDir = t.TempDir()
	o.Identity = "pending-counts"
	f, err := New(newFake(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func TestPendingCountsMatchPending(t *testing.T) {
	f := pendingFS(t, Options{})
	f.mu.Lock()
	f.spools[1] = &spoolEntry{spoolRecord: spoolRecord{Ino: 1, Name: "plain", State: "queued"}}
	f.spools[2] = &spoolEntry{spoolRecord: spoolRecord{Ino: 2, Name: "blocked", State: "queued", RetryBlocked: true}}
	f.spools[3] = &spoolEntry{spoolRecord: spoolRecord{Ino: 3, Name: "same", State: "writing", Unchanged: true}}
	f.spools[4] = &spoolEntry{spoolRecord: spoolRecord{Ino: 4, Name: "same-blocked", State: "queued", Unchanged: true, RetryBlocked: true}}
	f.mu.Unlock()
	wantBlocked := 0
	list := f.Pending()
	for _, w := range list {
		if w.RetryBlocked {
			wantBlocked++
		}
	}
	pending, blocked := f.PendingCounts()
	if pending != len(list) || blocked != wantBlocked {
		t.Fatalf("PendingCounts = (%d, %d), Pending gives (%d, %d)", pending, blocked, len(list), wantBlocked)
	}
	if pending != 2 || blocked != 1 {
		t.Fatalf("PendingCounts = (%d, %d), want (2, 1): unchanged spools must not count", pending, blocked)
	}
}

func TestPendingPathDeepTree(t *testing.T) {
	for _, tc := range []struct {
		name   string
		folder string
		want   string
	}{
		{"space root", "", "Space/a/b/c/f.txt"},
		{"single folder", "fld_x", "a/b/c/f.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := pendingFS(t, Options{})
			f.mu.Lock()
			f.o.Folder = tc.folder // a single-folder mount names no space
			f.spaces["fld_x"] = &space{key: "fld_x", name: "Space"}
			f.recs[10] = &nodeRec{ino: 10, space: "fld_x", node: "n1", name: "a", parent: "fld_x"}
			f.recs[11] = &nodeRec{ino: 11, space: "fld_x", node: "n2", name: "b", parent: "n1"}
			f.recs[12] = &nodeRec{ino: 12, space: "fld_x", node: "n3", name: "c", parent: "n2"}
			f.recs[13] = &nodeRec{ino: 13, space: "fld_x", node: "", name: "decoy", parent: "n3"}
			f.spools[1] = &spoolEntry{spoolRecord: spoolRecord{Ino: 1, Folder: "fld_x", ParentRoute: "n3", Name: "f.txt", State: "queued"}}
			f.spools[2] = &spoolEntry{spoolRecord: spoolRecord{Ino: 2, Folder: "fld_x", ParentRoute: "missing", Name: "g.txt", State: "queued"}}
			f.mu.Unlock()
			got := map[string]bool{}
			for _, w := range f.Pending() {
				got[w.Path] = true
			}
			missing := "g.txt"
			if tc.folder == "" {
				missing = "Space/g.txt"
			}
			if len(got) != 2 || !got[tc.want] || !got[missing] {
				t.Fatalf("paths = %v, want %q and %q", got, tc.want, missing)
			}
		})
	}
}
