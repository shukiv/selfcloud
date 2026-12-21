// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build windows

package app

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const startupApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
const runValue = "Selfcloud Desktop"

func startAtLogin() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open startup registry key: %w", err)
	}
	defer key.Close()
	_, _, err = key.GetStringValue(runValue)
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read startup registry value: %w", err)
	}
	approved, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.QUERY_VALUE)
	if err == registry.ErrNotExist {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("open startup approved key: %w", err)
	}
	defer approved.Close()
	data, _, err := approved.GetBinaryValue(runValue)
	if err == registry.ErrNotExist {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read startup approved value: %w", err)
	}
	return !approvedDisabled(data), nil
}

func setStartAtLogin(enabled bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if !enabled {
		if err == registry.ErrNotExist {
			return clearStartupApproved()
		}
		if err != nil {
			return fmt.Errorf("open startup registry key: %w", err)
		}
		defer key.Close()
		if err := key.DeleteValue(runValue); err != nil && err != registry.ErrNotExist {
			return fmt.Errorf("remove startup registry value: %w", err)
		}
		return clearStartupApproved()
	}
	if err != nil {
		if err != registry.ErrNotExist {
			return fmt.Errorf("open startup registry key: %w", err)
		}
		key, _, err = registry.CreateKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("create startup registry key: %w", err)
		}
	}
	defer key.Close()
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find executable for startup: %w", err)
	}
	if err := key.SetStringValue(runValue, `"`+executable+`" --autostart`); err != nil {
		return fmt.Errorf("write startup registry value: %w", err)
	}
	return clearStartupApproved()
}

func clearStartupApproved() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.SET_VALUE)
	if err == registry.ErrNotExist {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open startup approved key: %w", err)
	}
	defer key.Close()
	if err := key.DeleteValue(runValue); err != nil && err != registry.ErrNotExist {
		return fmt.Errorf("clear startup approved value: %w", err)
	}
	return nil
}
