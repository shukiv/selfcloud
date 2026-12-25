// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// The in-browser decoder (decision 269) plays a video the browser cannot, inside a frame whose origin is opaque. It lives
// under /player/: the frame page and its script, and under a versioned folder the vendored decoder build and its
// WebAssembly decoders. Nothing under /player/ falls back to the app page: a missing file is 404.

// playerPrefix is the path of everything the decoder needs.
const playerPrefix = "/player/"

// playerFrame is the frame page, the only player file that is a document.
const playerFrame = "player/frame.html"

// playerVersioned is the prefix of the vendored build's folders (player/lm-<version>/): their names carry the version, so a
// changed file gets a new path and the answers may be cached for good.
const playerVersioned = "player/lm-"

// isPlayerPath reports whether p is the player's path or a path under it.
func isPlayerPath(p string) bool {
	return p == "/player" || strings.HasPrefix(p, playerPrefix)
}

// framePolicy is the frame page's content policy (decision 269). The sandbox makes the document's origin opaque whatever
// frames it, so it gets no cookies and no storage. WebAssembly and blob: workers are allowed here and nowhere else. Its
// fetches can reach only the signed links and the decoders, so a decoder that a hostile file takes over can reach no
// other path. Origins are named: the opaque origin has no 'self' of its own.
func (h *Handler) framePolicy(ancestors string) string {
	return "sandbox allow-scripts; default-src 'none'; script-src " + h.publicOrigin + playerPrefix + " blob: 'wasm-unsafe-eval'" +
		"; worker-src blob:; connect-src " + h.linkOrigin + "/api/v1/links/ " + h.publicOrigin + playerPrefix +
		"; img-src blob: data:; media-src blob:; style-src " + h.publicOrigin + playerPrefix +
		"; frame-ancestors " + ancestors + "; base-uri 'none'; form-action 'none'"
}

// servePlayer answers a request under /player/. While the decoder is off (browser_decoder.enabled, read per request)
// every path is 404, so a page that was already open cannot load the decoders either.
func (h *Handler) servePlayer(w http.ResponseWriter, r *http.Request, scriptSrc string) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	notFound := func() {
		hd.Set("Content-Security-Policy", h.policy("", "'none'", scriptSrc))
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	}
	if h.decoder == nil || !h.decoder() || h.publicOrigin == "" {
		notFound()
		return
	}
	// Only a path in its own clean form names a file: no dot segment, double slash, backslash or escape, decoded or as sent.
	p := r.URL.Path
	raw := r.URL.EscapedPath()
	if path.Clean(p) != p || path.Clean(raw) != raw || strings.ContainsAny(p, `\%`) || strings.Contains(raw, "%") ||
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
	if err != nil || isVariantName(name) {
		// A precompressed variant is served only as the encoding of its file (decision 131): asked for by name, it is missing.
		notFound()
		return
	}
	if name == playerFrame {
		hd.Set("Content-Security-Policy", h.framePolicy(h.playerAncestors(r)))
		hd.Set("Cache-Control", "no-cache")
	} else {
		// The opaque frame asks with Origin: null. These are public program files, so any origin may read them; never with
		// credentials.
		hd.Set("Access-Control-Allow-Origin", "*")
		hd.Set("Content-Security-Policy", h.policy("", "'none'", scriptSrc))
		hd.Set("X-Frame-Options", "DENY")
		if strings.HasPrefix(name, playerVersioned) {
			hd.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			hd.Set("Cache-Control", "no-cache")
		}
	}
	hd.Set("Content-Type", contentType(name))
	coding := ""
	if name != playerFrame {
		// A file with precompressed variants is answered in the encoding the client takes, as an asset is (decision 131).
		// A request with a Range gets the file as it is.
		if br, gz := h.variants(name); br || gz {
			hd.Add("Vary", "Accept-Encoding")
			if r.Header.Get("Range") == "" {
				if enc := pickEncoding(strings.Join(r.Header.Values("Accept-Encoding"), ","), br, gz); enc != "" {
					if variant, verr := fs.ReadFile(h.files, name+variantSuffix[enc]); verr == nil {
						data, coding = variant, enc
						hd.Set("Content-Encoding", enc)
						// ServeContent sets no length for an encoded answer, so the length of the bytes sent goes here.
						hd.Set("Content-Length", strconv.Itoa(len(data)))
					}
				}
			}
		}
		// The frame page has no validator: its policy is built for each request. Every other file has one, so a copy that
		// is checked again each time (no-cache) is answered 304 while it is unchanged.
		hd.Set("ETag", h.playerETag(name, coding, data))
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// playerETag is the strong validator of the bytes sent for a player file in a coding: the SHA-256 of those bytes, so a
// variant has its own. It is computed once per file and coding.
func (h *Handler) playerETag(name, coding string, data []byte) string {
	key := name + "\x00" + coding
	if v, ok := h.playerETags.Load(key); ok {
		return v.(string)
	}
	sum := sha256.Sum256(data)
	v, _ := h.playerETags.LoadOrStore(key, `"`+hex.EncodeToString(sum[:])+`"`)
	return v.(string)
}

func (h *Handler) playerAncestors(r *http.Request) string {
	// The app page frames the player, and a host may frame the app page (decision 197): every ancestor must be allowed.
	ancestors := h.publicOrigin
	if h.frameAncestors != nil {
		if origins := h.frameAncestors(r); len(origins) > 0 {
			ancestors += " " + strings.Join(origins, " ")
		}
	}
	return ancestors
}
