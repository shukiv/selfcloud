// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

type local struct{}

func (local) List(dir string) ([]Item, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		items = append(items, Item{Name: entry.Name(), Dir: !entry.Type().IsRegular() && entry.IsDir(), Size: info.Size(), Modified: info.ModTime()})
	}
	return items, nil
}

func (local) Exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

func (local) Mkdir(p string) error { return os.Mkdir(p, 0o755) }

func cleanLocalStart(dir string) string {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	return filepath.Clean(dir)
}
