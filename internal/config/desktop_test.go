// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// desktopDownloadURLCases are the rules desktop.download_url shares with the outside sign-in URLs, plus the one of its
// own: https only, even on localhost, because the app's notice links there.
func desktopDownloadURLCases() map[string]struct {
	url string
	ok  bool
} {
	return map[string]struct {
		url string
		ok  bool
	}{
		"empty is off":    {"", true},
		"https":           {"https://downloads.example.com/desktop", true},
		"https with path": {"https://downloads.example.com/a/b?x=1&y=2", true},
		"http localhost":  {"http://localhost/x", false},
		"http loopback":   {"http://127.0.0.1/x", false},
		"http away":       {"http://downloads.example.com/x", false},
		"space":           {"https://downloads.example.com/desk top", false},
		"fragment":        {"https://downloads.example.com/desktop#top", false},
		"user info":       {"https://user:pass@example.com/x", false},
		"relative":        {"downloads.example.com/desktop", false},
		"other scheme":    {"ftp://downloads.example.com/x", false},
		"no host":         {"https://", false},
	}
}

func TestDesktopDownloadURLAtStart(t *testing.T) {
	for name, tc := range desktopDownloadURLCases() {
		_, err := Load("", env(map[string]string{"SELFCLOUD_DESKTOP_DOWNLOAD_URL": tc.url}))
		if tc.ok && err != nil {
			t.Errorf("%s: start refused %q: %v", name, tc.url, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: start accepted %q", name, tc.url)
		}
		if !tc.ok && err != nil && !strings.Contains(err.Error(), "desktop.download_url") {
			t.Errorf("%s: error does not name the key: %v", name, err)
		}
	}
}

func TestDesktopDownloadURLOnWrite(t *testing.T) {
	for name, tc := range desktopDownloadURLCases() {
		next, err := Defaults().Change(map[string]string{"desktop.download_url": tc.url}, nil)
		if tc.ok {
			if err != nil {
				t.Errorf("%s: write refused %q: %v", name, tc.url, err)
			} else if next.Desktop.DownloadURL != tc.url {
				t.Errorf("%s: write kept %q, want %q", name, next.Desktop.DownloadURL, tc.url)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: write accepted %q", name, tc.url)
			continue
		}
		if keys := problemKeys(changeError(t, err)); !contains(keys, "desktop.download_url") {
			t.Errorf("%s: problem names %v, want desktop.download_url", name, keys)
		}
	}
}

// contains reports whether list holds want.
func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestDesktopDirValidation(t *testing.T) {
	t.Run("empty is fine", func(t *testing.T) {
		cfg := Defaults()
		cfg.Desktop.Dir = ""
		if err := cfg.Validate(); err != nil {
			t.Fatalf("an empty desktop.dir was refused: %v", err)
		}
	})
	t.Run("a readable directory is fine", func(t *testing.T) {
		cfg := Defaults()
		cfg.Desktop.Dir = t.TempDir()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("a directory was refused: %v", err)
		}
	})
	t.Run("a missing path is refused at start", func(t *testing.T) {
		_, err := Load("", env(map[string]string{"SELFCLOUD_DESKTOP_DIR": filepath.Join(t.TempDir(), "missing")}))
		if err == nil || !strings.Contains(err.Error(), "desktop.dir") {
			t.Fatalf("a missing desktop.dir gave %v, want an error naming desktop.dir", err)
		}
	})
	t.Run("the environment sets it", func(t *testing.T) {
		dir := t.TempDir()
		cfg, err := Load("", env(map[string]string{"SELFCLOUD_DESKTOP_DIR": dir}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Desktop.Dir != dir {
			t.Errorf("desktop.dir = %q, want %q", cfg.Desktop.Dir, dir)
		}
	})
}
