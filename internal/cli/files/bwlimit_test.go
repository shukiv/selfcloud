// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"flag"
	"testing"
)

func TestParseBWLimit(t *testing.T) {
	tests := []struct {
		input string
		want  int64
		bad   bool
	}{
		{"0", 0, false}, {"1", 0, true}, {"512", 0, true}, {"31K", 0, true},
		{"32767", 0, true}, {"32K", 32 << 10, false}, {"32768", 32 << 10, false},
		{"500K", 500 << 10, false}, {"500k", 500 << 10, false}, {"2M", 2 << 20, false},
		{"2M/s", 2 << 20, false}, {"1G", 1 << 30, false}, {" 2M", 0, true},
		{"-1", 0, true}, {"1.5M", 0, true}, {"2T", 0, true},
		{"99999999999G", 0, true}, {"", 0, true}, {"abc", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseBWLimit(tt.input)
			if (err != nil) != tt.bad || (!tt.bad && got != tt.want) {
				t.Fatalf("parseBWLimit(%q) = %d, %v; want %d, bad=%v", tt.input, got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestUploadLimitEnvAndFlagPrecedence(t *testing.T) {
	tests := []struct {
		name, env, flag string
		want            int64
		bad             string
	}{
		{name: "environment", env: "500K", want: 500 << 10},
		{name: "flag", flag: "1M", want: 1 << 20},
		{name: "flag wins", env: "2M", flag: "1M", want: 1 << 20},
		{name: "zero overrides environment", env: "2M", flag: "0", want: 0},
		{name: "bad environment", env: "nope", bad: "SELFCLOUD_BWLIMIT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(envBWLimit, tt.env)
			set := flag.NewFlagSet("put", flag.ContinueOnError)
			var tf transferFlags
			tf.registerUpload(set)
			if tt.flag != "" {
				if err := set.Parse([]string{"--bwlimit", tt.flag}); err != nil {
					t.Fatal(err)
				}
			}
			err := tf.uploadLimit(set)
			if tt.bad != "" {
				if err == nil || !containsText(err.Error(), tt.bad) {
					t.Fatalf("error = %v, want it to name %s", err, tt.bad)
				}
				return
			}
			if err != nil || tf.limit != tt.want {
				t.Fatalf("limit = %d, error = %v; want %d", tf.limit, err, tt.want)
			}
		})
	}
}

func TestUploadLimitBelowMinimumNamesTheMinimum(t *testing.T) {
	set := flag.NewFlagSet("put", flag.ContinueOnError)
	var tf transferFlags
	tf.registerUpload(set)
	if err := set.Parse([]string{"--bwlimit", "1"}); err != nil {
		t.Fatal(err)
	}
	err := tf.uploadLimit(set)
	if err == nil || !containsText(err.Error(), "the lowest limit is 32K") {
		t.Fatalf("error = %v, want the 32K minimum message", err)
	}
}

func TestLimitedPieceSize(t *testing.T) {
	const large = 95 << 20
	for _, tt := range []struct {
		name  string
		piece int64
		limit int64
		jobs  int
		want  int64
	}{
		{"200K one file", large, 200 << 10, 1, 4_096_000},
		{"200K eight files", large, 200 << 10, 8, 512_000},
		{"32K eight files", large, 32 << 10, 8, 81_920},
		{"32K eight files with smaller server piece", 64_000, 32 << 10, 8, 64_000},
		{"1M three files", large, 1 << 20, 3, 6_990_506},
		{"no limit", large, 0, 8, large},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := limitedPieceSize(tt.piece, tt.limit, tt.jobs); got != tt.want {
				t.Fatalf("limitedPieceSize(%d, %d, %d) = %d, want %d", tt.piece, tt.limit, tt.jobs, got, tt.want)
			}
		})
	}
}

func containsText(s, part string) bool {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
