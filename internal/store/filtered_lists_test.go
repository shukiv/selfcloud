// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// largestFixture is filteredFixture with the file sizes the Largest order needs: d.pdf and e.pdf join a.pdf, so the pdf
// group holds three files of sizes 20, 5 and 1, and b.docx and c.jpg hold 10 and 9.
func largestFixture(t *testing.T) *Store {
	t.Helper()
	s := filteredFixture(t)
	if err := s.Write(context.Background(), func(tx *Tx) error {
		for _, n := range []string{"d.pdf", "e.pdf"} {
			if err := tx.InsertNode(context.Background(), node("nod_"+n, "fld_a", "nod_root", n, "file")); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for id, size := range map[string]int64{"nod_pdf": 5, "nod_docx": 10, "nod_jpg": 9, "nod_d.pdf": 20, "nod_e.pdf": 1} {
		if err := exec(s, `UPDATE nodes SET size = ? WHERE id = ?`, size, id); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func largestNames(t *testing.T, s *Store, f ListFilter, p Page) ([]string, string) {
	t.Helper()
	files, next, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", f, p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out, next
}

// TestLargestFilteredByGroupPagesWithTag: a group keeps the files of that group, largest first; each page's cursor
// carries the filter, so it continues only the same filter.
func TestLargestFilteredByGroupPagesWithTag(t *testing.T) {
	t.Parallel()
	s := largestFixture(t)
	f := ListFilter{Group: "pdf"}
	got, next := largestNames(t, s, f, Page{Limit: 2})
	if !reflect.DeepEqual(got, []string{"d.pdf", "a.pdf"}) || next == "" {
		t.Fatalf("first page %v next %q", got, next)
	}
	got, next = largestNames(t, s, f, Page{Limit: 2, Cursor: next})
	if !reflect.DeepEqual(got, []string{"e.pdf"}) || next != "" {
		t.Errorf("second page %v next %q", got, next)
	}
}

// TestLargestFilteredCursorTags: a filtered cursor opens only with the same filter; an unfiltered cursor does not open
// with a filter, and a filtered one does not open without it. Each refusal is ErrBadCursor.
func TestLargestFilteredCursorTags(t *testing.T) {
	t.Parallel()
	s := largestFixture(t)
	_, pdfNext := largestNames(t, s, ListFilter{Group: "pdf"}, Page{Limit: 1})
	_, plainNext := largestNames(t, s, ListFilter{}, Page{Limit: 1})
	if pdfNext == "" || plainNext == "" {
		t.Fatal("no next cursor to test with")
	}
	if _, _, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", ListFilter{Group: "image"}, Page{Limit: 1, Cursor: pdfNext}); !errors.Is(err, ErrBadCursor) {
		t.Errorf("pdf cursor with image: %v, want ErrBadCursor", err)
	}
	if _, _, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", ListFilter{Group: "pdf"}, Page{Limit: 1, Cursor: plainNext}); !errors.Is(err, ErrBadCursor) {
		t.Errorf("unfiltered cursor with pdf: %v, want ErrBadCursor", err)
	}
	if _, _, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", ListFilter{}, Page{Limit: 1, Cursor: pdfNext}); !errors.Is(err, ErrBadCursor) {
		t.Errorf("pdf cursor without a filter: %v, want ErrBadCursor", err)
	}
	// An unfiltered cursor keeps working with no filter (the walk before ff1 is unchanged).
	if got, _ := largestNames(t, s, ListFilter{}, Page{Limit: 1, Cursor: plainNext}); len(got) != 1 {
		t.Errorf("unfiltered cursor with no filter: %v", got)
	}
}

// TestLargestFilteredRefusesKinds: a folder or shortcut type is not a file list's type, so it is ErrBadFilter.
func TestLargestFilteredRefusesKinds(t *testing.T) {
	t.Parallel()
	s := largestFixture(t)
	for _, f := range []ListFilter{{Kind: KindDir}, {Kind: KindShortcut}} {
		if _, _, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", f, Page{Limit: 5}); !errors.Is(err, ErrBadFilter) {
			t.Errorf("kind %q: %v, want ErrBadFilter", f.Kind, err)
		}
	}
}

// TestLargestFilteredModifiedRange: the range bounds the files' modified times.
func TestLargestFilteredModifiedRange(t *testing.T) {
	t.Parallel()
	s := largestFixture(t)
	// d.pdf, a.pdf and e.pdf were modified at 1000 (a.pdf's fixture time) and d.pdf and e.pdf by the helper at 1000 too.
	got, _ := largestNames(t, s, ListFilter{Group: "pdf", ModBefore: i64p(1500)}, Page{Limit: 10})
	if !reflect.DeepEqual(got, []string{"d.pdf", "a.pdf", "e.pdf"}) {
		t.Errorf("pdf before 1500: %v", got)
	}
	got, _ = largestNames(t, s, ListFilter{Group: "pdf", ModAfter: i64p(1500)}, Page{Limit: 10})
	if len(got) != 0 {
		t.Errorf("pdf from 1500: %v, want none", got)
	}
}

// TestTrashFilteredByGroupAndTag: the trash roots of a group, newest first; a folder type is its own kind; the cursor
// carries the filter (TrashCursorOf), so it opens only with the same one.
func TestTrashFilteredByGroupAndTag(t *testing.T) {
	t.Parallel()
	s := filteredFixture(t)
	ctx := context.Background()
	at := time.UnixMilli(5_000)
	if err := s.Write(ctx, func(tx *Tx) error {
		for _, id := range []string{"nod_pdf", "nod_docx", "nod_dir"} {
			if err := tx.TrashNode(ctx, "acc_a", id, "usr_a", at); err != nil {
				return err
			}
			at = at.Add(time.Second)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The page reads every root whatever the filter; the caller keeps the ones it may see and then applies Match.
	matching := func(f ListFilter) []*Node {
		t.Helper()
		roots, err := s.TrashRootsPage(ctx, "acc_a", "", f, Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var out []*Node
		for _, n := range roots {
			if f.Match(n) {
				out = append(out, n)
			}
		}
		return out
	}
	if got := nameList(matching(ListFilter{Group: "pdf"})); !reflect.DeepEqual(got, []string{"a.pdf"}) {
		t.Errorf("pdf in trash: %v", got)
	}
	if got := nameList(matching(ListFilter{Kind: KindDir})); !reflect.DeepEqual(got, []string{"Folder"}) {
		t.Errorf("folder in trash: %v", got)
	}
	if raw, err := s.TrashRootsPage(ctx, "acc_a", "", ListFilter{Group: "pdf"}, Page{Limit: 10}); err != nil || len(raw) != 3 {
		t.Errorf("a filtered page reads %d raw roots, %v; want all 3", len(raw), err)
	}
	all, err := s.TrashRootsPage(ctx, "acc_a", "", ListFilter{}, Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := nameList(all); !reflect.DeepEqual(got, []string{"Folder", "b.docx", "a.pdf"}) {
		t.Errorf("unfiltered trash, newest first: %v", got)
	}

	// The cursor after the first pdf root: a tagged cursor continues the pdf list only.
	pdf := ListFilter{Group: "pdf"}
	first, err := s.TrashRootsPage(ctx, "acc_a", "", ListFilter{}, Page{Limit: 1})
	if err != nil || len(first) != 1 {
		t.Fatalf("first root: %v %v", first, err)
	}
	tagged := TrashCursorOf(first[0], pdf)
	if _, err := s.TrashRootsPage(ctx, "acc_a", "", ListFilter{Group: "image"}, Page{Limit: 1, Cursor: tagged}); !errors.Is(err, ErrBadCursor) {
		t.Errorf("pdf trash cursor with image: %v, want ErrBadCursor", err)
	}
	if _, err := s.TrashRootsPage(ctx, "acc_a", "", pdf, Page{Limit: 10, Cursor: TrashCursor(first[0])}); !errors.Is(err, ErrBadCursor) {
		t.Errorf("unfiltered trash cursor with pdf: %v, want ErrBadCursor", err)
	}
}

// TestLargestFilesNamesTheTrashRoot: a file trashed itself is in the trash and a trash root; a file below a trashed
// folder is in the trash but not a root, so it cannot be restored alone; a live file is neither.
func TestLargestFilesNamesTheTrashRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := largestFixture(t)
	if err := s.Write(ctx, func(tx *Tx) error {
		return tx.InsertNode(ctx, node("nod_inner", "fld_a", "nod_dir", "inner.bin", "file"))
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE nodes SET trashed_at = 5000 WHERE id IN ('nod_pdf', 'nod_dir')`,
	} {
		if err := exec(s, q); err != nil {
			t.Fatal(err)
		}
	}
	files, _, err := s.LargestFiles(ctx, "acc_a", "", "", Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]bool{"nod_pdf": {true, true}, "nod_inner": {true, false}, "nod_docx": {false, false}}
	seen := 0
	for _, f := range files {
		w, ok := want[f.ID]
		if !ok {
			continue
		}
		seen++
		if f.InTrash != w[0] || f.TrashRoot != w[1] {
			t.Errorf("%s: in_trash %v trash_root %v, want %v %v", f.ID, f.InTrash, f.TrashRoot, w[0], w[1])
		}
	}
	if seen != len(want) {
		t.Errorf("saw %d of %d files", seen, len(want))
	}
}

func largestTrashFixture(t *testing.T) *Store {
	t.Helper()
	s, _ := searchFixture(t)
	addFolder(t, s, "fld_b", "nod_root_b", 0)
	if err := exec(s, `INSERT INTO nodes
		(id, account_id, folder_id, parent_id, name, name_key, kind, size, trashed_at, created_at, modified_at)
		VALUES
		('nod_dir', 'acc_a', 'fld_a', 'nod_root', 'gone', 'gone', 'dir', 0, 5000, 0, 0),
		('nod_sub', 'acc_a', 'fld_a', 'nod_dir', 'sub', 'sub', 'dir', 0, NULL, 0, 0),
		('nod_inside', 'acc_a', 'fld_a', 'nod_sub', 'inside', 'inside', 'file', 300, NULL, 0, 0),
		('nod_live', 'acc_a', 'fld_a', 'nod_root', 'live', 'live', 'file', 200, NULL, 0, 0),
		('nod_deleted', 'acc_a', 'fld_a', 'nod_root', 'deleted', 'deleted', 'file', 200, 5000, 0, 0),
		('nod_dir_b', 'acc_a', 'fld_b', 'nod_root_b', 'gone', 'gone', 'dir', 0, 5000, 0, 0),
		('nod_other', 'acc_a', 'fld_b', 'nod_dir_b', 'other', 'other', 'file', 100, NULL, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	return s
}

type largestTrashRow struct {
	id                 string
	inTrash, trashRoot bool
}

// oldLargestTrashPage runs the original account-wide walk with or without the Trash filter.
func oldLargestTrashPage(t *testing.T, s *Store, fileKind string, after *largestAfter, limit int) ([]largestTrashRow, string) {
	t.Helper()
	args := []any{"acc_a", "acc_a", "acc_a"}
	cond := ""
	if fileKind == "trash" {
		cond = " AND n.id IN (SELECT nid FROM trashed)"
	}
	if after != nil {
		cond += " AND (n.size, n.id) < (?, ?)"
		args = append(args, after.Size, after.ID)
	}
	query := `WITH RECURSIVE trashed(nid) AS (
			SELECT id FROM nodes WHERE account_id = ? AND trashed_at IS NOT NULL
			UNION ALL
			SELECT c.id FROM nodes c JOIN trashed t ON c.parent_id = t.nid WHERE c.account_id = ?
		), page AS (
			SELECT n.id, n.folder_id, n.parent_id, n.name, n.size, n.modified_at, n.mime_type,
				n.id IN (SELECT nid FROM trashed) AS trashed, n.trashed_at IS NOT NULL AS trash_root
			FROM nodes n JOIN folders f ON f.id = n.folder_id AND f.staged = 0
			WHERE n.account_id = ? AND n.kind = 'file'` + cond + `
			ORDER BY n.size DESC, n.id DESC LIMIT ?
		)
		SELECT pg.id, pg.folder_id, f.name, pg.name, pg.size,
			(SELECT COALESCE(SUM(v.size), 0) FROM versions v WHERE v.node_id = pg.id),
			pg.modified_at, pg.trashed, pg.trash_root, COALESCE(pg.mime_type, ''), COALESCE(par.name, '')
		FROM page pg JOIN folders f ON f.id = pg.folder_id AND f.staged = 0
		LEFT JOIN nodes par ON par.id = pg.parent_id
		ORDER BY pg.size DESC, pg.id DESC`
	rows, err := s.r.QueryContext(context.Background(), query, append(args, limit+1)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []largestTrashRow
	var lastSize int64
	var next string
	for rows.Next() {
		var r largestTrashRow
		var size int64
		var skip any
		if err := rows.Scan(&r.id, &skip, &skip, &skip, &size, &skip, &skip,
			&r.inTrash, &r.trashRoot, &skip, &skip); err != nil {
			t.Fatal(err)
		}
		if len(out) == limit {
			next = encodeCursor(strconv.FormatInt(lastSize, 10), out[limit-1].id)
			break
		}
		out = append(out, r)
		lastSize = size
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out, next
}

func TestLargestFilteredTrashPages(t *testing.T) {
	t.Parallel()
	s := largestTrashFixture(t)
	// The two files of size 200 straddle the cursor, with the larger ID first.
	first := []largestTrashRow{{"nod_inside", true, false}, {"nod_live", false, false}}
	second := []largestTrashRow{{"nod_deleted", true, true}, {"nod_other", true, false}}
	cursor := encodeCursor("200", "nod_live")
	for _, tc := range []struct {
		cursor, next string
		after        *largestAfter
		want         []largestTrashRow
	}{
		{"", cursor, nil, first},
		{cursor, "", &largestAfter{Size: 200, ID: "nod_live"}, second},
	} {
		p := Page{Limit: 2, Cursor: tc.cursor}
		files, next, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", ListFilter{}, p)
		if err != nil {
			t.Fatal(err)
		}
		var got []largestTrashRow
		for _, f := range files {
			got = append(got, largestTrashRow{f.ID, f.InTrash, f.TrashRoot})
		}
		if !reflect.DeepEqual(got, tc.want) || next != tc.next {
			t.Errorf("cursor %q: got %v next %q, want %v next %q", p.Cursor, got, next, tc.want, tc.next)
		}
		old, oldNext := oldLargestTrashPage(t, s, "", tc.after, p.Limit)
		if !reflect.DeepEqual(got, old) || next != oldNext {
			t.Errorf("cursor %q: got %v next %q, old query returned %v next %q", p.Cursor, got, next, old, oldNext)
		}
	}
}

func TestLargestFilteredTrashOnly(t *testing.T) {
	t.Parallel()
	s := largestTrashFixture(t)
	files, next, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "trash", ListFilter{}, Page{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].ID != "nod_inside" || files[1].ID != "nod_deleted" ||
		next != encodeCursor("200", "nod_deleted") {
		t.Errorf("trash page %v next %q", files, next)
	}
}

func TestLargestFilteredParentLoop(t *testing.T) {
	t.Parallel()
	s := largestTrashFixture(t)
	if err := exec(s, `UPDATE nodes SET parent_id = 'nod_sub', trashed_at = NULL WHERE id = 'nod_dir'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	files, _, err := s.LargestFiltered(ctx, "acc_a", "", "", "", ListFilter{}, Page{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].ID != "nod_inside" || files[0].InTrash || files[0].TrashRoot {
		t.Errorf("file below a parent loop: %v", files)
	}
}

func TestLargestFilteredTrashOnlyPages(t *testing.T) {
	t.Parallel()
	s := largestTrashFixture(t)
	p := Page{Limit: 1}
	var after *largestAfter
	for i, want := range []largestTrashRow{
		{"nod_inside", true, false},
		{"nod_deleted", true, true},
		{"nod_other", true, false},
	} {
		files, next, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "trash", ListFilter{}, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 {
			t.Fatalf("page %d: got %v, want one file", i+1, files)
		}
		f := files[0]
		got := largestTrashRow{f.ID, f.InTrash, f.TrashRoot}
		old, oldNext := oldLargestTrashPage(t, s, "trash", after, p.Limit)
		if got != want || len(old) != 1 || old[0] != got || next != oldNext {
			t.Fatalf("page %d: got %v next %q, want %v, old query returned %v next %q", i+1, got, next, want, old, oldNext)
		}
		p.Cursor = next
		after = &largestAfter{Size: f.Size, ID: f.ID}
	}
	if p.Cursor != "" {
		t.Errorf("unexpected next cursor %q after the last trashed file", p.Cursor)
	}
}

func TestLargestFilteredDeepTrashPage(t *testing.T) {
	t.Parallel()
	s := largestTrashFixture(t)
	if err := exec(s, `INSERT INTO nodes
		(id, account_id, folder_id, parent_id, name, name_key, kind, size, created_at, modified_at)
		VALUES
		('nod_deep', 'acc_a', 'fld_a', 'nod_sub', 'deep', 'deep', 'dir', 0, 0, 0),
		('nod_deeper', 'acc_a', 'fld_a', 'nod_deep', 'deeper', 'deeper', 'dir', 0, 0, 0),
		('nod_three', 'acc_a', 'fld_a', 'nod_deep', 'three', 'three', 'file', 500, 0, 0),
		('nod_four', 'acc_a', 'fld_a', 'nod_deeper', 'four', 'four', 'file', 400, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	files, next, err := s.LargestFiltered(context.Background(), "acc_a", "", "", "", ListFilter{}, Page{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].ID != "nod_three" || files[1].ID != "nod_four" ||
		next != encodeCursor("400", "nod_four") {
		t.Fatalf("deep page %v next %q", files, next)
	}
	for _, f := range files {
		if !f.InTrash || f.TrashRoot {
			t.Errorf("%s: in_trash %v trash_root %v, want true false", f.ID, f.InTrash, f.TrashRoot)
		}
	}
}
