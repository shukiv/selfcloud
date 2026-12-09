// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package thumb

func seccompTestHelper() int       { return ExitLimits }
func videoMemoryParentHelper() int { return ExitLimits }
func videoMemoryChildHelper() int  { return ExitLimits }
func videoSeccompChildHelper() int { return ExitLimits }
