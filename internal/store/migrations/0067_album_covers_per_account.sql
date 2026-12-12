-- One row per (account, artist/album pair). A row is reached only by its own account; cover image files stay shared by
-- their SHA-256 on disk, which reveals nothing because a file is read only through the caller's own ready row.
CREATE TABLE album_covers_per_account (
	key        TEXT NOT NULL CHECK (length(key) BETWEEN 3 AND 1100),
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
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (account_id, key)
);
INSERT INTO album_covers_per_account SELECT key, account_id, artist, album, state, mbid, sha256, size, attempts, retry_at,
	created_at, updated_at FROM album_covers;
DROP TABLE album_covers;
ALTER TABLE album_covers_per_account RENAME TO album_covers;
CREATE INDEX album_covers_due ON album_covers (state, retry_at);
CREATE INDEX album_covers_account_state ON album_covers (account_id, state);
