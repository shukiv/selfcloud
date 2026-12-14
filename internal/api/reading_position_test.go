// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
)

func TestReadingPositionRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	path := "/api/v1/nodes/" + fx.deep.ID + "/reading-position"
	first := callSession(t, fx.s, fx.annSess, "GET", path, nil)
	if first.Code != http.StatusOK || first.Body.String() != `{"locator":"","fraction":0}`+"\n" {
		t.Fatalf("empty answer %d %s", first.Code, first.Body.String())
	}
	put := func(locator string, fraction float64) *httptest.ResponseRecorder {
		return callSession(t, fx.s, fx.annSess, "PUT", path, map[string]any{"locator": locator, "fraction": fraction})
	}
	wantStatus(t, put("chapter-3", .42), 204)
	got := callSession(t, fx.s, fx.annSess, "GET", path, nil)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"locator":"chapter-3"`) || !strings.Contains(got.Body.String(), `"fraction":0.42`) || !strings.Contains(got.Body.String(), `"updated_at":`) {
		t.Fatalf("stored answer: %d %s", got.Code, got.Body.String())
	}
	for _, in := range []map[string]any{{"locator": "", "fraction": .2}, {"locator": strings.Repeat("x", 1025), "fraction": .2}, {"locator": "a\nb", "fraction": .2}, {"locator": "a\u0085b", "fraction": .2}, {"locator": "x", "fraction": -.01}, {"locator": "x", "fraction": 1.01}} {
		wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, in), 400)
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, map[string]any{"locator": "x"}), 400)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", "/api/v1/nodes/"+fx.b.ID+"/reading-position", map[string]any{"locator": "x", "fraction": .1}), 404)
	wantStatus(t, callSession(t, fx.s, fx.bobSess, "GET", path, nil), 404)
	wantStatus(t, callSession(t, fx.s, fx.bobSess, "PUT", path, map[string]any{"locator": "x", "fraction": .1}), 404)
	wantStatus(t, call(t, fx.s, "GET", path, fx.key, nil), 403)
	wantStatus(t, call(t, fx.s, "PUT", path, fx.key, map[string]any{"locator": "x", "fraction": .1}), 403)
	tok := mintFor(t, fx.s, fx.key, fx.acc.ID, map[string]any{"folders": []string{fx.fld.ID}, "user": fx.ann.ID})
	wantStatus(t, call(t, fx.s, "GET", path, tok, nil), 403)
	wantStatus(t, call(t, fx.s, "PUT", path, tok, map[string]any{"locator": "x", "fraction": .1}), 403)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, map[string]any{"locator": strings.Repeat("😀", 256), "fraction": 1}), 204)
}

func TestReadingPositionWriteRateLimit(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	path := "/api/v1/nodes/" + fx.deep.ID + "/reading-position"
	for i := 0; i < 60; i++ {
		wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, map[string]any{"locator": "x", "fraction": 0}), 204)
	}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, map[string]any{"locator": "x", "fraction": 0}), 429)
}

func TestReadingPositionRateLimitChargesUnreachableNodes(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.setPerm(t, fx.b.ID, fx.ann.ID, "viewer")
	fx.s.limits[readingPositionWriteRate] = newLimiter(1)
	path := "/api/v1/nodes/" + fx.sib.ID + "/reading-position"
	body := map[string]any{"locator": "x", "fraction": .25}
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, body), 404)
	wantStatus(t, callSession(t, fx.s, fx.annSess, "PUT", path, body), 429)
}

func TestReadingPositionUsesPublicURLFeature(t *testing.T) {
	t.Parallel()
	for _, publicURL := range []string{"", "https://drive.example.com"} {
		s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) {
			if publicURL != "" {
				c.PublicURL = publicURL
			}
		})
		if publicURL == "" {
			s.cfg.PublicURL = ""
		}
		got := decode[struct {
			Features []string `json:"features"`
		}](t, call(t, s, "GET", "/api/v1/info", "", nil)).Features
		if slices.Contains(got, featureEbookReader) != (publicURL != "") {
			t.Errorf("public_url %q features %v", publicURL, got)
		}
	}
}

func TestInfoNamesReaderOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, contentURL, want string
	}{
		{"public", "", "https://drive.example.com"},
		{"content", "https://files.example.test:9443", "https://files.example.test:9443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, func(c *config.Config) {
				c.PublicURL = "https://drive.example.com"
				c.ContentURL = tc.contentURL
			})
			got := decode[infoResponse](t, do(t, s.Handler(), "GET", "/api/v1/info"))
			if got.ReaderOrigin != tc.want {
				t.Errorf("reader_origin = %q, want %q", got.ReaderOrigin, tc.want)
			}
		})
	}
	s := newTestServer(t)
	s.cfg.PublicURL = ""
	got := do(t, s.Handler(), "GET", "/api/v1/info")
	if strings.Contains(got.Body.String(), `"reader_origin"`) {
		t.Errorf("reader_origin should be absent while ebook_reader is off: %s", got.Body.String())
	}
}
