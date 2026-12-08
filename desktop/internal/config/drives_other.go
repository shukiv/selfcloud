//go:build !windows

package config

func usedDrives() (uint32, error) { return 0, nil }
