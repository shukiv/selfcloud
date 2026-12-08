// SPDX-License-Identifier: AGPL-3.0-or-later
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

type File struct {
	Version  int     `json:"version"`
	Server   string  `json:"server"`
	Language string  `json:"language"`
	Theme    string  `json:"theme"`
	Mounts   []Mount `json:"mounts"`
}
type Mount struct {
	ID        string `json:"id"`
	What      string `json:"what"`
	FolderID  string `json:"folder_id,omitempty"`
	Name      string `json:"name"`
	Letter    string `json:"letter,omitempty"`
	Path      string `json:"path,omitempty"`
	AutoMount bool   `json:"auto_mount"`
	CacheGiB  int    `json:"cache_gib"`
}

var driveLetter = regexp.MustCompile(`^[D-Z]:$`)
var renameFile = os.Rename

func DefaultPath() (string, error) {
	d, e := os.UserConfigDir()
	if e != nil {
		return "", fmt.Errorf("find config directory: %w", e)
	}
	return filepath.Join(d, "Selfcloud", "desktop.json"), nil
}
func Load(path string) (File, error) {
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{}}, nil
	}
	if e != nil {
		return File{}, fmt.Errorf("read settings: %w", e)
	}
	var f File
	if e = json.Unmarshal(b, &f); e != nil {
		return File{}, fmt.Errorf("decode settings: %w", e)
	}
	if f.Version != 1 {
		return File{}, fmt.Errorf("unsupported settings version %d; refusing to change this file", f.Version)
	}
	if f.Mounts == nil {
		f.Mounts = []Mount{}
	}
	if e = Validate(f); e != nil {
		return File{}, e
	}
	return f, nil
}
func Save(path string, f File) error {
	if current, err := os.ReadFile(path); err == nil {
		var existing struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal(current, &existing); err != nil {
			return fmt.Errorf("refusing to overwrite unreadable settings: %w", err)
		}
		if existing.Version != 1 {
			return fmt.Errorf("unsupported settings version %d; refusing to change this file", existing.Version)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read current settings before save: %w", err)
	}
	if f.Version != 1 {
		return fmt.Errorf("unsupported settings version %d", f.Version)
	}
	if e := Validate(f); e != nil {
		return e
	}
	dir := filepath.Dir(path)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return fmt.Errorf("create settings directory: %w", e)
	}
	if e := os.Chmod(dir, 0700); e != nil {
		return fmt.Errorf("secure settings directory: %w", e)
	}
	b, e := json.MarshalIndent(f, "", "  ")
	if e != nil {
		return fmt.Errorf("encode settings: %w", e)
	}
	tmp, e := os.CreateTemp(dir, ".desktop-*.tmp")
	if e != nil {
		return fmt.Errorf("create temporary settings: %w", e)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if e = tmp.Chmod(0600); e == nil {
		_, e = tmp.Write(append(b, '\n'))
	}
	if e == nil {
		e = tmp.Sync()
	}
	ce := tmp.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return fmt.Errorf("write temporary settings: %w", e)
	}
	if e = renameFile(name, path); e != nil {
		return fmt.Errorf("replace settings: %w", e)
	}
	return nil
}
func NewID() (string, error) {
	b := make([]byte, 6)
	if _, e := rand.Read(b); e != nil {
		return "", fmt.Errorf("generate mount id: %w", e)
	}
	return hex.EncodeToString(b), nil
}

func Validate(f File) error {
	if f.Version != 1 {
		return fmt.Errorf("unsupported settings version %d", f.Version)
	}
	if f.Server != "" {
		if _, e := client.ParseBaseURL(f.Server, false); e != nil {
			return fmt.Errorf("server: %w", e)
		}
	}
	if f.Language != "" && !contains([]string{"ar", "en", "es", "fr", "he", "pt", "ru"}, f.Language) {
		return fmt.Errorf("language must be ar, en, es, fr, he, pt, or ru")
	}
	if f.Theme != "light" && f.Theme != "dark" && f.Theme != "system" {
		return fmt.Errorf("theme must be light, dark, or system")
	}
	letters := map[string]bool{}
	paths := []string{}
	for i, m := range f.Mounts {
		p := fmt.Sprintf("mount %d", i+1)
		if len(m.ID) != 12 {
			return fmt.Errorf("%s: id must be 12 hexadecimal characters", p)
		}
		if _, e := hex.DecodeString(m.ID); e != nil {
			return fmt.Errorf("%s: id must be 12 hexadecimal characters", p)
		}
		if m.What != "drive" && m.What != "folder" {
			return fmt.Errorf("%s: what must be drive or folder", p)
		}
		if m.What == "folder" && !id.Valid("fld", m.FolderID) {
			return fmt.Errorf("%s: folder id is invalid", p)
		}
		if m.What == "drive" && m.FolderID != "" {
			return fmt.Errorf("%s: whole drive cannot have a folder id", p)
		}
		if strings.TrimSpace(m.Name) == "" {
			return fmt.Errorf("%s: name is required", p)
		}
		if m.CacheGiB < 1 || m.CacheGiB > 1024 {
			return fmt.Errorf("%s: cache size must be 1..1024 GiB", p)
		}
		if runtime.GOOS == "windows" {
			if !driveLetter.MatchString(m.Letter) {
				return fmt.Errorf("%s: letter must be D: through Z:", p)
			}
			if letters[strings.ToUpper(m.Letter)] {
				return fmt.Errorf("%s: drive letter is already used by another mount", p)
			}
			bit := uint(strings.ToUpper(m.Letter)[0] - 'A')
			used, err := usedDrives()
			if err != nil {
				return fmt.Errorf("%s: read used drive letters: %w", p, err)
			}
			if used&(uint32(1)<<bit) != 0 {
				return fmt.Errorf("%s: drive letter is already in use", p)
			}
			letters[strings.ToUpper(m.Letter)] = true
			if m.Path != "" {
				return fmt.Errorf("%s: path is not used on Windows", p)
			}
		} else {
			if !filepath.IsAbs(m.Path) {
				return fmt.Errorf("%s: path must be absolute", p)
			}
			c := filepath.Clean(m.Path)
			if c != m.Path {
				return fmt.Errorf("%s: path must be cleaned", p)
			}
			home, e := os.UserHomeDir()
			if e == nil && c == filepath.Clean(home) {
				return fmt.Errorf("%s: path cannot be the home directory", p)
			}
			if c == string(filepath.Separator) {
				return fmt.Errorf("%s: path cannot be /", p)
			}
			if st, e := os.Stat(c); e == nil {
				if !st.IsDir() {
					return fmt.Errorf("%s: path is not a directory", p)
				}
				entries, e := os.ReadDir(c)
				if e != nil {
					return fmt.Errorf("%s: inspect path: %w", p, e)
				}
				if len(entries) > 0 {
					return fmt.Errorf("%s: directory is not empty", p)
				}
			} else if !errors.Is(e, os.ErrNotExist) {
				return fmt.Errorf("%s: inspect path: %w", p, e)
			}
			for _, old := range paths {
				if within(c, old) || within(old, c) {
					return fmt.Errorf("%s: mount paths cannot contain or be inside another mount", p)
				}
			}
			paths = append(paths, c)
			if m.Letter != "" {
				return fmt.Errorf("%s: drive letter is not used on this OS", p)
			}
		}
	}
	return nil
}
func within(a, b string) bool {
	rel, e := filepath.Rel(a, b)
	return e == nil && (rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."))
}
func contains(v []string, s string) bool {
	for _, x := range v {
		if s == x {
			return true
		}
	}
	return false
}
