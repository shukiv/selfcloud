// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// goModVersions is the go and toolchain directive of a go.mod.
type goModVersions struct {
	goVersion string
	toolchain string
}

// readGoModVersions scans the named go.mod for its go and toolchain directives. A comment is dropped
// before the line is split, so only a whole directive line counts.
func readGoModVersions(t *testing.T, name string) goModVersions {
	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer file.Close()

	var versions goModVersions
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if comment := strings.Index(line, "//"); comment >= 0 {
			line = line[:comment]
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "go":
			versions.goVersion = fields[1]
		case "toolchain":
			versions.toolchain = fields[1]
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return versions
}

// TestDesktopUsesTheRootToolchain keeps the desktop module on the toolchain the root module pins. Go
// picks the toolchain from the main module only, so without this line the desktop builds use the go
// directive's version, not the one the root and the release builds use.
func TestDesktopUsesTheRootToolchain(t *testing.T) {
	desktop := readGoModVersions(t, "go.mod")
	root := readGoModVersions(t, "../go.mod")

	if desktop.toolchain == "" {
		t.Fatal("desktop/go.mod has no toolchain line")
	}
	if root.toolchain == "" {
		t.Fatal("../go.mod has no toolchain line")
	}
	if desktop.toolchain != root.toolchain {
		t.Fatalf("desktop/go.mod pins toolchain %q but ../go.mod pins %q", desktop.toolchain, root.toolchain)
	}
	if desktop.goVersion != root.goVersion {
		t.Fatalf("desktop/go.mod has go %q but ../go.mod has go %q", desktop.goVersion, root.goVersion)
	}
}
