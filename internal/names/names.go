// SPDX-License-Identifier: AGPL-3.0-or-later

// Package names checks the names of folders and files. Slice e uses the same rules for file names.
//
// A name is stored in Unicode NFC, so the same visible name typed in composed or decomposed form
// is one name. Its key is the case-folded NFC form without the four marks a name may hold, and two
// names in one directory must have different keys, so "Report" and "report" cannot both exist, nor
// can "ab" and "a\u200eb".
package names

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// maxBytes is the longest name, in bytes after normalising to NFC.
const maxBytes = 255

// Clean checks s as a name and returns its NFC form and its key. Nothing is trimmed: a name with
// a leading or trailing space is refused, so the name shown is the name given.
func Clean(s string) (name, key string, err error) {
	if !utf8.ValidString(s) {
		return "", "", invalid("the name is not valid UTF-8")
	}
	name = norm.NFC.String(s)
	switch {
	case name == "":
		return "", "", invalid("the name is required")
	case len(name) > maxBytes:
		return "", "", invalid("the name is longer than 255 bytes")
	case name == "." || name == "..":
		return "", "", invalid("the name may not be . or ..")
	}
	first, _ := utf8.DecodeRuneInString(name)
	last, _ := utf8.DecodeLastRuneInString(name)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return "", "", invalid("the name may not start or end with a space")
	}
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			return "", "", invalid("the name may not contain / or \\")
		case r == 0 || unicode.IsControl(r):
			return "", "", invalid("the name contains a control character")
		case invisible(r) && !allowedMark(r):
			return "", "", invalid("the name contains an invisible or line-separator character")
		}
	}
	// A name of only spaces and invisible characters shows nothing, so it is refused too.
	if strings.IndexFunc(name, func(r rune) bool { return !unicode.IsSpace(r) && !invisible(r) }) < 0 {
		return "", "", invalid("the name shows no visible character")
	}
	key = Key(name)
	return name, key, nil
}

// allowedMark reports whether r is one of the four marks that a name may hold: the left-to-right and right-to-left
// marks and the zero-width non-joiner and joiner. They carry no visible width, but they shape the text around them,
// and real file names hold them, so they are stored as given. Every other format character is refused.
func allowedMark(r rune) bool {
	switch r {
	case '\u200e', '\u200f', '\u200c', '\u200d':
		return true
	}
	return false
}

// StripMarks removes the four marks that a name may hold, so a person can type the name in a question and a plain name
// can find the stored one.
func StripMarks(s string) string {
	return strings.Map(func(r rune) rune {
		if allowedMark(r) {
			return -1
		}
		return r
	}, s)
}

// Key is the form that decides whether two names are the same name: NFC, without the four marks a name may hold, and
// with case folded. Two names that differ only in case or in those marks write the same key.
func Key(name string) string {
	return norm.NFC.String(cases.Fold().String(StripMarks(norm.NFC.String(name))))
}

// Valid reports whether s is an acceptable name. It is Clean without the results.
func Valid(s string) bool {
	_, _, err := Clean(s)
	return err == nil
}

// invisible reports whether r is a format character (Cf), such as a zero-width space, a byte order
// mark or a bidi override, or a line or paragraph separator (Zl, Zp). Such characters change how a
// name reads or sorts without being seen, so names may not hold them, apart from the four marks
// that allowedMark names.
func invisible(r rune) bool {
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

func invalid(msg string) error {
	return apierr.New(apierr.InvalidName, msg)
}

// SearchForm is the form a name is searched by: its combining marks are removed (accents, and the Hebrew and Arabic
// vowel marks, so a word written with them matches one written without), the four marks a name may hold are removed,
// and it is case-folded, in NFC. The search index and the search query both use it, so they agree. It is not the stored
// name: the stored name keeps its marks.
func SearchForm(s string) string {
	d := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(d))
	for _, r := range d {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(cases.Fold().String(StripMarks(b.String())))
}
