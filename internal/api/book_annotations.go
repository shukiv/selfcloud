// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

const (
	bookAnnotationWriteRate = "annotations.write"
	bookAnnotationReadRate  = "annotations.read"
	maxBookAnnotations      = 5000
	// maxBookAnnotationsPerUser bounds one user's rows over all files; the per-file cap alone lets a user grow the DB.
	maxBookAnnotationsPerUser = 20000
	maxBookAnnotationPage     = 500
)

var ebookTypes = map[string]bool{
	"application/epub+zip":               true,
	"application/x-mobipocket-ebook":     true,
	"application/vnd.amazon.mobi8-ebook": true,
	"application/vnd.amazon.ebook":       true,
	"application/x-fictionbook+xml":      true,
	"application/vnd.comicbook+zip":      true,
}

var ebookExts = map[string]bool{".epub": true, ".mobi": true, ".azw3": true, ".azw": true, ".fb2": true, ".cbz": true}

// isEbook mirrors kindOf in web/src/lib/files/kind.ts: a known ebook type, or a generic type with an ebook extension.
func isEbook(mime, name string) bool {
	base, _, _ := strings.Cut(mime, ";")
	base = strings.ToLower(strings.TrimSpace(base))
	if ebookTypes[base] {
		return true
	}
	return (base == "" || base == "application/octet-stream") && ebookExts[strings.ToLower(path.Ext(name))] && strings.LastIndex(name, ".") > 0
}

func bookAnnotationCaller(p *auth.Principal) error {
	if err := userCaller(p, "ebook highlights and notes"); err != nil {
		return err
	}
	if p.Token != nil {
		return apierr.New(apierr.Forbidden, "a delegated token cannot access ebook highlights and notes; only the signed-in user does")
	}
	return nil
}

type bookAnnotationCreateBody struct {
	Locator string `json:"locator"`
	Color   string `json:"color"`
	Quote   string `json:"quote"`
	Note    string `json:"note"`
}

type bookAnnotationPatchBody struct {
	Color *string `json:"color"`
	Note  *string `json:"note"`
}

