-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A finished upload remembers the file it made (design decision 288).
--
-- A tus upload's row goes in the same transaction that makes its file. A client whose last answer was lost then finds
-- no upload and cannot tell a finished one from one that never was. This row answers it: the upload's ID, who made it
-- and the file it became, kept until the deadline the upload would have had after its last write. It is not an upload:
-- no quota, listing or reservation path reads it. node_id has no foreign key, since the file may be deleted before the
-- row expires; the answer then names no file. Times are Unix milliseconds.

CREATE TABLE completed_uploads (
    id           TEXT    PRIMARY KEY,
    account_id   TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    node_id      TEXT    NOT NULL,
    created_by   TEXT    NOT NULL,
    created_kind TEXT    NOT NULL,
    visitor_id   TEXT    NOT NULL DEFAULT '',
    length       INTEGER NOT NULL,
    completed_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
) STRICT;

CREATE INDEX completed_uploads_expires ON completed_uploads (expires_at);
