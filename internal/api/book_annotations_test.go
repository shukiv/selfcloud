// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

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

func TestBookAnnotationCRUDAndPrivacy(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	path := annotationPath(fx.deep.ID)
	empty := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", path, nil))
	if empty.Annotations == nil || len(empty.Annotations) != 0 {
		t.Fatalf("empty annotations = %+v", empty.Annotations)
	}
	first := annotationCreate(t, fx, fx.annSess, fx.deep.ID)
	if !strings.HasPrefix(first.ID, "ann_") || first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() || first.Note != "" {
		t.Fatalf("created annotation = %+v", first)
	}
	patched := decode[bookAnnotationJSON](t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.deep.ID, first.ID), map[string]any{"color": "blue", "note": "comment"}))
	if patched.ID != first.ID || patched.Color != "blue" || patched.Note != "comment" || patched.UpdatedAt.Before(first.UpdatedAt) {
		t.Fatalf("patched annotation = %+v", patched)
	}
	list := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.annSess, "GET", path, nil))
	if len(list.Annotations) != 1 || list.Annotations[0].ID != first.ID {
		t.Fatalf("list = %+v", list)
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(fx.deep.ID, first.ID), nil), http.StatusNoContent)

	owned := annotationCreate(t, fx, fx.annSess, fx.deep.ID)
	fx.setPerm(t, fx.b.ID, fx.bob.ID, "viewer")
	fx.setPerm(t, fx.c.ID, fx.ann.ID, "viewer")
	bobList := decode[bookAnnotationListJSON](t, callSession(t, fx.s, fx.bobSess, "GET", path, nil))
	if len(bobList.Annotations) != 0 {
		t.Fatalf("second user saw another user's annotations: %+v", bobList.Annotations)
	}
	wantError(t, callSession(t, fx.s, fx.bobSess, "PATCH", annotationOne(fx.deep.ID, owned.ID), map[string]any{"note": "x"}), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.bobSess, "DELETE", annotationOne(fx.deep.ID, owned.ID), nil), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "PATCH", annotationOne(fx.sib.ID, owned.ID), map[string]any{"note": "x"}), 404, apierr.NotFound)
	wantError(t, callSession(t, fx.s, fx.annSess, "DELETE", annotationOne(fx.sib.ID, owned.ID), nil), 404, apierr.NotFound)

	fx.revoke(t, fx.b.ID, fx.ann.ID)
	wantError(t, callSession(t, fx.s, fx.annSess, "GET", path, nil), 404, apierr.NotFound)
}

func TestBookAnnotationValidationAndIDs(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	path := annotationPath(fx.deep.ID)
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
	fx.s.limits[bookAnnotationWriteRate] = newLimiter(10000)
	ctx := context.Background()
	if err := fx.s.store.Write(ctx, func(tx *store.Tx) error {
		for i := 0; i < maxBookAnnotations; i++ {
			if err := tx.AddBookAnnotation(ctx, fx.acc.ID, fx.ann.ID, fx.deep.ID, store.BookAnnotation{
				ID: id.New("ann"), Locator: "cfi", Color: "yellow", Quote: "q",
			}, store.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantError(t, callSession(t, fx.s, fx.annSess, "POST", annotationPath(fx.deep.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 409, apierr.Conflict)

	fx2 := newSharingFixture(t)
	fx2.setPerm(t, fx2.b.ID, fx2.ann.ID, "viewer")
	fx2.s.limits[bookAnnotationWriteRate] = newLimiter(60)
	for i := 0; i < 60; i++ {
		wantStatus(t, callSession(t, fx2.s, fx2.annSess, "POST", annotationPath(fx2.deep.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 201)
	}
	wantError(t, callSession(t, fx2.s, fx2.annSess, "POST", annotationPath(fx2.deep.ID), map[string]any{"locator": "x", "color": "yellow", "quote": "q"}), 429, apierr.RateLimited)
}
