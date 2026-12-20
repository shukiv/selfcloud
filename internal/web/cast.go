// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"strings"
)

// Keep the sender outside the app's asset tree so no fallback can serve it with the app's privileges.
//
//go:embed cast/frame.html cast/frame.js cast/frame.css
var castFiles embed.FS

func (h *Handler) serveCast(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cache-Control", "no-store")
	if h.chromecast == nil || !h.chromecast() || h.publicOrigin == "" {
		http.NotFound(w, r)
		return
	}
	hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' https://www.gstatic.com/cv/js/sender/v1/ "+
		"https://www.gstatic.com/cast/sdk/libs/sender/1.0/ https://www.gstatic.com/eureka/clank/; style-src 'self'; img-src 'self'; "+
		"base-uri 'none'; form-action 'none'; frame-ancestors "+h.playerAncestors(r)+"; sandbox allow-scripts allow-presentation")
	name := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	data, err := castFiles.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(data))
	hd.Set("ETag", tag)
	if match := r.Header.Get("If-None-Match"); match == tag || match == "*" {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	hd.Set("Content-Type", contentType(name))
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
