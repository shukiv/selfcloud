// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

func annotationPath(node string) string            { return "/api/v1/nodes/" + node + "/annotations" }
func annotationOne(node, annotation string) string { return annotationPath(node) + "/" + annotation }

func annotationCreate(t *testing.T, fx *sharingFixture, sess testSession, node string) bookAnnotationJSON {
	t.Helper()
	rec := callSession(t, fx.s, sess, "POST", annotationPath(node), map[string]any{"locator": "epubcfi(/4/2)", "color": "yellow", "quote": "a passage"})
	wantStatus(t, rec, http.StatusCreated)
	return decode[bookAnnotationJSON](t, rec)
}

// annotationBook adds an ebook beside the fixture's text file; annotations are created only on ebooks.
func annotationBook(t *testing.T, fx *sharingFixture, name string) nodeJSON {
	t.Helper()
	rec := rawCall(t, fx.s, "POST", "/api/v1/folders/"+fx.fld.ID+"/files?"+q("/a/b/"+name), fx.key, "epub", map[string]string{"Content-Type": "application/epub+zip"})
	wantStatus(t, rec, 201)
	return decode[nodeJSON](t, rec)
}

func TestBookAnnotationCRUDAndPrivacy(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	book := annotationBook(t, fx, "book.epub")
	path := annotationPath(book.ID)
	empty := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", path, nil))
	if empty.Annotations == nil || len(empty.Annotations) != 0 {
		t.Fatalf("empty annotations = %+v", empty.Annotations)
	}
	first := annotationCreate(t, fx, fx.annSess, book.ID)
	if !strings.HasPrefix(first.ID, "ann_") || first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() || first.Note != "" {
		t.Fatalf("created annotation = %+v", first)
	}
	patched := decode[bookAnnotationJSON](t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(book.ID, first.ID), map[string]any{"color": "blue", "note": "comment"}))
	if patched.ID != first.ID || patched.Color != "blue" || patched.Note != "comment" || patched.UpdatedAt.Before(first.UpdatedAt) {
		t.Fatalf("patched annotation = %+v", patched)
	}
	list := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", path, nil))
	if len(list.Annotations) != 1 || list.Annotations[0].ID != first.ID {
		t.Fatalf("list = %+v", list)
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(book.ID, first.ID), nil), http.StatusNoContent)

	owned := annotationCreate(t, fx, fx.annSess, book.ID)
	fx.setPerm(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	bobList := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.bobSess, "GET", path, nil))
	if len(bobList.Annotations) != 0 {
		t.Fatalf("second user saw another user's annotations: %+v", bobList.Annotations)
	}
	wantError(t, callSession(t, fx.s, fx.bobSess, "PATCH", annotationOne(book.ID, owned.ID), map[string]any{"note": "x"}), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.bobSess, "DELETE", annotationOne(book.ID, owned.ID), nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.sib.ID, owned.ID), map[string]any{"note": "x"}), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(fx.sib.ID, owned.ID), nil), 404, apierr.NotFound)

	fx.revoke(t, fx.b.ID, fx.ann.ID)
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", path, nil), 404, apierr.NotFound)
}

func TestBookAnnotationValidationAndIDs(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	path := annotationPath(annotationBook(t, fx, "book.epub").ID)
	valid := map[string]any{"locator": "cfi", "color": "green", "quote": "quote"}
	for _, body := range []map[string]any{
		{"locator": "", "color": "green", "quote": "q"},
		{"locator": strings.Repeat("x", 1025), "color": "green", "quote": "q"},
		{"locator": "a\nb", "color": "green", "quote": "q"},
		{"locator": "x", "color": "orange", "quote": "q"},
		{"locator": "x", "color": "green", "quote": ""},
		{"locator": "x", "color": "green", "quote": strings.Repeat("q", 1001)},
		{"locator": "x", "color": "green", "quote": "a\rb"},
		{"locator": "x", "color": "green", "quote": "q", "note": strings.Repeat("n", 4001)},
		{"locator": "x", "color": "green", "quote": "q", "note": "a\rb"},
	} {
		wantError(t, callSession(t, fx.s, fx.annSess, "POST", path, body), 400, apierr.InvalidRequest)
	}
	// Multibyte quotes use the character limit, not a byte limit.
	valid["quote"] = strings.Repeat("😀", 1000)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", path, valid), 201)
	valid["quote"] = "quote"
	valid["note"] = strings.Repeat("😀", 4000)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", path, valid), 201)
	for _, body := range []map[string]any{{}, {"color": ""}, {"note": strings.Repeat("x", 4001)}, {"note": "bad\rb"}} {
		wantError(t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.deep.ID, id.New("ann")), body), 400, apierr.InvalidRequest)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", annotationPath("nod_bad"), nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "POST", annotationPath("nod_bad"), valid), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.deep.ID, "ann_bad"), map[string]any{"note": "x"}), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(fx.deep.ID, "ann_bad"), nil), 404, apierr.NotFound)

}

