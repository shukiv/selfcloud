// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func (tx *Tx) PurgeNode(ctx context.Context, accountID, id string) (int64, int64, error) {
	files, bytes, _, err := tx.BeginPurge(ctx, accountID, id, "", Now())
	if err != nil {
		return 0, 0, err
	}
	size := 16
	_, err = tx.purgeBatch(ctx, accountID, id, &size, 0)
	return files, bytes, err
}

// The fixture has one indexed original per group of copies. A group size of one
// gives every file its own blob and index rows for the large timing run.
func purgeTreeFixture(t *testing.T, dirs, files, groupSize int) *Store {
	t.Helper()
	s := openTest(t)
	addAccount(t, s, "acc_a")
	addFolder(t, s, "fld_a", "nod_root", 0)
	ctx := context.Background()
	err := s.Write(ctx, func(tx *Tx) error {
		for _, q := range []string{
			`INSERT INTO nodes(id,account_id,folder_id,parent_id,name,name_key,kind,created_at,modified_at)
 VALUES ('tree','acc_a','fld_a','nod_root','tree','tree','dir',0,0)`,
			fmt.Sprintf(`WITH RECURSIVE d(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM d WHERE i+1 < %d)
 INSERT INTO nodes(id,account_id,folder_id,parent_id,name,name_key,kind,created_at,modified_at)
 SELECT 'd'||i,'acc_a','fld_a','tree','dir'||i,'dir'||i,'dir',0,0 FROM d`, dirs),
			fmt.Sprintf(`WITH RECURSIVE f(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM f WHERE i+1 < %d)
 INSERT INTO nodes(id,account_id,folder_id,parent_id,name,name_key,kind,size,blob_id,created_at,modified_at)
 SELECT 'file'||i,'acc_a','fld_a','d'||(i/%d),'report'||i||'.txt','report'||i||'.txt','file',10,'blob'||(i/%d),0,0 FROM f`, dirs*files, files, groupSize),
			`INSERT INTO blobs(id,account_id,size,sha256,state,created_at) SELECT DISTINCT blob_id,account_id,size,'x','live',0 FROM nodes WHERE kind='file'`,
			fmt.Sprintf(`INSERT INTO search_names(node_id,account_id,kind,ext) SELECT id,account_id,kind,'txt' FROM nodes WHERE kind='file' AND CAST(substr(id,5) AS INTEGER) %% %d = 0`, groupSize),
			`INSERT INTO search_words(rowid,text,account_id) SELECT sn.id,n.name,n.account_id FROM search_names sn JOIN nodes n ON n.id=sn.node_id`,
			`INSERT INTO search_trigram(rowid,text,account_id) SELECT sn.id,n.name,n.account_id FROM search_names sn JOIN nodes n ON n.id=sn.node_id`,
			`INSERT INTO search_texts(blob_id,account_id,state) VALUES ('blob0','acc_a','pending'),('blob1','acc_a','pending')`,
		} {
			if _, err := tx.q.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return tx.AdjustUsage(ctx, "acc_a", "fld_a", UsageChange{Files: int64(dirs * files), Bytes: int64(dirs * files * 10)})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"blob0", "blob1"} {
		readyText(t, s, b, "acc_a", "extracted content")
	}
	return s
}

func beginTreePurge(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Write(context.Background(), func(tx *Tx) error {
		_, _, already, err := tx.BeginPurge(context.Background(), "acc_a", "tree", "usr_a", Now())
		if already {
			return fmt.Errorf("unexpected repeat purge")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeConcurrentWrites(t *testing.T) {
	s := purgeTreeFixture(t, 20, 49, 20)
	s.SetPurgeWriteBudget(50 * time.Millisecond)
	if n := measurePurge(t, s); n < 3 {
		t.Fatalf("only %d writes", n)
	}
}

func measurePurge(t *testing.T, s *Store) int {
	ctx := context.Background()
	addFolder(t, s, "fld_b", "root_b", 0)
	rename := node("outside", "fld_b", "root_b", "outside", KindDir)
	if err := s.Write(ctx, func(tx *Tx) error { return tx.InsertNode(ctx, rename) }); err != nil {
		t.Fatal(err)
	}
	first := make(chan struct{})
	var durations []time.Duration
	s.purgeWriteDone = func(d time.Duration) {
		durations = append(durations, d)
		if len(durations) == 1 {
			close(first)
		}
	}
	start := time.Now()
	beginTreePurge(t, s)
	finished := make(chan error, 1)
	go func() {
		_, err := s.PurgeWrites(ctx, "acc_a", "tree", 0)
		finished <- err
	}()
	other := make(chan struct{})
	go func() {
		defer close(other)
		<-first
		for i, write := range []func(*Tx) error{
			func(tx *Tx) error {
				rename.Name, rename.NameKey = "renamed", "renamed"
				return tx.UpdateNode(ctx, rename)
			},
			func(tx *Tx) error {
				if err := tx.InsertNode(ctx, node("new", "fld_b", "root_b", "new.txt", KindFile)); err != nil {
					return err
				}
				return tx.AdjustUsage(ctx, "acc_a", "fld_b", UsageChange{Files: 1, Bytes: 10})
			},
		} {
			at := time.Now()
			err := s.Write(ctx, write)
			d := time.Since(at)
			t.Logf("other write %d: %v", i, d)
			if err != nil || d > 5*time.Second {
				t.Errorf("write %d took %v: %v", i, d, err)
			}
		}
	}()
	err := <-finished
	total := time.Since(start)
	if len(durations) == 0 {
		close(first)
	}
	<-other
	if err != nil {
		t.Fatal(err)
	}
	var longest time.Duration
	for _, d := range durations {
		longest = max(longest, d)
	}
	t.Logf("%d writes, longest %v, total including begin %v", len(durations), longest, total)
	return len(durations)
}

func checkPurgeUsage(t *testing.T, s *Store) Usage {
	t.Helper()
	ctx := context.Background()
	folder, err := s.FolderUsage(ctx, "acc_a", "fld_a")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		before, after, err := tx.RecountAccount(ctx, "acc_a")
		if err == nil && (before != after || folder != after) {
			return fmt.Errorf("usage drift: folder %+v, before %+v, after %+v", folder, before, after)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return folder
}

func TestPurgeInterruptedUsage(t *testing.T) {
	ctx := context.Background()
	s := purgeTreeFixture(t, 4, 25, 4)
	s.SetPurgeWriteBudget(time.Nanosecond)
	newUploadRow(t, s, "acc_a", "fld_a", "d0", 17)
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertUpload(ctx, &Upload{ID: "drop", AccountID: "acc_a", FolderID: "fld_a", ParentID: "d1", VisitorID: "visitor", Name: "drop", NameKey: "drop", Length: 27, DurableOffset: 5, OnConflict: "rename", CreatedKind: "user", BlobID: "pending"}); err != nil {
			return err
		}
		if err := tx.InsertVersion(ctx, &Version{ID: "version", AccountID: "acc_a", NodeID: "file0", BlobID: "blob1", Size: 10}); err != nil {
			return err
		}
		return tx.AdjustUsage(ctx, "acc_a", "fld_a", UsageChange{Reserved: 5, Bytes: 10})
	}); err != nil {
		t.Fatal(err)
	}
	checkPurgeUsage(t, s)
	beginTreePurge(t, s)
	if scalarCount(t, s, "SELECT COUNT(*) FROM uploads") != 0 || usageRow(t, s, "acc_a").Reserved != 0 {
		t.Fatal("uploads or reservations remain")
	}
	if done, err := s.PurgeWrites(ctx, "acc_a", "tree", 2); err != nil || done {
		t.Fatalf("partial purge: %v %v", done, err)
	}
	if u := checkPurgeUsage(t, s); u.Files <= 0 || u.Files >= 100 {
		t.Fatalf("partial usage: %+v", u)
	}
	if scalarCount(t, s, "SELECT COUNT(*) FROM purges") != 1 {
		t.Fatal("missing purge")
	}
	if done, err := s.PurgeWrites(ctx, "acc_a", "tree", 0); err != nil || !done {
		t.Fatalf("resume: %v %v", done, err)
	}
	if u := checkPurgeUsage(t, s); u != (Usage{}) {
		t.Fatalf("usage remains: %+v", u)
	}
}

func TestPurgeChunkAcrossDepths(t *testing.T) {
	ctx := context.Background()
	s := purgeTreeFixture(t, 2, 5, 1)
	s.SetPurgeWriteBudget(time.Nanosecond)
	addFileNode(t, s, "outside", "blob1")
	beginTreePurge(t, s)
	if done, err := s.PurgeWrites(ctx, "acc_a", "tree", 1); err != nil || !done {
		t.Fatalf("one chunk: %v %v", done, err)
	}
	if n, w, g := searchCounts(t, s); n != 1 || w != 1 || g != 1 {
		t.Fatalf("search counts: %d %d %d", n, w, g)
	}
	if scalarCount(t, s, "SELECT COUNT(*) FROM search_texts") != 1 || scalarCount(t, s, "SELECT COUNT(*) FROM search_text_fts WHERE rowid IN (SELECT id FROM search_texts WHERE blob_id='blob1')") != 1 || scalarCount(t, s, "SELECT COUNT(*) FROM search_text_fts") != 1 {
		t.Fatal("only the shared blob should retain text")
	}
	if scalarCount(t, s, "SELECT COUNT(*) FROM nodes") != 2 {
		t.Fatal("subtree remains")
	}
}

func TestPurgeCompetingRunners(t *testing.T) {
	s := purgeTreeFixture(t, 5, 25, 3)
	s.SetPurgeWriteBudget(time.Nanosecond)
	beginTreePurge(t, s)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			done, err := s.PurgeWrites(context.Background(), "acc_a", "tree", 0)
			if err == nil && !done {
				err = fmt.Errorf("unfinished purge")
			}
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if u := checkPurgeUsage(t, s); u != (Usage{}) {
		t.Fatalf("usage remains: %+v", u)
	}
}

func TestPurgeNestedRoots(t *testing.T) {
	ctx := context.Background()
	s := purgeTreeFixture(t, 1, 3, 1)
	at := Now().Add(-time.Hour)
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, id := range []string{"file0", "tree"} {
			if err := tx.TrashNode(ctx, "acc_a", id, "original", at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beginTreePurge(t, s)
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, id := range []string{"tree", "file0"} {
			active, err := tx.Purging(ctx, "acc_a", id)
			if err != nil || !active {
				return fmt.Errorf("purging %s: %v %v", id, active, err)
			}
			files, bytes, already, err := tx.BeginPurge(ctx, "acc_a", id, "other", Now().Add(time.Hour))
			if err != nil || !already || files != 0 || bytes != 0 {
				return fmt.Errorf("repeat %s: %v %v", id, already, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := scalarCount(t, s, "SELECT COUNT(*) FROM purges p JOIN nodes n ON n.id=p.node_id WHERE trashed_by='original' AND trashed_at=? AND started_at<=?", millis(at), millis(Now())); n != 2 {
		t.Fatalf("unchanged roots: %d", n)
	}
	p := Page{Limit: 10}
	if roots, err := s.TrashRoots(ctx, "acc_a", "", p); err != nil || len(roots) > 0 {
		t.Fatalf("trash: %v %v", roots, err)
	}
	if roots, err := s.TrashRootsPage(ctx, "acc_a", "fld_a", ListFilter{}, p); err != nil || len(roots) > 0 {
		t.Fatalf("trash page: %v %v", roots, err)
	}
	if roots, err := s.ExpiredTrash(ctx, Now(), 10); err != nil || len(roots) > 0 {
		t.Fatalf("expired: %v %v", roots, err)
	}
	if refs, err := s.PurgesUnderway(ctx, 10); err != nil || len(refs) != 2 || refs[0] != (PurgeRef{"acc_a", "file0"}) || refs[1] != (PurgeRef{"acc_a", "tree"}) {
		t.Fatalf("purges: %v %v", refs, err)
	}
}

func TestPurgeTinyBudget(t *testing.T) {
	s := purgeTreeFixture(t, 2, 15, 1)
	s.SetPurgeWriteBudget(time.Nanosecond)
	beginTreePurge(t, s)
	// Each invocation starts at 16. A second chunk in any write would remove more.
	for _, want := range []int{17, 1, 0} {
		done, err := s.PurgeWrites(context.Background(), "acc_a", "tree", 1)
		left := scalarCount(t, s, "SELECT COUNT(*) FROM nodes WHERE id!='nod_root'")
		if err != nil || done != (want == 0) || left != want {
			t.Fatalf("one write: left %d, want %d, done=%v, err=%v", left, want, done, err)
		}
	}
}
