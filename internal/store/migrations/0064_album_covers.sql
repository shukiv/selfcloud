-- Album covers found online (decision 257, slice ac1).
--
-- One row is one (artist, album) pair, keyed by covers.Key: NFC, lower-case, trimmed, inner white space collapsed and the
-- two sides joined by 0x1f. The cache is per installation because the cover of a public album is public data. The
-- account_id records only which account first queued a lookup, for the pending-row limits; access is still through a
-- node the caller may read, by that node's own tags.
--
-- state is pending while the search is queued, ready once the re-encoded JPEG is in place, and none when there is no
-- cover to find (a miss, or an image the server refuses). retry_at is, for pending, the earliest time to try, and for
-- none, the earliest time a caller may ask again. created_at and updated_at are milliseconds, as the derived table's
-- times are.

CREATE TABLE album_covers (
	key        TEXT PRIMARY KEY CHECK (length(key) BETWEEN 3 AND 1100),
	account_id TEXT NOT NULL,
	artist     TEXT NOT NULL CHECK (length(artist) BETWEEN 1 AND 512),
	album      TEXT NOT NULL CHECK (length(album) BETWEEN 1 AND 512),
	state      TEXT NOT NULL CHECK (state IN ('pending', 'ready', 'none')),
	mbid       TEXT,
	sha256     TEXT CHECK (sha256 IS NULL OR (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*')),
	size       INTEGER,
	attempts   INTEGER NOT NULL DEFAULT 0,
	retry_at   INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX album_covers_due ON album_covers (state, retry_at);
CREATE INDEX album_covers_account_state ON album_covers (account_id, state);
