// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVideoBinariesWritableByServerUserAreUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte("test binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := videoBinariesSafe(path, path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("safety check error = %v, want path %s", err, path)
	}
}

func TestVideoParentDirectoryChecksOwnershipAndServerGroups(t *testing.T) {
	if got := unsafeVideoParent(100, 200, os.ModeDir|0o750, 100, map[uint32]struct{}{}); !strings.Contains(got, "owned") {
		t.Fatalf("owned parent reason = %q", got)
	}
	groups := map[uint32]struct{}{200: {}}
	if got := unsafeVideoParent(101, 200, os.ModeDir|0o770, 100, groups); !strings.Contains(got, "groups") {
		t.Fatalf("server-group writable parent reason = %q", got)
	}
	if got := unsafeVideoParent(101, 200, os.ModeDir|0o770, 100, map[uint32]struct{}{201: {}}); got != "" {
		t.Fatalf("other-group writable parent reason = %q, want safe", got)
	}
	if got := unsafeVideoParent(101, 200, os.ModeDir|os.ModeSticky|0o1770, 100, groups); got != "" {
		t.Fatalf("sticky parent reason = %q, want safe", got)
	}
}

func TestVideoRootReasonIsSpecific(t *testing.T) {
	if got := videoRootSafetyReason(0); got != "the server runs as root" {
		t.Fatalf("root safety reason = %q", got)
	}
	if got := videoRootSafetyReason(os.Geteuid()); os.Geteuid() != 0 && got != "" {
		t.Fatalf("non-root safety reason = %q, want empty", got)
	}
	if os.Geteuid() == 0 {
		err := videoBinariesSafe("/usr/bin/ffmpeg")
		if err == nil || err.Error() != "the server runs as root" {
			t.Fatalf("root safety result = %v", err)
		}
	}
}
