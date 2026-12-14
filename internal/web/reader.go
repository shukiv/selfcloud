// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// readerPrefix is the path prefix for the reader frame and its assets.
const readerPrefix = "/reader/"

// readerFrame is the reader document, which receives the dedicated frame policy.
const readerFrame = "reader/frame.html"

// readerVersioned prefixes the vendored reader bundle whose paths are immutable.
const readerVersioned = "reader/foliate-"

// readerParentPlaceholder is replaced with the configured public origin in the frame document.
const readerParentPlaceholder = "__SELFCLOUD_READER_PARENT_ORIGIN__"

// isReaderPath reports whether p names the reader path or one of its descendants.
func isReaderPath(p string) bool {
	return p == "/reader" || strings.HasPrefix(p, readerPrefix)
}

// readerOrigin returns the configured origin that serves the reader frame.
func (h *Handler) readerOrigin() string {
	if h.publicOrigin == "" {
		return ""
	}
	if h.origins != "" {
		return h.linkOrigin
	}
	return h.publicOrigin
}

// readerPolicy returns the sandboxed reader frame policy and its allowed ancestors.
func (h *Handler) readerPolicy(ancestors string) string {
	origin := h.readerOrigin()
	return "sandbox allow-scripts allow-same-origin; default-src 'none'; script-src " + origin + readerPrefix +
		"; style-src " + origin + readerPrefix + " 'unsafe-inline' blob:; img-src blob: data:; font-src blob: data:;" +
		" media-src blob:; frame-src blob:; child-src blob:; connect-src blob:; frame-ancestors " + ancestors +
		"; base-uri 'none'; form-action 'none'"
}

// canonicalReaderHost normalizes a host like the API's canonicalHost helper.
func canonicalReaderHost(host, scheme string) string {
	host = strings.ToLower(host)
	switch {
	case scheme == "https" && strings.HasSuffix(host, ":443"):
		return strings.TrimSuffix(host, ":443")
	case scheme == "http" && strings.HasSuffix(host, ":80"):
		return strings.TrimSuffix(host, ":80")
	default:
		return host
	}
}

// serveReader serves a clean embedded reader path only on its configured reader origin.
func (h *Handler) serveReader(w http.ResponseWriter, r *http.Request, scriptSrc string) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	notFound := func() {
		hd.Set("Content-Security-Policy", h.policy("", "'none'", scriptSrc))
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	}
	origin := h.readerOrigin()
	if origin == "" {
		notFound()
		return
	}
	u, err := url.Parse(origin)
	if err != nil || canonicalReaderHost(r.Host, u.Scheme) != canonicalReaderHost(u.Host, u.Scheme) {
		notFound()
		return
	}
	// Only a path in its own clean form names a file; no normalization or fallback to the app page is allowed.
	p := r.URL.Path
	raw := r.URL.EscapedPath()
	if path.Clean(p) != p || path.Clean(raw) != raw || strings.ContainsAny(p, `\\%`) || strings.Contains(raw, "%") ||
		strings.Contains(p, "//") || hidden(p) {
		notFound()
		return
	}
	name := strings.TrimPrefix(p, "/")
	if !fs.ValidPath(name) {
		notFound()
		return
	}
	data, err := fs.ReadFile(h.files, name)
	if err != nil {
		notFound()
		return
	}
	if name == readerFrame {
		ancestors := h.publicOrigin
		if h.frameAncestors != nil {
			if origins := h.frameAncestors(r); len(origins) > 0 {
				ancestors += " " + strings.Join(origins, " ")
			}
		}
		hd.Set("Content-Security-Policy", h.readerPolicy(ancestors))
		hd.Set("Cache-Control", "no-cache")
		data = bytes.ReplaceAll(data, []byte(readerParentPlaceholder), []byte(html.EscapeString(h.publicOrigin)))
	} else {
		hd.Set("Access-Control-Allow-Origin", "*")
		hd.Set("Content-Security-Policy", h.policy("", "'none'", scriptSrc))
		hd.Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(name, readerVersioned) {
			hd.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			hd.Set("Cache-Control", "no-cache")
		}
	}
	hd.Set("Content-Type", contentType(name))
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
