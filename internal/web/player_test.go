// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// playerFiles is a build with the player's files: the frame page and its script, and a versioned decoder folder.
func playerFiles() fstest.MapFS {
	files := testFiles()
	files["player/frame.html"] = &fstest.MapFile{Data: []byte("<!doctype html><title>player</title>")}
	files["player/frame.js"] = &fstest.MapFile{Data: []byte("'use strict';")}
	files["player/lm-1.4.0/avplayer.js"] = &fstest.MapFile{Data: []byte("var AVPlayer;")}
	files["player/lm-1.4.0/decode/mpeg4-simd.wasm"] = &fstest.MapFile{Data: []byte("\x00asm\x01\x00\x00\x00")}
	files["player/.hidden.js"] = &fstest.MapFile{Data: []byte("hidden")}
	return files
}

func decoderOn() bool { return true }

// TestPlayerFrameHasItsOwnPolicy: the frame page gets the sandboxed policy, the only one with WebAssembly and blob:
// workers, whose fetches reach only the signed links and the player's files (decision 269). It is checked again on each
// load, and a document carries no CORS header.
func TestPlayerFrameHasItsOwnPolicy(t *testing.T) {
	h := newTestHandler(t, playerFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	rec := get(t, h, http.MethodGet, "/player/frame.html")
	if rec.Code != http.StatusOK || rec.Body.String() != "<!doctype html><title>player</title>" {
		t.Fatalf("frame: %d %q", rec.Code, rec.Body.String())
	}
	want := "sandbox allow-scripts; default-src 'none'; script-src https://drive.example/player/ blob: 'wasm-unsafe-eval'" +
		"; worker-src blob:; connect-src https://drive.example/api/v1/links/ https://drive.example/player/" +
		"; img-src blob: data:; media-src blob:; style-src https://drive.example/player/" +
		"; frame-ancestors https://drive.example; base-uri 'none'; form-action 'none'"
	hd := rec.Header()
	if got := hd.Get("Content-Security-Policy"); got != want {
		t.Errorf("policy:\n got %s\nwant %s", got, want)
	}
	for k, v := range map[string]string{"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-cache",
		"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "",
		"Access-Control-Allow-Origin": "", "Access-Control-Allow-Credentials": ""} {
		if got := hd.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// The app page keeps its own policy: no WebAssembly, no blob: workers.
	app := get(t, h, http.MethodGet, "/").Header().Get("Content-Security-Policy")
	if strings.Contains(app, "wasm-unsafe-eval") || strings.Contains(app, "worker-src blob:") || strings.Contains(app, "script-src 'self' blob:") {
		t.Errorf("the app policy allows the decoder: %s", app)
	}
}

// TestPlayerFramePolicyNamesTheContentOriginAndTheHosts: signed links come from content_url when it is set, so the frame
// fetches them only there; a host that may frame the app page (decision 197) may frame the player too, as every ancestor
// is checked.
func TestPlayerFramePolicyNamesTheContentOriginAndTheHosts(t *testing.T) {
	h := newTestHandler(t, playerFiles(), Options{PublicURL: "https://drive.example", ContentURL: "https://content.example/",
		BrowserDecoder: decoderOn, FrameAncestors: func(*http.Request) []string { return []string{"https://host.example"} }})
	got := get(t, h, http.MethodGet, "/player/frame.html").Header().Get("Content-Security-Policy")
	want := "sandbox allow-scripts; default-src 'none'; script-src https://drive.example/player/ blob: 'wasm-unsafe-eval'" +
		"; worker-src blob:; connect-src https://content.example/api/v1/links/ https://drive.example/player/" +
		"; img-src blob: data:; media-src blob:; style-src https://drive.example/player/" +
		"; frame-ancestors https://drive.example https://host.example; base-uri 'none'; form-action 'none'"
	if got != want {
		t.Errorf("policy:\n got %s\nwant %s", got, want)
	}
}

// TestPlayerFilesAnyOriginMayRead: the opaque frame asks with Origin: null, so the player's files carry ACAO *, never with
// credentials. The versioned folder is cached for good; the frame's own script is checked again each time.
func TestPlayerFilesAnyOriginMayRead(t *testing.T) {
	h := newTestHandler(t, playerFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	for target, want := range map[string][2]string{
		"/player/lm-1.4.0/decode/mpeg4-simd.wasm": {"application/wasm", "public, max-age=31536000, immutable"},
		"/player/lm-1.4.0/avplayer.js":            {"text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		"/player/frame.js":                        {"text/javascript; charset=utf-8", "no-cache"},
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Origin", "null")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		hd := rec.Header()
		if rec.Code != http.StatusOK || hd.Get("Content-Type") != want[0] || hd.Get("Cache-Control") != want[1] {
			t.Errorf("%s: %d type %q cache %q", target, rec.Code, hd.Get("Content-Type"), hd.Get("Cache-Control"))
		}
		if hd.Get("Access-Control-Allow-Origin") != "*" || hd.Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("%s: ACAO %q ACAC %q", target, hd.Get("Access-Control-Allow-Origin"), hd.Get("Access-Control-Allow-Credentials"))
		}
		if hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", target)
		}
	}
	// Nothing outside /player/ gains the header.
	for _, target := range []string{"/", "/assets/app-abc123.js", "/fonts-OFL.txt"} {
		if got := get(t, h, http.MethodGet, target).Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s: ACAO %q", target, got)
		}
	}
}

// TestPlayerOffAnswers404: while browser_decoder.enabled is off every player path is 404, read per request, so turning it
// off stops a page that is already open from loading the decoders. A nil hook, or no public_url, is off too.
func TestPlayerOffAnswers404(t *testing.T) {
	enabled := true
	h := newTestHandler(t, playerFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: func() bool { return enabled }})
	targets := []string{"/player/frame.html", "/player/frame.js", "/player/lm-1.4.0/decode/mpeg4-simd.wasm"}
	for _, target := range targets {
		if rec := get(t, h, http.MethodGet, target); rec.Code != http.StatusOK {
			t.Fatalf("on: %s = %d", target, rec.Code)
		}
	}
	enabled = false
	for _, target := range targets {
		rec := get(t, h, http.MethodGet, target)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Access-Control-Allow-Origin") != "" ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("off: %s = %d ACAO %q cache %q", target, rec.Code, rec.Header().Get("Access-Control-Allow-Origin"),
				rec.Header().Get("Cache-Control"))
		}
	}
	for name, opts := range map[string]Options{
		"nil hook":      {PublicURL: "https://drive.example"},
		"no public_url": {BrowserDecoder: decoderOn},
	} {
		h := newTestHandler(t, playerFiles(), opts)
		if rec := get(t, h, http.MethodGet, "/player/frame.html"); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

// TestPlayerNeverFallsBackToTheApp: a player path with no file, or one not in its own clean form, is 404 and never the app
// page.
func TestPlayerNeverFallsBackToTheApp(t *testing.T) {
	h := newTestHandler(t, playerFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	for _, target := range []string{
		"/player", "/player/", "/player/missing.js", "/player/lm-1.4.0/", "/player/.hidden.js",
		"/player/lm-1.4.0/../frame.html", "/player//frame.html", "/player/%2e%2e/index.html", "/player/lm-1.4.0/%2e%2e/frame.js",
		"/player/frame%2ejs", `/player/lm-1.4.0\avplayer.js`, "/player/../index.html",
	} {
		rec := get(t, h, http.MethodGet, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "csp-nonce") || rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: answered with the app page or CORS", target)
		}
	}
}
