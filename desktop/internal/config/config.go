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
	"sync"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

type File struct {
	Version  int     `json:"version"`
	Server   string  `json:"server"`
	Language string  `json:"language"`
	Theme    string  `json:"theme"`
	Mounts   []Mount `json:"mounts"`
	// UpdateCheck is the daily check for a newer signed desktop release. nil means on.
	UpdateCheck *bool `json:"update_check,omitempty"`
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

// FieldError associates a validation error with the mount field it describes.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *FieldError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func mountFieldError(field, prefix, message string) error {
	return &FieldError{Field: field, Err: fmt.Errorf("%s: %s", prefix, message)}
}

var driveLetter = regexp.MustCompile(`^[D-Z]:$`)
var renameFile = os.Rename
var changeMu sync.Mutex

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
	ids := map[string]bool{}
	paths := []string{}
	for i, m := range f.Mounts {
		p := fmt.Sprintf("mount %d", i+1)
		if len(m.ID) != 12 {
			return fmt.Errorf("%s: id must be 12 hexadecimal characters", p)
		}
		if _, e := hex.DecodeString(m.ID); e != nil {
			return fmt.Errorf("%s: id must be 12 hexadecimal characters", p)
		}
		if ids[m.ID] {
			return fmt.Errorf("%s: duplicate mount id", p)
		}
		ids[m.ID] = true
		if m.What != "drive" && m.What != "folder" {
			return fmt.Errorf("%s: what must be drive or folder", p)
		}
		if m.What == "folder" && !id.Valid("fld", m.FolderID) {
			return mountFieldError("folder_id", p, "folder id is invalid")
		}
		if m.What == "drive" && m.FolderID != "" {
			return mountFieldError("folder_id", p, "whole drive cannot have a folder id")
		}
		if strings.TrimSpace(m.Name) == "" {
			return mountFieldError("name", p, "name is required")
		}
		if m.CacheGiB < 1 || m.CacheGiB > 1024 {
			return mountFieldError("cache_gib", p, "cache size must be 1..1024 GiB")
		}
		if runtime.GOOS == "windows" {
			if !driveLetter.MatchString(m.Letter) {
				return mountFieldError("letter", p, "letter must be D: through Z:")
			}
			if letters[strings.ToUpper(m.Letter)] {
				return mountFieldError("letter", p, "drive letter is already used by another mount")
			}
			letters[strings.ToUpper(m.Letter)] = true
			if m.Path != "" {
				return mountFieldError("path", p, "path is not used on Windows")
			}
		} else {
			if !filepath.IsAbs(m.Path) {
				return mountFieldError("path", p, "path must be absolute")
			}
			c := filepath.Clean(m.Path)
			if c != m.Path {
				return mountFieldError("path", p, "path must be cleaned")
			}
			home, e := os.UserHomeDir()
			if e == nil && c == filepath.Clean(home) {
				return mountFieldError("path", p, "path cannot be the home directory")
			}
			if c == string(filepath.Separator) {
				return mountFieldError("path", p, "path cannot be /")
			}
			for _, old := range paths {
				if within(c, old) || within(old, c) {
					return mountFieldError("path", p, "mount paths cannot contain or be inside another mount")
				}
			}
			paths = append(paths, c)
			if m.Letter != "" {
				return mountFieldError("letter", p, "drive letter is not used on this OS")
			}
		}
	}
	return nil
}

// ValidateTarget checks operating-system state for a mount being added or updated.
// ignoreID permits an update to retain its existing drive letter or path.
func ValidateTarget(f File, target Mount, ignoreID string) error {
	if err := Validate(f); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		bit := uint(strings.ToUpper(target.Letter)[0] - 'A')
		used, err := usedDrives()
		if err != nil {
			return fmt.Errorf("read used drive letters: %w", err)
		}
		if used&(uint32(1)<<bit) != 0 && !strings.EqualFold(target.ID, ignoreID) {
			return &FieldError{Field: "letter", Err: errors.New("drive letter is already in use")}
		}
		return nil
	}
	path := filepath.Clean(target.Path)
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &FieldError{Field: "path", Err: fmt.Errorf("inspect mount path: %w", err)}
	}
	if !st.IsDir() {
		return &FieldError{Field: "path", Err: errors.New("mount path is not a directory")}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return &FieldError{Field: "path", Err: fmt.Errorf("inspect mount path: %w", err)}
	}
	if len(entries) != 0 {
		return &FieldError{Field: "path", Err: errors.New("mount directory is not empty")}
	}
	return nil
}

// Change serializes load-change-save transactions in this process.
func Change(path string, update func(*File) error) error {
	changeMu.Lock()
	defer changeMu.Unlock()
	f, err := Load(path)
	if err != nil {
		return err
	}
	if err := update(&f); err != nil {
		return err
	}
	return Save(path, f)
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
