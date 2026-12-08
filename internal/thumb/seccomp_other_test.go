// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package thumb

func seccompTestHelper() int { return ExitLimits }
