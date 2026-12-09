// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/store"
)

// At the per-store delivery cap, a copy reports each file to five subscribed endpoints and summarizes the same tree for
// six: files times endpoints is the cost (decision 27).
func TestWebhookCopyFanoutLimit(t *testing.T) {
	t.Parallel()
	if store.WebhookDeliveryLimit != 5000 || store.WebhookFolderThreshold != 1000 {
		t.Fatalf("production webhook limits = delivery %d, folder %d; want 5000 and 1000", store.WebhookDeliveryLimit, store.WebhookFolderThreshold)
	}
	for _, c := range []struct {
		endpoints int
		perFile   bool
	}{{5, true}, {6, false}} {
		t.Run(fmt.Sprintf("%d-endpoints", c.endpoints), func(t *testing.T) {
			t.Parallel()
			fx := newWebhookFixtureWithStoreOptions(t, store.Options{WebhookDeliveryLimit: 10})
			for i := 0; i < c.endpoints; i++ {
				fx.create(t, map[string]any{"url": fmt.Sprintf("https://hooks%d.example.com/in", i), "events": []string{"file.created"}})
			}
			one := newFolder(t, fx.s, fx.key, fx.acc.ID, "One")
			dir := bulkDir(t, fx.s, fx.acc.ID, one.ID, 2)

			seen := len(outboxOf(t, fx.s, fx.acc.ID))
			wantStatus(t, call(t, fx.s, "POST", "/api/v1/nodes/"+dir+"/copy", fx.key, map[string]any{"name": "copied"}), 201)
			evs := outboxOf(t, fx.s, fx.acc.ID)[seen:]
			if c.perFile {
				checkBulkEventsMode(t, evs, 2, "file.created", true)
			} else if len(evs) != 1 || evs[0].Type != "file.created" || !strings.Contains(evs[0].Payload, `"subtree":true`) {
				t.Fatalf("%d endpoints: %d events, want one file.created folder summary", c.endpoints, len(evs))
			}
		})
	}
}
