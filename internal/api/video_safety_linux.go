// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package api

import (
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func videoBinariesSafe(binaries ...string) error {
	for _, binary := range binaries {
		if binary == "" {
			return fmt.Errorf("codec binary is missing")
		}
		resolved, err := filepath.EvalSymlinks(binary)
		if err != nil {
			return fmt.Errorf("resolve codec binary %s: %w", binary, err)
		}
		if err := videoPathSafe(resolved); err != nil {
			return err
		}
		f, err := elf.Open(resolved)
		if err != nil {
			continue
		}
		for _, program := range f.Progs {
			if program.Type != elf.PT_INTERP {
				continue
			}
			data, err := io.ReadAll(program.Open())
			if err != nil {
				f.Close()
				return fmt.Errorf("read ELF interpreter for %s: %w", resolved, err)
			}
			loader := string(data)
			for len(loader) > 0 && loader[len(loader)-1] == 0 {
				loader = loader[:len(loader)-1]
			}
			if loader != "" {
				if path, err := filepath.EvalSymlinks(loader); err == nil {
					loader = path
				}
				if err := videoPathSafe(loader); err != nil {
					f.Close()
					return err
				}
			}
		}
		f.Close()
	}
	return nil
}

func videoPathSafe(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat codec binary %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot inspect codec binary ownership for %s", path)
	}
	if stat.Uid == uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("codec binary or ELF loader %s is writable by the server user", path)
	}
	return nil
}
