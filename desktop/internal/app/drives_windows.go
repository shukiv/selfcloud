//go:build windows

package app

import "golang.org/x/sys/windows"

func driveInUse(letter string) bool {
	b, err := windows.GetLogicalDrives()
	if err != nil {
		return true
	}
	if len(letter) == 0 {
		return true
	}
	return b&(uint32(1)<<uint(letter[0]-'A')) != 0
}
