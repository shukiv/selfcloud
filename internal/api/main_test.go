// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/thumb"
)

// parallelUnlessRace runs t in parallel, except under the race detector. Most of its callers build a whole server and
// cost seconds each: together they form a one-core pass of about 558 s of a 1413 s package wall. Run eight at a time
// they raised the race gate's memory peak from about 5 GB to 14.5 GB, so under race TestServerTestsUnderRace runs
// them two at a time from its own pool, which saves about 250 s. A caller started top-level under race skips itself
// only when no -run and no -skip pattern is set, the one case where the runner takes it. With any -run or -skip
// pattern it runs itself, serially as before, because the runner may not be selected; a run must never end green with
// the test skipped.
func parallelUnlessRace(t *testing.T) {
	t.Helper()
	if !raceEnabled {
		t.Parallel()
		return
	}
	if heavySkip(testFlagPattern("test.run"), testFlagPattern("test.skip"), t.Name()) {
		t.Skip("heavy server-building test: TestServerTestsUnderRace runs it two at a time under race")
	}
}

// heavySkip says whether a heavy test started top-level under race must skip itself. Only empty -run and -skip
// patterns guarantee that TestServerTestsUnderRace runs it; its own subtests (the runner's name and a slash) always
// run.
func heavySkip(runPattern, skipPattern, testName string) bool {
	if strings.HasPrefix(testName, heavyServerTestRunnerName+"/") {
		return false
	}
	return runPattern == "" && skipPattern == ""
}

func testFlagPattern(name string) string {
	if f := flag.Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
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
