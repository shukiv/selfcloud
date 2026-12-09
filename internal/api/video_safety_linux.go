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
	if reason := videoRootSafetyReason(os.Geteuid()); reason != "" {
		return fmt.Errorf("%s", reason)
	}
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

func videoRootSafetyReason(euid int) string {
	if euid == 0 {
		return "the server runs as root"
	}
	return ""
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
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("get server groups: %w", err)
	}
	effectiveGroups := make(map[uint32]struct{}, len(groups)+1)
	effectiveGroups[uint32(os.Getegid())] = struct{}{}
	for _, group := range groups {
		effectiveGroups[uint32(group)] = struct{}{}
	}
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		parentInfo, err := os.Stat(parent)
		if err != nil {
			return fmt.Errorf("stat codec parent directory %s: %w", parent, err)
		}
		parentStat, ok := parentInfo.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("cannot inspect codec parent directory ownership for %s", parent)
		}
		if reason := unsafeVideoParent(parentStat.Uid, parentStat.Gid, parentInfo.Mode(), uint32(os.Geteuid()), effectiveGroups); reason != "" {
			return fmt.Errorf("codec parent directory %s %s", parent, reason)
		}
		if parent == string(filepath.Separator) {
			break
		}
	}
	return nil
}

func unsafeVideoParent(owner, group uint32, mode os.FileMode, euid uint32, groups map[uint32]struct{}) string {
	if owner == euid {
		return "is owned by the server user"
	}
	sticky := mode&os.ModeSticky != 0
	if mode.Perm()&0o002 != 0 && !sticky {
		return "is writable by other users without the sticky bit"
	}
	if mode.Perm()&0o020 != 0 && !sticky {
		if _, ok := groups[group]; ok {
			return "is writable by one of the server's groups without the sticky bit"
		}
	}
	return ""
}
