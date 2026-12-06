// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"slices"
	"strings"
	"testing"
)

func TestRmBatchNeedsYes(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"), node(testNodeB, "b", "file"))
	s, _, errOut := testSession(t, f)
	calls := record(t, "rm", 0)
	if code, _ := s.exec("rm a b"); code != 2 {
		t.Fatalf("rm without -y exit %d, want 2", code)
	}
	if len(*calls) != 0 {
		t.Fatalf("rm was called %v", *calls)
	}
	if !strings.Contains(errOut.String(), "needs -y") {
		t.Errorf("stderr %q", errOut.String())
	}
}

func TestRmBatchWords(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"), node(testNodeB, "b", "file"))
	s, _, _ := testSession(t, f)
	calls := record(t, "rm", 0)
	if code, _ := s.exec("rm -y a b"); code != 0 {
		t.Fatalf("rm -y exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), testNodeA, testNodeB, "--yes")
	if len(*calls) != 1 || !slices.Equal((*calls)[0], want) {
		t.Fatalf("rm words %v; want %v", *calls, want)
	}
}

func TestRmAsks(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"))
	s, out, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "rm", 0)

	typeInput(s, "n\r")
	if code, _ := s.exec("rm a"); code != 0 {
		t.Fatalf("answer n exit %d", code)
	}
	if len(*calls) != 0 {
		t.Fatalf("rm ran after n: %v", *calls)
	}
	if !strings.Contains(out.String(), "Nothing was moved.") {
		t.Errorf("output %q", out.String())
	}

	out.Reset()
	typeInput(s, "YES\r")
	if code, _ := s.exec("rm a"); code != 0 {
		t.Fatalf("answer YES exit %d", code)
	}
	want := append(append([]string{}, s.gflags...), testNodeA, "--yes")
	if len(*calls) != 1 || !slices.Equal((*calls)[0], want) {
		t.Fatalf("rm words %v; want %v", *calls, want)
	}
}

func TestRmLooksUpEveryNameFirst(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"))
	s, out, _ := testSession(t, f)
	s.interactive = true
	calls := record(t, "rm", 0)
	typeInput(s, "y\r")
	if code, _ := s.exec("rm a missing"); code != 4 {
		t.Fatalf("rm with a missing name exit %d, want 4", code)
	}
	if len(*calls) != 0 {
		t.Fatalf("rm was called %v", *calls)
	}
	if strings.Contains(out.String(), "Move") {
		t.Errorf("the shell asked before the lookup failed: %q", out.String())
	}
}
