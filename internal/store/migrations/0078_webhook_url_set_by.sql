-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A webhook endpoint remembers the key that last changed its URL (url_set_by) and, separately, the key that last rotated
-- its secret (secret_set_by), so the revoke of either key holds the endpoint too, not only the revoke of the key that
-- registered it (decision 287). Any key of the account may re-point or re-key an endpoint, and created_by never changes.
-- Two columns, since one would lose the key that chose the URL when another key rotates the secret afterwards.
-- Existing rows get NULL with no backfill: NULL means no key re-pointed or re-keyed it, so only created_by matches.
-- webhook_endpoints is the parent of other tables (ON DELETE CASCADE), so it only gets columns here. No index: the hold
-- already filters by account_id, which webhook_endpoints_account serves, and an account has few endpoints.
ALTER TABLE webhook_endpoints ADD COLUMN url_set_by TEXT;
ALTER TABLE webhook_endpoints ADD COLUMN secret_set_by TEXT;
