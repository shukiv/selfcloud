// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import "testing"

func TestMimeOfEbookTypes(t *testing.T) {
	t.Parallel()
	wants := map[string]string{
		".epub": "application/epub+zip", ".mobi": "application/x-mobipocket-ebook",
		".azw3": "application/vnd.amazon.mobi8-ebook", ".azw": "application/vnd.amazon.ebook",
		".fb2": "application/x-fictionbook+xml", ".cbz": "application/vnd.comicbook+zip",
	}
	for ext, want := range wants {
		for _, header := range []string{"", "application/octet-stream"} {
			if got := mimeOf(header, "book"+ext); got != want {
				t.Errorf("mimeOf(%q, %q) = %q, want %q", header, ext, got, want)
			}
		}
	}
	if got := mimeOf("", "BOOK.EPUB"); got != wants[".epub"] {
		t.Errorf("upper case extension = %q", got)
	}
	if got := mimeOf("application/x-custom-book", "book.epub"); got != "application/x-custom-book" {
		t.Errorf("client type = %q", got)
	}
}