type bookAnnotationJSON struct {
	ID        string    `json:"id"`
	Locator   string    `json:"locator"`
	Color     string    `json:"color"`
	Quote     string    `json:"quote"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type bookAnnotationListJSON struct {
	Annotations []bookAnnotationJSON `json:"annotations"`
	NextCursor  string               `json:"next_cursor,omitempty"`
}

func bookAnnotationJSONOf(a store.BookAnnotation) bookAnnotationJSON {
	return bookAnnotationJSON{ID: a.ID, Locator: a.Locator, Color: a.Color, Quote: a.Quote, Note: a.Note, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
}

// bookAnnotationFile keeps all annotation routes bound to a reachable file.
func bookAnnotationFile(ctx context.Context, rd accessReader, p *auth.Principal, nodeID string) (*store.Node, error) {
	n, _, err := nodeAccessWith(ctx, rd, p, nodeID)
	if err != nil {
		return nil, err
	}
	if n.Kind != store.KindFile {
		return nil, nodeNotFound()
	}
	return n, nil
}

func (s *Server) handleListBookAnnotations(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := bookAnnotationCaller(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	if err := s.rateLimit(bookAnnotationReadRate, p.UserID); err != nil {
		return err
	}
	if _, err := bookAnnotationFile(r.Context(), s.store, p, nodeID); err != nil {
		return err
	}
	limit := maxBookAnnotationPage
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxBookAnnotationPage {
			return apierr.Newf(apierr.InvalidRequest, "limit must be between 1 and %d", maxBookAnnotationPage)
		}
		limit = n
	}
	scope := p.UserID + "\x00" + nodeID
	var afterMS int64
	var afterID string
	if tok := r.URL.Query().Get("cursor"); tok != "" {
		plain, err := s.openListCursor("annotations", scope, tok)
		if err != nil {
			return listCursorBad
		}
		ms, id, ok := strings.Cut(plain, ":")
		n, perr := strconv.ParseInt(ms, 10, 64)
		if !ok || perr != nil || n < 0 || strconv.FormatInt(n, 10) != ms || !strings.HasPrefix(id, "ann_") {
			return listCursorBad
		}
		afterMS, afterID = n, id
	}
	rows, err := s.store.BookAnnotationsPage(r.Context(), p.UserID, nodeID, afterMS, afterID, limit+1)
	if err != nil {
		return err
	}
	out := bookAnnotationListJSON{Annotations: make([]bookAnnotationJSON, 0, len(rows))}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		out.NextCursor, err = s.sealListCursor("annotations", scope, strconv.FormatInt(last.CreatedAt.UnixMilli(), 10)+":"+last.ID)
		if err != nil {
			return err
		}
	}
	for _, a := range rows {
		out.Annotations = append(out.Annotations, bookAnnotationJSONOf(a))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) handleCreateBookAnnotation(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := bookAnnotationCaller(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	if err := s.rateLimit(bookAnnotationWriteRate, p.UserID); err != nil {
		return err
	}
	var in bookAnnotationCreateBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if err := validateAnnotationLocator(in.Locator); err != nil {
		return err
	}
	if !validAnnotationColor(in.Color) {
		return apierr.New(apierr.InvalidRequest, "color must be yellow, green, blue, or pink")
	}
	if err := validateAnnotationText("quote", in.Quote, 1, 1000); err != nil {
		return err
	}
	if err := validateAnnotationText("note", in.Note, 0, 4000); err != nil {
		return err
	}
	ctx := r.Context()
	at := store.Now()
	a := store.BookAnnotation{ID: id.New("ann"), Locator: in.Locator, Color: in.Color, Quote: in.Quote, Note: in.Note, CreatedAt: at, UpdatedAt: at}
	s.atWrite()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		n, err := bookAnnotationFile(ctx, tx, p, nodeID)
		if err != nil {
			return err
		}
		if !isEbook(n.MimeType, n.Name) {
			return apierr.New(apierr.InvalidRequest, "highlights and notes are only for ebooks")
		}
		count, err := tx.BookAnnotationCountIn(ctx, p.UserID, nodeID)
		if err != nil {
			return err
		}
		if count >= maxBookAnnotations {
			return apierr.Newf(apierr.Conflict, "you may keep at most %d annotations in an ebook; delete some first", maxBookAnnotations)
		}
		total, err := tx.BookAnnotationCountOfUser(ctx, p.UserID)
		if err != nil {
			return err
		}
		if total >= maxBookAnnotationsPerUser {
			return apierr.Newf(apierr.Conflict, "you may keep at most %d highlights and notes in all; delete some first", maxBookAnnotationsPerUser)
		}
		return tx.AddBookAnnotation(ctx, n.AccountID, p.UserID, nodeID, a, at)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, bookAnnotationJSONOf(a))
	return nil
}

func (s *Server) handlePatchBookAnnotation(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := bookAnnotationCaller(p); err != nil {
		return err
	}
	nodeID, annotationID := r.PathValue("nod"), r.PathValue("ann")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	if !id.Valid("ann", annotationID) {
		return notFound("annotation")
	}
	if err := s.rateLimit(bookAnnotationWriteRate, p.UserID); err != nil {
		return err
	}
	var in bookAnnotationPatchBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if in.Color == nil && in.Note == nil {
		return apierr.New(apierr.InvalidRequest, "at least one of color or note must be present")
	}
	if in.Color != nil && !validAnnotationColor(*in.Color) {
		return apierr.New(apierr.InvalidRequest, "color must be yellow, green, blue, or pink")
	}
	if in.Note != nil {
		if err := validateAnnotationText("note", *in.Note, 0, 4000); err != nil {
			return err
		}
	}
	ctx := r.Context()
	at := store.Now()
	s.atWrite()
	var updated store.BookAnnotation
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if _, err := bookAnnotationFile(ctx, tx, p, nodeID); err != nil {
			return err
		}
		var found bool
		var err error
		updated, found, err = tx.UpdateBookAnnotation(ctx, p.UserID, nodeID, annotationID, in.Color, in.Note, at)
		if err != nil {
			return err
		}
		if !found {
			return notFound("annotation")
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, bookAnnotationJSONOf(updated))
	return nil
}

func (s *Server) handleDeleteBookAnnotation(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := bookAnnotationCaller(p); err != nil {
		return err
	}
	nodeID, annotationID := r.PathValue("nod"), r.PathValue("ann")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	if !id.Valid("ann", annotationID) {
		return notFound("annotation")
	}
	if err := s.rateLimit(bookAnnotationWriteRate, p.UserID); err != nil {
		return err
	}
	ctx := r.Context()
	s.atWrite()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		if _, err := bookAnnotationFile(ctx, tx, p, nodeID); err != nil {
			return err
		}
		found, err := tx.DeleteBookAnnotation(ctx, p.UserID, nodeID, annotationID)
		if err != nil {
			return err
		}
		if !found {
			return notFound("annotation")
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// validateAnnotationLocator keeps stored locators bounded and free of controls.
func validateAnnotationLocator(value string) error {
	if !utf8.ValidString(value) || len(value) < 1 || len(value) > 1024 {
		return apierr.New(apierr.InvalidRequest, "locator must be 1 to 1024 bytes")
	}
	for _, c := range value {
		if c <= 0x1f || c >= 0x7f && c <= 0x9f {
			return apierr.New(apierr.InvalidRequest, "locator must not contain control characters")
		}
	}
	return nil
}

// validAnnotationColor rejects colors outside the reader's fixed palette.
func validAnnotationColor(color string) bool {
	switch color {
	case "yellow", "green", "blue", "pink":
		return true
	default:
		return false
	}
}

// validateAnnotationText bounds quote and note text while allowing only line breaks and tabs.
func validateAnnotationText(field, value string, min, max int) error {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) < min || utf8.RuneCountInString(value) > max {
		return apierr.Newf(apierr.InvalidRequest, "%s must be from %d to %d characters", field, min, max)
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return apierr.Newf(apierr.InvalidRequest, "%s may contain only newline and tab control characters", field)
		}
	}
	return nil
}
