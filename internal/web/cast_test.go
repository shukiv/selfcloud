// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCastFrame(t *testing.T) {
	enabled := false
	h := newTestHandler(t, testFiles(), Options{PublicURL: "https://drive.example", Chromecast: func() bool { return enabled },
		FrameAncestors: func(*http.Request) []string { return []string{"https://host.example"} }})
	app := func() string {
		r := get(t, h, http.MethodGet, "/")
		if strings.Contains(r.Body.String(), "gstatic") {
			t.Error("sender in app page")
		}
		return strings.ReplaceAll(r.Header().Get("Content-Security-Policy"), nonceIn(t, r.Body.String()), "NONCE")
	}
	off := app()
	for _, p := range []string{"/cast", "/cast/", "/cast/frame.html", "/cast/frame.js", "/cast/frame.css", "/cast/unknown.js"} {
		if r := get(t, h, http.MethodGet, p); r.Code != 404 {
			t.Errorf("%s while off: %d", p, r.Code)
		}
	}
	enabled = true
	if on := app(); off != on || strings.Contains(on, "gstatic") {
		t.Errorf("app policy changed: %q -> %q", off, on)
	}
	policy := "default-src 'none'; script-src 'self' https://www.gstatic.com/cv/js/sender/v1/ https://www.gstatic.com/cast/sdk/libs/sender/1.0/ https://www.gstatic.com/eureka/clank/; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors https://drive.example https://host.example; sandbox allow-scripts allow-presentation"
	for _, p := range []string{"/cast/frame.html", "/cast/frame.js", "/cast/frame.css"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		for _, code := range []int{200, 304} {
			r := httptest.NewRecorder()
			h.ServeHTTP(r, req)
			if r.Code != code || strings.Contains(r.Body.String(), "nonce=") {
				t.Fatalf("%s: got %d, want %d without nonce", p, r.Code, code)
			}
			for k, v := range map[string]string{"Content-Security-Policy": policy, "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Cache-Control": "no-store"} {
				if got := r.Header().Get(k); got != v {
					t.Errorf("%s %d: %s = %q, want %q", p, code, k, got, v)
				}
			}
			req.Header.Set("If-None-Match", r.Header().Get("ETag"))
		}
		enabled = false
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != 404 {
			t.Errorf("%s after disabling: %d", p, r.Code)
		}
		enabled = true
	}
}
