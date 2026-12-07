// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package progress

// terminalWidth is 80 where the system gives no window size.
func terminalWidth() int  { return 80 }
func terminalHeight() int { return 24 }
