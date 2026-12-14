-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Where a user stopped reading an ebook (design decision 275).
--
-- A row is one user's place in one file. It is private to its user: no route reads another user's row, and the
-- cascades remove it with the user, with the file (the node) and with the account. Times are Unix milliseconds.

CREATE TABLE reading_positions (
    user_id     TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    node_id     TEXT    NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    account_id  TEXT    NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    locator     TEXT    NOT NULL CHECK (length(CAST(locator AS BLOB)) BETWEEN 1 AND 1024),
    fraction    REAL    NOT NULL CHECK (fraction >= 0 AND fraction <= 1),
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (user_id, node_id)
) STRICT;
