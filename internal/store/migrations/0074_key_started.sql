-- Revoking an account key also ends what the key started (decision 287). A sign-in link remembers the key that made
-- it, a session remembers the key whose link started it, and a webhook endpoint remembers when the key that registered it
-- was revoked, so the revoke can end the sessions, cancel the unspent links and hold the endpoints.
-- Rows made before this migration keep NULL and are never touched by a revoke. webhook_endpoints is the parent of other
-- tables (ON DELETE CASCADE), so it only gets a column here, never a rebuild.
ALTER TABLE sign_in_links ADD COLUMN key_id TEXT;
ALTER TABLE sessions ADD COLUMN key_id TEXT;
ALTER TABLE webhook_endpoints ADD COLUMN key_revoked_at INTEGER;
CREATE INDEX sessions_key ON sessions (key_id) WHERE key_id IS NOT NULL;
CREATE INDEX sign_in_links_key ON sign_in_links (key_id) WHERE key_id IS NOT NULL;
