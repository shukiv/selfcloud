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
