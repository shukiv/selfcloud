// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartAtLoginLinux(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPIMAGE", "/opt/Selfcloud Desktop/app %image")

	if enabled, err := startAtLogin(); err != nil || enabled {
		t.Fatalf("initial state = %v, %v; want false, nil", enabled, err)
	}
	if err := setStartAtLogin(true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configHome, "autostart", autostartFileName)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Desktop Entry]\nType=Application\nName=Selfcloud Desktop\nExec=\"/opt/Selfcloud Desktop/app %%image\" --autostart\nX-GNOME-Autostart-enabled=true\n"
	if string(content) != want {
		t.Fatalf("file content:\n%s\nwant:\n%s", content, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0644 {
		t.Errorf("file mode = %04o; want 0644", got)
	}
	if enabled, err := startAtLogin(); err != nil || !enabled {
		t.Fatalf("enabled state = %v, %v; want true, nil", enabled, err)
	}
	unrelated := filepath.Join(filepath.Dir(path), "other.desktop")
	if err := os.WriteFile(unrelated, []byte("leave me"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := setStartAtLogin(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("entry remains after disabling: %v", err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "leave me" {
		t.Errorf("unrelated entry = %q, %v", got, err)
	}
	if enabled, err := startAtLogin(); err != nil || enabled {
		t.Fatalf("disabled state = %v, %v; want false, nil", enabled, err)
	}
	if err := setStartAtLogin(false); err != nil {
		t.Errorf("disabling missing entry: %v", err)
	}
	t.Setenv("APPIMAGE", "")
	if err := setStartAtLogin(true); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	quotedExecutable, err := desktopEntryQuote(executable)
	if err != nil {
		t.Fatal(err)
	}
	if wantExec := "Exec=" + quotedExecutable + " --autostart\n"; !strings.Contains(string(content), wantExec) {
		t.Errorf("fallback Exec line missing %q in:\n%s", wantExec, content)
	}
}

func TestDesktopEntryQuote(t *testing.T) {
	tests := []struct{ input, want string }{
		{"/opt/Selfcloud Desktop", `"/opt/Selfcloud Desktop"`},
		{`/opt/Self"cloud`, `"/opt/Self\\"cloud"`},
		{`/opt/Self$cloud`, `"/opt/Self\\$cloud"`},
		{"/opt/Self`cloud", "\"/opt/Self\\\\`cloud\""},
		{`/opt/Self\cloud`, `"/opt/Self\\\\cloud"`},
		{`/opt/Self%cloud`, `"/opt/Self%%cloud"`},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := desktopEntryQuote(tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("desktopEntryQuote(%q) = %q; want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSetStartAtLoginRejectsControlCharacters(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	for _, control := range []rune{'\n', '\r', '\x01', '\x7f'} {
		t.Run(fmt.Sprintf("U+%04X", control), func(t *testing.T) {
			t.Setenv("APPIMAGE", "app"+string(control)+"path")
			err := setStartAtLogin(true)
			if err == nil || err.Error() != "the app path contains a control character" {
				t.Fatalf("setStartAtLogin error = %v; want control character error", err)
			}
			entry := filepath.Join(configHome, "autostart", autostartFileName)
			if _, err := os.Stat(entry); !os.IsNotExist(err) {
				t.Errorf("entry exists after rejected path: %v", err)
			}
		})
	}
}

func TestAutostartEntryEnabled(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{"no keys", "[Desktop Entry]\nType=Application\n", true},
		{"Hidden true", "[Desktop Entry]\nHidden=true\n", false},
		{"GNOME disabled", "[Desktop Entry]\nX-GNOME-Autostart-enabled=false\n", false},
		{"GNOME enabled", "[Desktop Entry]\nX-GNOME-Autostart-enabled=true\n", true},
		{"spaces around", "[Desktop Entry]\n  Hidden = true  \n", false},
		{"other group", "[Desktop Entry]\n[Desktop Action x]\nHidden=true\n", true},
		{"locale suffix", "[Desktop Entry]\nHidden[de]=true\n", true},
		{"comment", "[Desktop Entry]\n# Hidden=true\n", true},
		{"capital value", "[Desktop Entry]\nHidden=True\n", true},
		{"CRLF", "[Desktop Entry]\r\nHidden=true\r\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := autostartEntryEnabled(tt.content); got != tt.want {
				t.Errorf("autostartEntryEnabled(%q) = %v; want %v", tt.content, got, tt.want)
			}
		})
	}
}

func TestStartAtLoginReadsOSDisable(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPIMAGE", "/opt/selfcloud-desktop")
	path := filepath.Join(configHome, "autostart", autostartFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Desktop Entry]\nX-GNOME-Autostart-enabled=false\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if enabled, err := startAtLogin(); err != nil || enabled {
		t.Fatalf("OS-disabled state = %v, %v; want false, nil", enabled, err)
	}
	if err := setStartAtLogin(true); err != nil {
		t.Fatal(err)
	}
	if enabled, err := startAtLogin(); err != nil || !enabled {
		t.Fatalf("re-enabled state = %v, %v; want true, nil", enabled, err)
	}
}

func TestLinuxAutostartPathFallsBackForRelativeXDG(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "relative/config")
	path, err := linuxAutostartPath()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".config", "autostart", autostartFileName)
	if path != want {
		t.Errorf("linuxAutostartPath() = %q; want %q", path, want)
	}
}

func TestDesktopEntryQuoteRejectsInvalidUTF8(t *testing.T) {
	if _, err := desktopEntryQuote("/opt/a\xffb"); err == nil {
		t.Fatal("desktopEntryQuote accepted invalid UTF-8")
	}
}
