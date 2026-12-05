// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import "testing"

func TestRemoteCommandPredicate(t *testing.T) {
	for _, args := range [][]string{
		{"ls"},
		{"share", "ls"},
		{"version", "ls"},
	} {
		if !isRemoteCommand(args) {
			t.Errorf("%v is not recognised as a remote command", args)
		}
	}
	for _, args := range [][]string{
		{"update"},
		{"serve"},
		{"version"},
		{"frob"},
	} {
		if isRemoteCommand(args) {
			t.Errorf("%v is recognised as a remote command", args)
		}
	}
}
