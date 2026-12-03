-- The notification of an import's end (design section 14, decision 98). An import tells the person who started it how it
-- ended: done, failed, or stopped by someone else. Such a notification has no comment: it names the import, and the
-- import's target node, so the reach check of the existing notifications applies to it unchanged.
--
-- Three columns on import_jobs keep what the notification says, read when it is listed or mailed: the archive's name
-- (the upload's name, which the upload row loses when the import starts), the number of folders it wrote (the counts of
-- files and skipped entries are already there), and who cancelled it when that was not the person who started it.

ALTER TABLE import_jobs ADD COLUMN archive_name TEXT    NOT NULL DEFAULT '' CHECK (length(archive_name) <= 1024);
ALTER TABLE import_jobs ADD COLUMN dirs         INTEGER NOT NULL DEFAULT 0 CHECK (dirs >= 0);
ALTER TABLE import_jobs ADD COLUMN cancelled_by TEXT    NOT NULL DEFAULT '';

-- The import notices live in their own table, as the share notices do (decision 182): decision 120 keeps migrations from
-- 0051 on additive, so an older binary still reads the rows it knows. notifications.comment_id is NOT NULL and its kind
-- CHECK admits only mention and reply, and widening either would rebuild the table, which an older binary's list could
-- not read. The reads union the tables, so the list, the bell and the cursor treat them as one.
--
-- An import notice names no comment. Its idempotency key is (import_id, kind): a retried end must not make a second
-- notice, and neither must a second turn of the job. UNIQUE (user_id, comment_id, kind) in notifications would not stop
-- the second, since a SQLite UNIQUE treats NULLs as distinct; the UNIQUE below does.

CREATE TABLE import_notifications (
    id          TEXT    PRIMARY KEY,                            -- ntf_...
    account_id  TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id     TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL CHECK (kind IN ('import_done', 'import_failed', 'import_stopped')),
    node_id     TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    import_id   TEXT    NOT NULL REFERENCES import_jobs (id) ON DELETE CASCADE,
    actor_id    TEXT             REFERENCES users (id) ON DELETE SET NULL,
    created_at  INTEGER NOT NULL,
    read_at     INTEGER,
    UNIQUE (import_id, kind)
) STRICT;

CREATE INDEX import_notifications_user ON import_notifications (user_id, created_at DESC, id DESC);
CREATE INDEX import_notifications_unread ON import_notifications (user_id, created_at DESC) WHERE read_at IS NULL;
CREATE INDEX import_notifications_account ON import_notifications (account_id);
CREATE INDEX import_notifications_created ON import_notifications (created_at);
-- A node purge deletes its notices through the foreign key; this index avoids a scan per deleted node, as
-- notifications_node does (0033).
CREATE INDEX import_notifications_node ON import_notifications (node_id);

-- Its mail outbox is a second table too, for the same reason: notify_outbox.notification_id refers to notifications,
-- and a foreign key cannot point at one of two tables. The worker claims the union of the two outboxes, and every write
-- after a claim goes to the row's own table, by its own id.
CREATE TABLE import_notify_outbox (
    id              INTEGER PRIMARY KEY,
    account_id      TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    notification_id TEXT    NOT NULL UNIQUE REFERENCES import_notifications (id) ON DELETE CASCADE,
    state           TEXT    NOT NULL CHECK (state IN ('pending', 'sent', 'skipped', 'failed')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER NOT NULL,
    lease_until     INTEGER,
    last_error      TEXT    NOT NULL DEFAULT '' CHECK (length(last_error) <= 40),
    created_at      INTEGER NOT NULL,
    finished_at     INTEGER
) STRICT;

CREATE INDEX import_notify_outbox_due ON import_notify_outbox (state, next_attempt_at);
CREATE INDEX import_notify_outbox_user ON import_notify_outbox (user_id, state, next_attempt_at);
CREATE INDEX import_notify_outbox_account ON import_notify_outbox (account_id, state);
CREATE INDEX import_notify_outbox_done ON import_notify_outbox (state, finished_at);

-- The import notices are pruned with the comments' notices by age, so the index on created_at is their prune path.
