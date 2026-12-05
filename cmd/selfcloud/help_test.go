// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestHelpPrintsTheUsageText(t *testing.T) {
	for _, arg := range []string{"help", "-h", "-help", "--help"} {
		code, out, errOut := runCmd(t, arg)
		if code != 0 || out != usage || errOut != "" {
			t.Errorf("%s = %d, stdout %q, stderr %q; want 0, the usage text, nothing", arg, code, out, errOut)
		}
	}
}

func TestNoArgumentsPrintsTheUsageTextOnStandardError(t *testing.T) {
	code, out, errOut := runCmd(t)
	if code != 2 || out != "" || errOut != usage {
		t.Errorf("no arguments = %d, stdout %q, stderr %q; want 2, nothing, the usage text", code, out, errOut)
	}
}

func TestUsageTextHasNoLongLines(t *testing.T) {
	for i, line := range strings.Split(usage, "\n") {
		if len(line) > 80 {
			t.Errorf("usage line %d is %d bytes: %q", i+1, len(line), line)
		}
	}
}

// wholeWord reports whether word appears in text between non-word characters.
func wholeWord(text, word string) bool {
	re := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(word) + `([^A-Za-z0-9_]|$)`)
	return re.MatchString(text)
}

func TestUsageTextNamesEveryCommand(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range remoteCommands {
		word := strings.Fields(c.name)[0]
		if seen[word] {
			continue
		}
		seen[word] = true
		if !wholeWord(usage, word) {
			t.Errorf("the usage text does not name the command %q", word)
		}
	}
	for _, word := range []string{"serve", "migrate", "healthcheck", "fsck", "backup", "admin", "version"} {
		if !wholeWord(usage, word) {
			t.Errorf("the usage text does not name the command %q", word)
		}
	}
}

func TestHelpShareShowsEveryShareForm(t *testing.T) {
	code, out, errOut := runCmd(t, "help", "share")
	if code != 0 || errOut != "" {
		t.Fatalf("help share = %d, stderr %q", code, errOut)
	}
	if !strings.HasPrefix(out, "Usage of selfcloud share:\n\n") {
		t.Errorf("help share starts %q, want %q", out, "Usage of selfcloud share:\n\n")
	}
	for _, c := range remoteCommands {
		word := strings.Fields(c.name)[0]
		if word == "share" {
			if !strings.Contains(out, c.help) {
				t.Errorf("help share does not show the %q form:\n%s", c.name, out)
			}
		} else if strings.Contains(out, c.help) {
			t.Errorf("help share shows the %q form, which is not a share command", c.name)
		}
	}
}

func TestHelpVersionAndAdmin(t *testing.T) {
	code, out, errOut := runCmd(t, "help", "version")
	if code != 0 || errOut != "" {
		t.Fatalf("help version = %d, stderr %q", code, errOut)
	}
	if !strings.HasPrefix(out, "Usage of selfcloud version:\n\n") {
		t.Errorf("help version starts %q", out)
	}
	sawVersion := false
	for _, c := range remoteCommands {
		if strings.Fields(c.name)[0] == "version" {
			sawVersion = true
			if !strings.Contains(out, c.help) {
				t.Errorf("help version does not show the %q form:\n%s", c.name, out)
			}
		}
	}
	if !sawVersion {
		t.Fatal("no version commands in remoteCommands")
	}
	if !strings.Contains(out, "  version                        this program's version") {
		t.Errorf("help version lacks the program's version line:\n%s", out)
	}

	code, out, errOut = runCmd(t, "help", "admin")
	adminCode, adminOut, adminErr := runCmd(t, "admin", "help")
	if code != adminCode || out != adminOut || errOut != adminErr {
		t.Errorf("help admin = %d %q %q, admin help = %d %q %q", code, out, errOut, adminCode, adminOut, adminErr)
	}
}

func TestHelpFsckShowsItsFlags(t *testing.T) {
	code, out, errOut := runCmd(t, "help", "fsck")
	if code != 0 || errOut != "" || !strings.Contains(out, "-repair") {
		t.Errorf("help fsck = %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestHelpUnknownCommand(t *testing.T) {
	for _, tc := range []struct{ word, shown string }{
		{"frob", "frob"},
		{"fr\x1bob", "fr?ob"},
	} {
		code, out, errOut := runCmd(t, "help", tc.word)
		want := fmt.Sprintf("selfcloud: %s: no such command. Run selfcloud help for the list.\n", tc.shown)
		if code != 2 || out != "" || errOut != want {
			t.Errorf("help %q = %d, stdout %q, stderr %q; want 2, nothing, %q",
				tc.word, code, out, errOut, want)
		}
	}
}

func TestUnknownCommandIsOneShortLine(t *testing.T) {
	code, out, errOut := runCmd(t, "frobnicate")
	want := "selfcloud: frobnicate: no such command. Run selfcloud help for the list.\n"
	if code != 2 || out != "" || errOut != want {
		t.Errorf("frobnicate = %d, stdout %q, stderr %q; want 2, nothing, %q", code, out, errOut, want)
	}

	code, out, errOut = runCmd(t, "share", "frob")
	want = "selfcloud: share frob: no such command. Run selfcloud help share for its forms.\n"
	if code != 2 || out != "" || errOut != want {
		t.Errorf("share frob = %d, stdout %q, stderr %q; want 2, nothing, %q", code, out, errOut, want)
	}
}

func TestSanitizeCommandWord(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain", "plain"},
		{"שלום", "שלום"},
		{"\x1b[31m", "?[31m"},
		{"\x7f", "?"},
		{"\u009b", "?"},
		{"\u202e", "?"},
		{"\u2066", "?"},
		{"\xff", "?"},
		{"\t", "?"},
	} {
		if got := sanitizeCommandWord(tc.in); got != tc.want {
			t.Errorf("sanitizeCommandWord(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
