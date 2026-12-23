// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func readerFiles() fstest.MapFS {
	files := testFiles()
	files["reader/frame.html"] = &fstest.MapFile{Data: []byte(`<meta name="selfcloud-parent-origin" content="__SELFCLOUD_READER_PARENT_ORIGIN__"><title>reader</title>`)}
	files["reader/frame.js"] = &fstest.MapFile{Data: []byte("export {};")}
	files["reader/foliate-c5685743/view.js"] = &fstest.MapFile{Data: []byte("export {}; ")}
	files["reader/foliate-c5685743/vendor/zip.js"] = &fstest.MapFile{Data: []byte("export {};")}
	files["reader/.hidden.js"] = &fstest.MapFile{Data: []byte("hidden")}
	return files
}

func readerGet(t *testing.T, h *Handler, target, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReaderFramePolicy(t *testing.T) {
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "https://drive.example"})
	rec := readerGet(t, h, "/reader/frame.html", "drive.example")
	want := "sandbox allow-scripts allow-same-origin; default-src 'none'; script-src https://drive.example/reader/" +
		"; style-src https://drive.example/reader/ 'unsafe-inline' blob:; img-src blob: data:; font-src blob: data:;" +
		" media-src blob:; frame-src blob:; child-src blob:; connect-src blob:; frame-ancestors https://drive.example;" +
		" base-uri 'none'; form-action 'none'"
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != want ||
		!strings.Contains(rec.Body.String(), `content="https://drive.example"`) || strings.Contains(rec.Body.String(), readerParentPlaceholder) {
		t.Fatalf("frame: %d policy %q body %q", rec.Code, rec.Header().Get("Content-Security-Policy"), rec.Body.String())
	}
	for key, value := range map[string]string{"Cache-Control": "no-cache", "Content-Type": "text/html; charset=utf-8",
		"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": ""} {
		if got := rec.Header().Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
}

func TestReaderUsesContentOriginAndHostAncestors(t *testing.T) {
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "https://drive.example", ContentURL: "https://content.example/base/",
		FrameAncestors: func(*http.Request) []string { return []string{"https://host.example"} }})
	if rec := readerGet(t, h, "/reader/frame.html", "drive.example"); rec.Code != http.StatusNotFound {
		t.Fatalf("main host served reader: %d", rec.Code)
	}
	rec := readerGet(t, h, "/reader/frame.html", "content.example")
	want := "sandbox allow-scripts allow-same-origin; default-src 'none'; script-src https://content.example/reader/" +
		"; style-src https://content.example/reader/ 'unsafe-inline' blob:; img-src blob: data:; font-src blob: data:;" +
		" media-src blob:; frame-src blob:; child-src blob:; connect-src blob:;" +
		" frame-ancestors https://drive.example https://host.example; base-uri 'none'; form-action 'none'"
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != want ||
		!strings.Contains(rec.Body.String(), `content="https://drive.example"`) || strings.Contains(rec.Body.String(), readerParentPlaceholder) {
		t.Fatalf("content host: %d policy %q body %q", rec.Code, rec.Header().Get("Content-Security-Policy"), rec.Body.String())
	}
	if rec := readerGet(t, h, "/reader/frame.html", "content.example:444"); rec.Code != http.StatusNotFound {
		t.Errorf("wrong content port served reader: %d", rec.Code)
	}
	for _, host := range []string{"CONTENT.EXAMPLE", "CONTENT.EXAMPLE:443"} {
		if rec := readerGet(t, h, "/reader/frame.html", host); rec.Code != http.StatusOK {
			t.Errorf("canonical content host %q: %d", host, rec.Code)
		}
	}
}

func TestReaderMatchesHTTPDefaultPortOnMainOrigin(t *testing.T) {
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "http://drive.example"})
	if rec := readerGet(t, h, "/reader/frame.html", "DRIVE.EXAMPLE:80"); rec.Code != http.StatusOK {
		t.Fatalf("default HTTP port and case were not normalized: %d", rec.Code)
	}
}

func TestReaderFilesHaveCorsHeadersAndImmutableCache(t *testing.T) {
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "https://drive.example", ContentURL: "https://content.example"})
	for target, want := range map[string][2]string{
		"/reader/foliate-c5685743/view.js":       {"text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		"/reader/foliate-c5685743/vendor/zip.js": {"text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		"/reader/frame.js":                       {"text/javascript; charset=utf-8", "no-cache"},
	} {
		rec := readerGet(t, h, target, "content.example")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != want[0] || rec.Header().Get("Cache-Control") != want[1] {
			t.Errorf("%s: %d type %q cache %q", target, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" || rec.Header().Get("X-Frame-Options") != "DENY" ||
			rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: required asset headers missing: %v", target, rec.Header())
		}
	}
}

func TestReaderRejectsMissingUncleanAndWrongHostPaths(t *testing.T) {
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "https://drive.example", ContentURL: "https://content.example"})
	for _, target := range []string{"/reader", "/reader/", "/reader/missing.js", "/reader/.hidden.js", "/reader/../index.html",
		"/reader/foliate-c5685743/../frame.js", "/reader//frame.js", "/reader/%2e%2e/index.html", "/reader/frame%2ejs",
		`/reader/foliate-c5685743\view.js`} {
		rec := readerGet(t, h, target, "content.example")
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<title>app</title>") {
			t.Errorf("%q: %d %q", target, rec.Code, rec.Body.String())
		}
	}
	if rec := readerGet(t, h, "/reader/frame.html", "drive.example"); rec.Code != http.StatusNotFound {
		t.Errorf("main host: %d", rec.Code)
	}
	if rec := readerGet(t, h, "/reader/frame.html", "other.example"); rec.Code != http.StatusNotFound {
		t.Errorf("other host: %d", rec.Code)
	}
}

func TestReaderRequiresPublicOrigin(t *testing.T) {
	for name, opts := range map[string]Options{
		"no public origin": {ContentURL: "https://content.example"},
		"no urls":          {},
	} {
		h := newTestHandler(t, readerFiles(), opts)
		for _, host := range []string{"drive.example", "content.example"} {
			if rec := readerGet(t, h, "/reader/frame.html", host); rec.Code != http.StatusNotFound {
				t.Errorf("%s at %s: %d", name, host, rec.Code)
			}
		}
	}
}

// TestReaderFrameQueryReachesTheHook: a query string does not stop the frame page, and the hook sees it; another
// reader file never asks the hook and stays unframable.
func TestReaderFrameQueryReachesTheHook(t *testing.T) {
	var seen []string
	h := newTestHandler(t, readerFiles(), Options{PublicURL: "https://drive.example", ContentURL: "https://content.example",
		FrameAncestors: func(r *http.Request) []string {
			seen = append(seen, r.URL.RequestURI())
			return []string{"https://host.example"}
		}})
	rec := readerGet(t, h, "/reader/frame.html?frame=acc_x", "content.example")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors https://drive.example https://host.example;") {
		t.Fatalf("frame with query: %d policy %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
	rec = readerGet(t, h, "/reader/foliate-c5685743/view.js?frame=acc_x", "content.example")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Frame-Options") != "DENY" ||
		strings.Contains(rec.Header().Get("Content-Security-Policy"), "host.example") {
		t.Errorf("module with query: %d headers %v", rec.Code, rec.Header())
	}
	if len(seen) != 1 || seen[0] != "/reader/frame.html?frame=acc_x" {
		t.Errorf("hook calls = %v", seen)
	}
}
