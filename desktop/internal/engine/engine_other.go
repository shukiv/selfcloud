//go:build !linux && !windows

// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import "log"

// ForThisOS returns the platform mount engine.
func ForThisOS(*log.Logger) Engine { return Unavailable{} }
