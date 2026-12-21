// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const autostartFileName = "selfcloud-desktop.desktop"

func startAtLogin() (bool, error) {
	path, err := linuxAutostartPath()
	if err != nil {
		return false, err
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read autostart entry: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, 64*1024))
	if err != nil {
		return false, fmt.Errorf("read autostart entry: %w", err)
	}
	return autostartEntryEnabled(string(content)), nil
}

func autostartEntryEnabled(content string) bool {
	group := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			group = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if group != "Desktop Entry" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if strings.Contains(key, "[") {
			continue
		}
		if key == "Hidden" && value == "true" {
			return false
		}
		if key == "X-GNOME-Autostart-enabled" && value == "false" {
			return false
		}
	}
	return true
}

func setStartAtLogin(enabled bool) error {
	path, err := linuxAutostartPath()
	if err != nil {
		return err
	}
	if !enabled {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove autostart entry: %w", err)
		}
		return nil
	}
	executable := os.Getenv("APPIMAGE")
	if executable == "" {
		executable, err = os.Executable()
		if err != nil {
			return fmt.Errorf("find executable for autostart: %w", err)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return fmt.Errorf("resolve executable for autostart: %w", err)
		}
	}
	quotedExecutable, err := desktopEntryQuote(executable)
	if err != nil {
		return err
	}
	content := "[Desktop Entry]\nType=Application\nName=Selfcloud Desktop\nExec=" + quotedExecutable + " --autostart\nX-GNOME-Autostart-enabled=true\n"
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create autostart directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".selfcloud-desktop-*.tmp")
	if err != nil {
		return fmt.Errorf("create autostart entry: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return fmt.Errorf("set autostart entry permissions: %w", err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return fmt.Errorf("write autostart entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close autostart entry: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install autostart entry: %w", err)
	}
	return nil
}

func linuxAutostartPath() (string, error) {
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(configHome) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find home directory: %w", err)
		}
		configHome = filepath.Join(home, ".config")
	}
	return filepath.Join(configHome, "autostart", autostartFileName), nil
}

// The file is read with the string escape rule (\\ is one backslash) before
// the Exec quoting rule (\\\" is a quote), so each quoting backslash is
// itself doubled; percent signs are doubled for field codes. Control
// characters are refused: a newline would add lines to the entry.
func desktopEntryQuote(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.New("the app path is not valid UTF-8")
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("the app path contains a control character")
		}
		switch r {
		case '"', '`', '$':
			b.WriteString(`\\`)
			b.WriteRune(r)
		case '\\':
			b.WriteString(`\\\\`)
		case '%':
			b.WriteString("%%")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}
