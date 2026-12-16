-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Highlights and notes on ebook passages (design decision 277).
--
-- Each row is private to its user. Cascades remove it with the user, node and account. Times are Unix milliseconds.

CREATE TABLE book_annotations (
    id          TEXT    PRIMARY KEY,
    user_id     TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    node_id     TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    account_id  TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    locator     TEXT    NOT NULL CHECK (length(CAST(locator AS BLOB)) BETWEEN 1 AND 1024),
    color       TEXT    NOT NULL CHECK (color IN ('yellow', 'green', 'blue', 'pink')),
    quote       TEXT    NOT NULL CHECK (length(CAST(quote AS BLOB)) BETWEEN 1 AND 4000),
    note        TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(note AS BLOB)) <= 16000),
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
) STRICT;

CREATE INDEX book_annotations_user_node_created ON book_annotations (user_id, node_id, created_at);
