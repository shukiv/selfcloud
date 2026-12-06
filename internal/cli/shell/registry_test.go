// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

func TestADeletingAliasIsRefusedUnlessTypedInFull(t *testing.T) {
	commandNames["zap"] = commandRun{canonical: "rm"}
	t.Cleanup(func() { delete(commandNames, "zap") })
	f := newFakeDrive(t)
	s, _, errOut := testSession(t, f)

	if code, _ := s.exec("za x"); code != exitcode.Usage {
		t.Fatalf("za exit %d, want %d", code, exitcode.Usage)
	}
	if !strings.Contains(errOut.String(), "type zap in full") {
		t.Errorf("za stderr %q", errOut.String())
	}

	name, canonical, _, err := resolveCommand("zap")
	if err != nil || name != "zap" || canonical != "rm" {
		t.Fatalf("zap = %q, %q, %v; want %q, %q, nil", name, canonical, err, "zap", "rm")
	}
}
