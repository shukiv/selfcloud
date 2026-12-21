// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux && !windows

package app

import "errors"

func startAtLogin() (bool, error) { return false, errors.New("start at login is not supported") }
func setStartAtLogin(bool) error  { return errors.New("start at login is not supported") }
