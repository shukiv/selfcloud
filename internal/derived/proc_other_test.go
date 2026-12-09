// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package derived

import "testing"

func setChildSubreaper(t *testing.T) {}
