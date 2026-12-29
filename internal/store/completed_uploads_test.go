// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

// A finished upload's record keeps the ETag its commit made; a row made before the column existed reads "".
func TestCompletedUploadNodeETagRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	acc := newAccountRow(t, s, "A")
	now := Now()
	c := &CompletedUpload{ID: id.New("upl"), AccountID: acc, NodeID: id.New("nod"), NodeETag: `"e1"`, CreatedBy: "usr_test",
		CreatedKind: "user", Length: 5, CompletedAt: now, ExpiresAt: now.Add(time.Hour)}
	old := &CompletedUpload{ID: id.New("upl"), AccountID: acc, NodeID: id.New("nod"), CreatedBy: "usr_test",
		CreatedKind: "user", Length: 5, CompletedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertCompletedUpload(ctx, c); err != nil {
			return err
		}
		return tx.InsertCompletedUpload(ctx, old)
	}); err != nil {
		t.Fatal(err)
	}
	// A row made before the migration has NULL there, not an empty string.
	if _, err := s.w.ExecContext(ctx, "UPDATE completed_uploads SET node_etag = NULL WHERE id = ?", old.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.CompletedUpload(ctx, acc, c.ID)
	if err != nil || got.NodeETag != `"e1"` {
		t.Fatalf("NodeETag = %q, %v, want %q", got.NodeETag, err, `"e1"`)
	}
	got, err = s.CompletedUpload(ctx, acc, old.ID)
	if err != nil || got.NodeETag != "" {
		t.Fatalf("NodeETag of a row without one = %q, %v, want empty", got.NodeETag, err)
	}
}
