// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"slices"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

func TestSplitWords(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"ls", []string{"ls"}},
		{`cd "My Docs"`, []string{"cd", "My Docs"}},
		{`cd My\ Docs`, []string{"cd", "My Docs"}},
		{"cd 'My Docs'", []string{"cd", "My Docs"}},
		{`put 'a b' "c \"d\""`, []string{"put", "a b", `c "d"`}},
		{`x ""`, []string{"x", ""}},
		{"  ls\t-l  ", []string{"ls", "-l"}},
	} {
		got, err := splitWords(tc.line)
		if err != nil {
			t.Errorf("splitWords(%q): %v", tc.line, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("splitWords(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestSplitWordsRefusesOpenQuotes(t *testing.T) {
	for _, tc := range []struct{ line, message string }{
		{`cd "open`, "unterminated quote"},
		{"cd 'open", "unterminated quote"},
		{`cd a\`, "nothing after \\"},
	} {
		_, err := splitWords(tc.line)
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("splitWords(%q) = %v, want %q", tc.line, err, tc.message)
		}
		if code, _, _ := exitcode.Of(err); code != exitcode.Usage {
			t.Errorf("splitWords(%q) exit %d, want %d", tc.line, code, exitcode.Usage)
		}
	}
}
