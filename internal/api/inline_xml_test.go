// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import "testing"

func TestSafeInlineTypeRefusesXMLSuffix(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"image/x+xml", "audio/foo+xml", "video/bar+xml", "application/rss+xml", "image/svg+xml", "IMAGE/X+XML; charset=utf-8"} {
		if got, ok := safeInlineType(in); ok || got != "" {
			t.Errorf("safeInlineType(%q) = %q, %v; want refused", in, got, ok)
		}
	}
	for in, want := range map[string]string{
		"image/png":       "image/png",
		"audio/mpeg":      "audio/mpeg",
		"video/mp4":       "video/mp4",
		"text/plain":      "text/plain; charset=utf-8",
		"application/pdf": "application/pdf",
	} {
		if got, ok := safeInlineType(in); !ok || got != want {
			t.Errorf("safeInlineType(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
	}
}
