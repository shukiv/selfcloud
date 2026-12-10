// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/mail"
)

// TestInfoNamesBrowserDecoderUntilTurnedOff: the in-browser decoder is on by default, and /info stops listing it the
// moment an admin turns browser_decoder.enabled off (decision 269).
func TestInfoNamesBrowserDecoderUntilTurnedOff(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	infoFeatures := func() []string {
		rec := call(t, s, "GET", "/api/v1/info", "", nil)
		wantStatus(t, rec, http.StatusOK)
		return decode[struct {
			Features []string `json:"features"`
		}](t, rec).Features
	}
	if got := infoFeatures(); !slices.Contains(got, featureBrowserDecoder) {
		t.Fatalf("features %v by default, want %s listed", got, featureBrowserDecoder)
	}
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"browser_decoder.enabled": false}), http.StatusOK)
	if got := infoFeatures(); slices.Contains(got, featureBrowserDecoder) {
		t.Errorf("features %v after turning the decoder off, want no %s", got, featureBrowserDecoder)
	}
}

// withOrigin sends a request with an Origin header and optional extra headers.
func withOrigin(s *Server, method, path, origin string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Origin", origin)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// wantAnyOrigin checks the signed-link CORS answer: any origin may read it, never with credentials (decision 269).
func wantAnyOrigin(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	hd := rec.Header()
	if hd.Get("Access-Control-Allow-Origin") != "*" || hd.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("%s: ACAO %q ACAC %q", what, hd.Get("Access-Control-Allow-Origin"), hd.Get("Access-Control-Allow-Credentials"))
	}
}

// TestSignedLinkAnswersAnyOrigin: the in-browser decoder's frame has an opaque origin and asks for a signed link with
// Origin: null. A link is a capability, so its answers carry ACAO * with the range headers exposed, never
// Access-Control-Allow-Credentials. A preflight for a Range request is answered without reading the token.
func TestSignedLinkAnswersAnyOrigin(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	f := newFolder(t, s, key, acc.ID, "Videos")
	doc := putNode(t, s, key, f.ID, "/clip.avi", alphabet)
	link := urlPath(t, makeLink(t, s, key, doc.ID, "").URL)

	got := withOrigin(s, http.MethodGet, link, "null", map[string]string{"Range": "bytes=0-3"})
	wantStatus(t, got, http.StatusPartialContent)
	if got.Body.String() != alphabet[:4] {
		t.Errorf("range body %q", got.Body.String())
	}
	wantAnyOrigin(t, "GET", got)
	for _, h := range []string{"Content-Range", "Content-Length", "Accept-Ranges", "ETag"} {
		if !strings.Contains(got.Header().Get("Access-Control-Expose-Headers"), h) {
			t.Errorf("exposed headers %q lack %s", got.Header().Get("Access-Control-Expose-Headers"), h)
		}
	}
	head := withOrigin(s, http.MethodHead, link, "null", nil)
	wantStatus(t, head, http.StatusOK)
	wantAnyOrigin(t, "HEAD", head)
	// A refusal is readable too, so a player can tell an ended link from a network failure.
	bad := withOrigin(s, http.MethodGet, "/api/v1/links/"+flipFirst(tokenOf(link)), "null", nil)
	wantError(t, bad, http.StatusNotFound, apierr.NotFound)
	wantAnyOrigin(t, "refusal", bad)

	pre := withOrigin(s, http.MethodOptions, link, "null",
		map[string]string{"Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "range"})
	wantStatus(t, pre, http.StatusNoContent)
	wantAnyOrigin(t, "preflight", pre)
	for k, v := range map[string]string{"Access-Control-Allow-Methods": "GET, HEAD", "Access-Control-Allow-Headers": "Range",
		"Access-Control-Max-Age": "600"} {
		if pre.Header().Get(k) != v {
			t.Errorf("preflight %s = %q, want %q", k, pre.Header().Get(k), v)
		}
	}
}

// TestOpaqueOriginGetsNoCORSFromTheAPI: only signed links answer Origin: null with CORS. Every cookie or key route gives
// it nothing to read, with or without cors.allowed_origins, and a state change from it is refused even with the session's
// cookie and CSRF token (decision 269's threat model).
func TestOpaqueOriginGetsNoCORSFromTheAPI(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*config.Config){
		"no cors":   func(*config.Config) {},
		"with cors": func(c *config.Config) { c.CORS.AllowedOrigins = []string{"https://app.example"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newAuthServer(t, &mail.Recorder{}, mutate)
			admin := adminKey(t, s)
			acc, key := newAccount(t, s, admin, "Acme")
			f := newFolder(t, s, key, acc.ID, "Videos")
			doc := putNode(t, s, key, f.ID, "/clip.avi", alphabet)
			_, sess := verifiedUser(t, s, key, acc.ID, "ann@example.com")

			for _, path := range []string{"/api/v1/info", "/api/v1/nodes/" + doc.ID} {
				rec := withOrigin(s, http.MethodGet, path, "null", map[string]string{"Authorization": "Bearer " + key})
				if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Errorf("GET %s from Origin null: ACAO %q ACAC %q", path, rec.Header().Get("Access-Control-Allow-Origin"),
						rec.Header().Get("Access-Control-Allow-Credentials"))
				}
			}
			pre := withOrigin(s, http.MethodOptions, "/api/v1/nodes/"+doc.ID, "null",
				map[string]string{"Access-Control-Request-Method": "DELETE"})
			if pre.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("preflight from Origin null: ACAO %q", pre.Header().Get("Access-Control-Allow-Origin"))
			}

			req := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/"+doc.ID+"/links", strings.NewReader("{}"))
			req.Header.Set("Origin", "null")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", sess.csrf)
			req.AddCookie(sess.cookie)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			// The session is refused outright: a session cookie from another site is never used, before the CSRF check.
			if e := wantError(t, rec, http.StatusUnauthorized, apierr.Unauthenticated); !strings.Contains(e.Message, "another site") {
				t.Errorf("POST from Origin null with the session: %q", e.Message)
			}
		})
	}
}
