// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"io"
	"testing"
)

func TestNoArgumentsAtATerminalOpensTheShell(t *testing.T) {
	oldBoth, oldShell := bothTerminals, runShell
	t.Cleanup(func() { bothTerminals, runShell = oldBoth, oldShell })

	bothTerminals = func() bool { return true }
	var got []string
	called := false
	runShell = func(args []string, stdout, stderr io.Writer) int {
		called, got = true, args
		return 0
	}
	code, out, errOut := runCmd(t)
	if !called {
		t.Fatal("no arguments at a terminal did not open the shell")
	}
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("shell = %d, stdout %q, stderr %q; want 0, nothing, nothing", code, out, errOut)
	}
	if got != nil {
		t.Errorf("shell args = %q; want none", got)
	}
}
