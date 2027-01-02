-- SPDX-License-Identifier: AGPL-3.0-or-later

-- An unfinished purge stays hidden until its root goes with the last batch.
CREATE TABLE purges (
    node_id    TEXT PRIMARY KEY REFERENCES nodes (id) ON DELETE CASCADE,
    account_id TEXT NOT NULL,
    started_at INTEGER NOT NULL
) STRICT;
