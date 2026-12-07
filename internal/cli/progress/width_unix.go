// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package progress

import (
	"os"

	"golang.org/x/sys/unix"
)

// terminalWidth is the width of the terminal on standard error, or 80 when it is not one.
func terminalWidth() int {
	ws, err := unix.IoctlGetWinsize(int(os.Stderr.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 {
		return 80
	}
	return int(ws.Col)
}

func terminalHeight() int {
	ws, err := unix.IoctlGetWinsize(int(os.Stderr.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Row == 0 {
		return 24
	}
	return int(ws.Row)
}
