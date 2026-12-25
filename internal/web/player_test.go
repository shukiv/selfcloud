// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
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

// playerEncodedFiles is playerFiles with the build's variants of two files: the decoder script and one WebAssembly decoder.
func playerEncodedFiles() fstest.MapFS {
	files := playerFiles()
	files["player/protocol.js"] = &fstest.MapFile{Data: []byte("export const x = 1;")}
	files["player/frame.js.br"] = &fstest.MapFile{Data: []byte("br-frame")}
	files["player/frame.js.gz"] = &fstest.MapFile{Data: []byte("gz-frame")}
	files["player/lm-1.4.0/avplayer.js.br"] = &fstest.MapFile{Data: []byte("br-avplayer")}
	files["player/lm-1.4.0/decode/mpeg4-simd.wasm.br"] = &fstest.MapFile{Data: []byte("br-wasm")}
	return files
}

func playerGet(t *testing.T, h *Handler, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestPlayerFilesCarryAnETag: every player file but the frame page has a strong validator, a variant has its own, and a
// matching If-None-Match is answered 304 with no body. The frame page has none: its policy is built for each request.
func TestPlayerFilesCarryAnETag(t *testing.T) {
	h := newTestHandler(t, playerEncodedFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	if got := get(t, h, http.MethodGet, "/player/frame.html").Header().Get("ETag"); got != "" {
		t.Errorf("frame.html has the ETag %q", got)
	}
	tags := map[string]string{}
	for _, target := range []string{"/player/frame.js", "/player/lm-1.4.0/avplayer.js", "/player/lm-1.4.0/decode/mpeg4-simd.wasm"} {
		rec := get(t, h, http.MethodGet, target)
		tag := rec.Header().Get("ETag")
		if len(tag) != 66 || tag[0] != '"' || tag[65] != '"' {
			t.Fatalf("%s: ETag %q is not a strong SHA-256 validator", target, tag)
		}
		tags[target] = tag
		if got := get(t, h, http.MethodGet, target).Header().Get("ETag"); got != tag {
			t.Errorf("%s: the ETag changed between requests: %q, %q", target, tag, got)
		}
		again := playerGet(t, h, target, map[string]string{"If-None-Match": tag})
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
			t.Errorf("%s: matching If-None-Match: %d, %d body bytes, ETag %q", target, again.Code, again.Body.Len(), again.Header().Get("ETag"))
		}
		other := playerGet(t, h, target, map[string]string{"If-None-Match": `"other"`})
		if other.Code != http.StatusOK {
			t.Errorf("%s: other If-None-Match: %d", target, other.Code)
		}
	}
	// A variant has its own validator, and a 304 for it names it.
	br := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "br"})
	brTag := br.Header().Get("ETag")
	if brTag == "" || brTag == tags["/player/frame.js"] {
		t.Errorf("the br variant's ETag %q is empty or the plain file's %q", brTag, tags["/player/frame.js"])
	}
	gz := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "gzip"})
	if gzTag := gz.Header().Get("ETag"); gzTag == "" || gzTag == brTag || gzTag == tags["/player/frame.js"] {
		t.Errorf("the gzip variant's ETag %q is empty or equal to another", gzTag)
	}
	nm := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "br", "If-None-Match": brTag})
	if nm.Code != http.StatusNotModified || nm.Body.Len() != 0 {
		t.Errorf("br variant with its ETag: %d, %d body bytes", nm.Code, nm.Body.Len())
	}
	// The plain file's validator does not match the variant.
	if rec := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "br", "If-None-Match": tags["/player/frame.js"]}); rec.Code != http.StatusOK {
		t.Errorf("br variant with the plain ETag: %d", rec.Code)
	}
	// The headers stay as they were.
	rec := get(t, h, http.MethodGet, "/player/lm-1.4.0/avplayer.js")
	if rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("headers changed: %v", rec.Header())
	}
}

