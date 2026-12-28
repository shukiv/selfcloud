-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A terminal approved, or an app password made, in a session that an account key's sign-in link started also remembers
-- the key, so the revoke of the key ends them (decision 287). The request carries the key from the approval to the poll,
-- which copies it onto the device. Existing rows get key_id NULL with no backfill. NULL means not tied to any key, so a revoke never touches them.
ALTER TABLE cli_device_requests ADD COLUMN key_id TEXT;
ALTER TABLE cli_devices ADD COLUMN key_id TEXT;
ALTER TABLE app_passwords ADD COLUMN key_id TEXT;
CREATE INDEX cli_device_requests_key ON cli_device_requests (account_id, key_id) WHERE key_id IS NOT NULL;
CREATE INDEX cli_devices_key ON cli_devices (account_id, key_id) WHERE key_id IS NOT NULL;
CREATE INDEX app_passwords_key ON app_passwords (account_id, key_id) WHERE key_id IS NOT NULL;
