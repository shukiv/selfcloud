//go:build !windows

package app

func driveInUse(string) bool { return false }
