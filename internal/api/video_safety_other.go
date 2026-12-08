// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package api

func videoBinariesSafe(...string) error { return nil }
