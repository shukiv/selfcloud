// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"os"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// parallelUnlessRace runs t in parallel, except under the race detector, where it stays serial. Most of its callers
// build a server; run in parallel under race, they raised the race gate's memory peak from about 5 GB to 14.5 GB.
func parallelUnlessRace(t *testing.T) {
	t.Helper()
	if !raceEnabled {
		t.Parallel()
	}
}

// TestMain lowers the password hash cost for the whole package: its fixtures make many accounts and users, and
// each password hash otherwise costs 64 MiB of argon2id.
func TestMain(m *testing.M) {
	// The thumbnail decoder runs as this binary's `thumb` subcommand, as the server's does.
	if len(os.Args) > 1 && os.Args[1] == "thumb" {
		os.Exit(thumb.Child(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "thumb-exec" {
		os.Exit(thumb.Trampoline(os.Args[2:]))
	}
	// The install script runs the installed binary with `version`. In this package that binary is the test
	// executable, so the install test sets this environment to answer that one command instead of the suite.
	if len(os.Args) > 1 && os.Args[1] == "version" && os.Getenv("SELFCLOUD_TEST_CLI_STANDIN") == "1" {
		fmt.Println("test")
		os.Exit(0)
	}
	auth.UseTestHashCost()
	os.Exit(m.Run())
}
