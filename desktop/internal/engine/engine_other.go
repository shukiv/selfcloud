//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"log"
	"runtime"
)

// ForThisOS returns the platform mount engine.
func ForThisOS(*log.Logger) Engine { return unavailableForOS{} }

type unavailableForOS struct{ Unavailable }

func (unavailableForOS) Available() (bool, string) {
	if runtime.GOOS == "windows" {
		return false, "windowsUnavailable"
	}
	return Unavailable{}.Available()
}
