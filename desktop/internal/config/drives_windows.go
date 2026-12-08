//go:build windows

package config

import "golang.org/x/sys/windows"

func usedDrives() (uint32, error) { return windows.GetLogicalDrives() }
