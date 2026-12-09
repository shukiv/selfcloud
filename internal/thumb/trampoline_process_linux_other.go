// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && !amd64

package thumb

func trampolineForkVforkSyscalls() []uint32 { return nil }