func TestBookAnnotationCallerAndReach(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"user": fx.ann.ID, "folders": []string{fx.fld.ID}})
	for _, cred := range []string{tok, fx.key} {
		wantError(t, call(t, fx.s, "GET", annotationPath(fx.deep.ID), cred, nil), 403, apierr.Forbidden)
		wantError(t, call(t, fx.s, "POST", annotationPath(fx.deep.ID), cred, map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 403, apierr.Forbidden)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", annotationPath(fx.b.ID), nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "POST", annotationPath(fx.b.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 404, apierr.NotFound)
}

func TestBookAnnotationCapAndRateLimit(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	book := annotationBook(t, fx, "book.epub")
	fx.s.limits[bookAnnotationWriteRate] = newLimiter(10000)
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for i := 0; i < maxBookAnnotations; i++ {
			if err := tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, book.ID, store.BookAnnotation{
				ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q",
			}, store.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "POST", annotationPath(book.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 409, apierr.Conflict)

	fx2 := newSharingFixture(t)
	fx2.setPerm(t, fx2.b.ID, fx2.ann.ID, "viewer")
	book2 := annotationBook(t, fx2, "book.epub")
	fx2.s.limits[bookAnnotationWriteRate] = newLimiter(60)
	for i := 0; i < 60; i++ {
		wantStatus(t, callSession(t, fx2.s, fx2.annSess, "POST", annotationPath(book2.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 201)
	}
	wantError(t, callSession(t, fx2.s, fx2.annSess, "POST", annotationPath(book2.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 429, apierr.RateLimited)
}

func TestIsEbook(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mime, name string
		want       bool
	}{
		{"application/epub+zip", "x", true},
		{" Application/EPUB+zip ; charset=x", "x.bin", true},
		{"application/x-mobipocket-ebook", "x", true},
		{"application/vnd.amazon.mobi8-ebook", "x", true},
		{"application/vnd.amazon.ebook", "x", true},
		{"application/x-fictionbook+xml", "x", true},
		{"application/vnd.comicbook+zip", "x", true},
		{"", "a.EPUB", true},
		{"application/octet-stream", "a.cbz", true},
		{"application/octet-stream; x=y", "a.fb2", true},
		{"", "a.mobi", true}, {"", "a.azw3", true}, {"", "a.azw", true},
		{"", "a.txt", false},
		{"", ".epub", false},
		{"", "epub", false},
		{"text/plain", "a.epub", false},
		{"application/pdf", "a.epub", false},
	} {
		if got := isEbook(c.mime, c.name); got != c.want {
			t.Errorf("isEbook(%q, %q) = %v, want %v", c.mime, c.name, got, c.want)
		}
	}
}

func TestBookAnnotationCreateOnlyEbooks(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	body := map[string]any{"locator": "x", "color": "yellow", "quote": "q"}
	rec := callSession(t, fx.s, fx.annSess, "POST", annotationPath(fx.deep.ID), body)
	wantError(t, rec, 400, apierr.InvalidRequest)
	if !strings.Contains(rec.Body.String(), "highlights and notes are only for ebooks") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	// A row that already exists on a non-ebook stays readable, editable and deletable.
	ctx := context.Background()
	old := store.BookAnnotation{ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q"}
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		return tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, fx.deep.ID, old, store.Now())
	}); err != nil {
		t.Fatal(err)
	}
	list := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", annotationPath(fx.deep.ID), nil))
	if len(list.Annotations) != 1 || list.Annotations[0].ID != old.ID {
		t.Fatalf("list = %+v", list)
	}
	patched := decode[bookAnnotationJSON](t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.deep.ID, old.ID), map[string]any{"note": "n"}))
	if patched.Note != "n" {
		t.Fatalf("patched = %+v", patched)
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(fx.deep.ID, old.ID), nil), http.StatusNoContent)
}

