// SPDX-License-Identifier: AGPL-3.0-or-later

package version

import "testing"

func TestParseRelease(t *testing.T) {
	for in, want := range map[string]int{
		"":          0,
		"0":         0,
		"1":         1,
		"42":        42,
		"999999":    999999,
		"1000000":   0,
		"07":        0,
		"-1":        0,
		"+1":        0,
		" 1":        0,
		"1\n":       0,
		"x":         0,
		"client-v3": 0,
	} {
		if got := parseRelease(in); got != want {
			t.Errorf("parseRelease(%q) = %d, want %d", in, got, want)
		}
	}
}
