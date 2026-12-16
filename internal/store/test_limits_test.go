// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import "testing"

func setTestLimits(s *Store, webhookFolderThreshold, webhookDeliveryLimit, webhookNodeCap, webhookPendingLimit,
	notifyAccountPendingLimit, notifyPendingLimit int) {
	s.webhookFolderThreshold = webhookFolderThreshold
	s.webhookDeliveryLimit = webhookDeliveryLimit
	s.webhookNodeCap = webhookNodeCap
	s.webhookPendingLimit = webhookPendingLimit
	s.notifyAccountPendingLimit = notifyAccountPendingLimit
	s.notifyPendingLimit = notifyPendingLimit
}

func TestStoreLimitDefaults(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	check := func(label string, folderThreshold, deliveryLimit, nodeCap, webhookPendingLimit, accountPendingLimit, pendingLimit int) {
		t.Helper()
		if folderThreshold != WebhookFolderThreshold || deliveryLimit != WebhookDeliveryLimit || nodeCap != WebhookNodeCap ||
			webhookPendingLimit != WebhookPendingLimit || accountPendingLimit != NotifyAccountPendingLimit ||
			pendingLimit != NotifyPendingLimit {
			t.Fatalf("%s limits = %d/%d/%d/%d/%d/%d, want production constants %d/%d/%d/%d/%d/%d", label,
				folderThreshold, deliveryLimit, nodeCap, webhookPendingLimit, accountPendingLimit, pendingLimit,
				WebhookFolderThreshold, WebhookDeliveryLimit, WebhookNodeCap, WebhookPendingLimit,
				NotifyAccountPendingLimit, NotifyPendingLimit)
		}
	}
	check("store", s.webhookFolderThreshold, s.webhookDeliveryLimit, s.webhookNodeCap, s.webhookPendingLimit,
		s.notifyAccountPendingLimit, s.notifyPendingLimit)
	if err := s.Write(t.Context(), func(tx *Tx) error {
		check("transaction", tx.webhookFolderThreshold, tx.webhookDeliveryLimit, tx.webhookNodeCap, tx.webhookPendingLimit,
			tx.notifyAccountPendingLimit, tx.notifyPendingLimit)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