func TestBookAnnotationPaging(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.s.limits[bookAnnotationReadRate] = newLimiter(10000)
	book := annotationBook(t, fx, "book.epub")
	ctx := context.Background()
	var want []string
	base := time.UnixMilli(1_700_000_000_000)
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for i := 0; i < 1201; i++ {
			a := store.BookAnnotation{ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q"}
			want = append(want, a.ID)
			// Three rows share each millisecond so the keyset must break ties by id.
			if err := tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, book.ID, a, base.Add(time.Duration(i/3)*time.Millisecond)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Rows are ordered by (created_at, id): sort the expected order the same way.
	for i := 0; i < len(want); i += 3 {
		end := min(i+3, len(want))
		for a := i; a < end; a++ {
			for b := a + 1; b < end; b++ {
				if want[b] < want[a] {
					want[a], want[b] = want[b], want[a]
				}
			}
		}
	}
	var got []string
	var sizes []int
	next := ""
	for {
		path := annotationPath(book.ID)
		if next != "" {
			path += "?cursor=" + url.QueryEscape(next)
		}
		page := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", path, nil))
		sizes = append(sizes, len(page.Annotations))
		for _, a := range page.Annotations {
			got = append(got, a.ID)
		}
		if page.NextCursor == "" {
			break
		}
		next = page.NextCursor
		if len(sizes) > 5 {
			t.Fatal("paging does not end")
		}
	}
	if len(sizes) != 3 || sizes[0] != 500 || sizes[1] != 500 || sizes[2] != 201 {
		t.Fatalf("page sizes = %v, want [500 500 201]", sizes)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rows out of order or repeated")
	}
}

func TestBookAnnotationPagingRefusals(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.b.ID, fx.bob.ID, "viewer")
	book, other := annotationBook(t, fx, "book.epub"), annotationBook(t, fx, "other.epub")
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for i := 0; i < 3; i++ {
			a := store.BookAnnotation{ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q"}
			if err := tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, book.ID, a, store.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"0", "501", "x", "-1"} {
		rec := callSession(t, fx.s, fx.annSess, "GET", annotationPath(book.ID)+"?limit="+v, nil)
		wantError(t, rec, 400, apierr.InvalidRequest)
		if !strings.Contains(rec.Body.String(), "limit must be between 1 and 500") {
			t.Fatalf("limit=%s body = %s", v, rec.Body.String())
		}
	}
	first := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", annotationPath(book.ID)+"?limit=1", nil))
	if len(first.Annotations) != 1 || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	tok := first.NextCursor
	get := func(sess testSession, node, cursor string) *httptest.ResponseRecorder {
		return callSession(t, fx.s, sess, "GET", annotationPath(node)+"?cursor="+url.QueryEscape(cursor), nil)
	}
	wantStatus(t, get(fx.annSess, book.ID, tok), 200)
	wantError(t, get(fx.bobSess, book.ID, tok), 400, apierr.InvalidRequest)
	wantError(t, get(fx.annSess, other.ID, tok), 400, apierr.InvalidRequest)
	wantError(t, get(fx.annSess, book.ID, "garbage"), 400, apierr.InvalidRequest)
	tampered := tok[:len(tok)-1] + map[bool]string{true: "B", false: "A"}[tok[len(tok)-1] == 'A']
	wantError(t, get(fx.annSess, book.ID, tampered), 400, apierr.InvalidRequest)
	// A well-sealed cursor whose plain value is malformed is refused too.
	for _, plain := range []string{"", "12", "x:ann_y", "-1:ann_y", "012:ann_y", "12:", "12:other"} {
		bad, err := fx.s.sealListCursor("annotations", fx.ann.ID+"\x00"+book.ID, plain)
		if err != nil {
			t.Fatal(err)
		}
		wantError(t, get(fx.annSess, book.ID, bad), 400, apierr.InvalidRequest)
	}
}

func TestBookAnnotationReadRate(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	book := annotationBook(t, fx, "book.epub")
	fx.s.limits[bookAnnotationReadRate] = newLimiter(120)
	for i := 0; i < 120; i++ {
		wantStatus(t, callSession(t, fx.s, fx.annSess, "GET", annotationPath(book.ID), nil), 200)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", annotationPath(book.ID), nil), 429, apierr.RateLimited)
}

func TestBookAnnotationPerUserCap(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.setPerm(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.s.limits[bookAnnotationWriteRate] = newLimiter(10000)
	one, two, three := annotationBook(t, fx, "one.epub"), annotationBook(t, fx, "two.epub"), annotationBook(t, fx, "three.epub")
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for i := 0; i < maxBookAnnotationsPerUser; i++ {
			node := one.ID
			if i%2 == 1 {
				node = two.ID
			}
			a := store.BookAnnotation{ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q"}
			if err := tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, node, a, store.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"locator": "x", "color": "yellow", "quote": "q"}
	rec := callSession(t, fx.s, fx.annSess, "POST", annotationPath(three.ID), body)
	wantError(t, rec, 409, apierr.Conflict)
	if !strings.Contains(rec.Body.String(), "at most "+strconv.Itoa(maxBookAnnotationsPerUser)+" highlights and notes in all") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	wantStatus(t, callSession(t, fx.s, fx.bobSess, "POST", annotationPath(three.ID), body), 201)
}

func TestBookAnnotationReadRateBeforeStoreRead(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.limits[bookAnnotationReadRate] = newLimiter(1)
	path := annotationPath(id.New("nod"))
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", path, nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", path, nil), 429, apierr.RateLimited)
}