// TestPlayerFilesAreSentPrecompressed: a br or gzip request for a file that has a variant gets it, with Vary; a file with
// none is sent as it is; a Range request gets the plain file.
func TestPlayerFilesAreSentPrecompressed(t *testing.T) {
	h := newTestHandler(t, playerEncodedFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	for target, want := range map[string]string{
		"/player/lm-1.4.0/avplayer.js":            "br-avplayer",
		"/player/lm-1.4.0/decode/mpeg4-simd.wasm": "br-wasm",
		"/player/frame.js":                        "br-frame",
	} {
		rec := playerGet(t, h, target, map[string]string{"Accept-Encoding": "gzip, br"})
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "br" || rec.Body.String() != want ||
			rec.Header().Get("Vary") != "Accept-Encoding" || rec.Header().Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Errorf("%s: %d encoding %q vary %q length %q body %q", target, rec.Code, rec.Header().Get("Content-Encoding"),
				rec.Header().Get("Vary"), rec.Header().Get("Content-Length"), rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got == "" || got == "application/octet-stream" {
			t.Errorf("%s: type %q", target, got)
		}
	}
	if rec := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "gzip"}); rec.Body.String() != "gz-frame" ||
		rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("gzip: %q %q", rec.Header().Get("Content-Encoding"), rec.Body.String())
	}
	// No coding taken: the file as it is, still with Vary.
	rec := playerGet(t, h, "/player/frame.js", nil)
	if rec.Body.String() != "'use strict';" || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("identity: %q %q vary %q", rec.Body.String(), rec.Header().Get("Content-Encoding"), rec.Header().Get("Vary"))
	}
	// A file with no variant is sent as it is, with no Vary.
	rec = playerGet(t, h, "/player/protocol.js", map[string]string{"Accept-Encoding": "br"})
	if rec.Code != http.StatusOK || rec.Body.String() != "export const x = 1;" || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") != "" {
		t.Errorf("no variant: encoding %q vary %q", rec.Header().Get("Content-Encoding"), rec.Header().Get("Vary"))
	}
}

// TestPlayerRangeGetsThePlainFile: a Range request is answered from the file as it is, never from a variant.
func TestPlayerRangeGetsThePlainFile(t *testing.T) {
	h := newTestHandler(t, playerEncodedFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	rec := playerGet(t, h, "/player/frame.js", map[string]string{"Accept-Encoding": "br", "Range": "bytes=0-5"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "'use s" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("range: %d %q encoding %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("range: vary %q", rec.Header().Get("Vary"))
	}
	plain := get(t, h, http.MethodGet, "/player/frame.js").Header().Get("ETag")
	if rec.Header().Get("ETag") != plain {
		t.Errorf("range: ETag %q, want the plain file's %q", rec.Header().Get("ETag"), plain)
	}
}

// TestPlayerVariantsAreNotFilesToAskFor: a variant asked for by name is 404, as it is for an asset.
func TestPlayerVariantsAreNotFilesToAskFor(t *testing.T) {
	h := newTestHandler(t, playerEncodedFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: decoderOn})
	for _, target := range []string{"/player/frame.js.br", "/player/frame.js.gz", "/player/lm-1.4.0/avplayer.js.br",
		"/player/lm-1.4.0/decode/mpeg4-simd.wasm.br"} {
		if rec := get(t, h, http.MethodGet, target); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "br-") {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Body.String())
		}
	}
}

// TestPlayerOffStaysClosedWithVariants: with the decoder off every path is 404, the variants and validators included.
func TestPlayerOffStaysClosedWithVariants(t *testing.T) {
	h := newTestHandler(t, playerEncodedFiles(), Options{PublicURL: "https://drive.example", BrowserDecoder: func() bool { return false }})
	for _, target := range []string{"/player/frame.html", "/player/frame.js", "/player/frame.js.br", "/player/lm-1.4.0/avplayer.js",
		"/player/lm-1.4.0/decode/mpeg4-simd.wasm", "/player/lm-1.4.0/decode/mpeg4-simd.wasm.br"} {
		rec := playerGet(t, h, target, map[string]string{"Accept-Encoding": "br"})
		if rec.Code != http.StatusNotFound || rec.Header().Get("ETag") != "" || rec.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: %d ETag %q encoding %q", target, rec.Code, rec.Header().Get("ETag"), rec.Header().Get("Content-Encoding"))
		}
	}
}
