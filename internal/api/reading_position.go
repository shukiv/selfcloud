// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"math"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// readingPositionWriteRate limits writes of the signed-in user's ebook position.
const readingPositionWriteRate = "reading.write"

// readingPositionCaller is the caller of the reading-position routes: the signed-in user, and no delegated token.
func readingPositionCaller(p *auth.Principal) error {
	if err := userCaller(p, "a place in an ebook"); err != nil {
		return err
	}
	if p.Token != nil {
		return apierr.New(apierr.Forbidden, "a delegated token has no place in an ebook; only the signed-in user does")
	}
	return nil
}

// readingPositionBody is a requested ebook position.
type readingPositionBody struct {
	Locator  string   `json:"locator"`
	Fraction *float64 `json:"fraction"`
}

// readingPositionAnswer is the caller's ebook position; updated_at is absent when none is stored.
type readingPositionAnswer struct {
	Locator   string     `json:"locator"`
	Fraction  float64    `json:"fraction"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// handleGetReadingPosition answers the place the signed-in user stopped at in an ebook they reach.
func (s *Server) handleGetReadingPosition(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := readingPositionCaller(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	n, _, err := nodeAccessWith(r.Context(), s.store, p, nodeID)
	if err != nil {
		return err
	}
	if n.Kind != store.KindFile {
		return nodeNotFound()
	}
	got, found, err := s.store.ReadingPositionOf(r.Context(), p.UserID, nodeID)
	if err != nil {
		return err
	}
	if !found {
		writeJSON(w, http.StatusOK, readingPositionAnswer{})
		return nil
	}
	at := got.UpdatedAt
	writeJSON(w, http.StatusOK, readingPositionAnswer{Locator: got.Locator, Fraction: got.Fraction, UpdatedAt: &at})
	return nil
}

// handlePutReadingPosition stores the place the signed-in user stopped at in an ebook they reach.
func (s *Server) handlePutReadingPosition(w http.ResponseWriter, r *http.Request) error {
	p := principalOf(r)
	if err := readingPositionCaller(p); err != nil {
		return err
	}
	nodeID := r.PathValue("nod")
	if !id.Valid("nod", nodeID) {
		return nodeNotFound()
	}
	if err := s.rateLimit(readingPositionWriteRate, p.UserID); err != nil {
		return err
	}
	var in readingPositionBody
	if err := decodeJSON(w, r, &in); err != nil {
		return err
	}
	if !utf8.ValidString(in.Locator) || len(in.Locator) < 1 || len(in.Locator) > 1024 {
		return apierr.New(apierr.InvalidRequest, "locator must be 1 to 1024 bytes")
	}
	for _, c := range in.Locator {
		if c <= 0x1f || c >= 0x7f && c <= 0x9f {
			return apierr.New(apierr.InvalidRequest, "locator must not contain control characters")
		}
	}
	if in.Fraction == nil || math.IsNaN(*in.Fraction) || math.IsInf(*in.Fraction, 0) ||
		*in.Fraction < 0 || *in.Fraction > 1 {
		return apierr.New(apierr.InvalidRequest, "fraction must be a finite number from 0 to 1")
	}
	ctx := r.Context()
	s.atWrite()
	err := s.store.Write(ctx, func(tx *store.Tx) error {
		n, _, err := nodeAccessWith(ctx, tx, p, nodeID)
		if err != nil {
			return err
		}
		if n.Kind != store.KindFile {
			return nodeNotFound()
		}
		return tx.SetReadingPosition(ctx, n.AccountID, p.UserID, nodeID,
			store.ReadingPosition{Locator: in.Locator, Fraction: *in.Fraction}, store.Now())
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
