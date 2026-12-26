// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"testing"
	"time"
)

// TestEmptyTrashKeepsWhatWasTrashedAfterTheCutoff: a multi-step empty with trashed_before purges the roots
// trashed up to the cutoff and leaves one that reached the trash after it, whatever the step.
func TestEmptyTrashKeepsWhatWasTrashedAfterTheCutoff(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	fx.s.emptyTrashLimit = 2

	for i := 0; i < 3; i++ {
		n := putNode(t, fx.s, fx.key, fx.fld.ID, fmt.Sprintf("/old%d.txt", i), "o")
		wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+n.ID, fx.key, nil), 204)
	}
	cutoff := time.Now().UnixMilli()
	time.Sleep(5 * time.Millisecond)
	late := putNode(t, fx.s, fx.key, fx.fld.ID, "/late.txt", "l")
	wantStatus(t, call(t, fx.s, "DELETE", "/api/v1/nodes/"+late.ID, fx.key, nil), 204)

	path := fmt.Sprintf("/api/v1/trash/empty?trashed_before=%d", cutoff)
	first := decode[map[string]any](t, call(t, fx.s, "POST", path, fx.key, nil))
	if first["purged"] != float64(2) || first["more"] != true {
		t.Errorf("first empty = %v, want 2 purged and more", first)
	}
	second := decode[map[string]any](t, call(t, fx.s, "POST", path, fx.key, nil))
	if second["purged"] != float64(1) || second["more"] != false {
		t.Errorf("second empty = %v, want 1 purged and nothing more", second)
	}
	left := trashItems(t, fx, fx.key)
	if len(left) != 1 || left[0] != late.ID {
		t.Errorf("trash holds %v, want only the late item %s", left, late.ID)
	}
}

// TestEmptyTrashRefusesABadCutoff: trashed_before is a whole number of milliseconds, zero or more.
func TestEmptyTrashRefusesABadCutoff(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	for _, v := range []string{"abc", "-1", "1.5"} {
		wantStatus(t, call(t, fx.s, "POST", "/api/v1/trash/empty?trashed_before="+v, fx.key, nil), 400)
	}
}
