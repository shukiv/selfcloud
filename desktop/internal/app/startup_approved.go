// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// shortcut: reads only the first byte low bit (0x02 on, 0x03 off): the widely reported convention, not documented by Microsoft; check more on a real Windows machine.
func approvedDisabled(data []byte) bool {
	return len(data) > 0 && data[0]&1 != 0
}
