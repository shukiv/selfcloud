// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !releasekeys

package releasekeys

import "testing"

func TestABuildWithoutTheTagHasNoKey(t *testing.T) {
	if got := Keys(); len(got) != 0 {
		t.Errorf("Keys() = %v, want none", got)
	}
}
