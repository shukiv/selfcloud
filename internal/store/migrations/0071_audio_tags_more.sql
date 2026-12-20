-- More of an audio file's tags: album artist, genres, track and disc with their totals, the year, and the lyrics.
--
-- The new values are columns of audio_tags (migration 0041), whose row is replaced whole when its blob is read again; an
-- existing row takes the defaults, which mean unknown, until then. Genres are joined by U+001F, at most four of 64
-- characters each. A number, a total or a year of 0 is unknown.
--
-- Lyrics have a table of their own, one row per blob, so the queries of a listing never carry them. As in audio_tags, a
-- row goes with its blob and with its account. Lyrics are plain text with line breaks, cut to 32 KiB by the reader.
--
-- The length and range checks here are a second bound on values the parent has already checked.

ALTER TABLE audio_tags ADD COLUMN album_artist TEXT NOT NULL DEFAULT '' CHECK (length(album_artist) <= 256);
ALTER TABLE audio_tags ADD COLUMN genres TEXT NOT NULL DEFAULT '' CHECK (length(genres) <= 260);
ALTER TABLE audio_tags ADD COLUMN track_no INTEGER NOT NULL DEFAULT 0 CHECK (track_no BETWEEN 0 AND 9999);
ALTER TABLE audio_tags ADD COLUMN track_total INTEGER NOT NULL DEFAULT 0 CHECK (track_total BETWEEN 0 AND 9999);
ALTER TABLE audio_tags ADD COLUMN disc_no INTEGER NOT NULL DEFAULT 0 CHECK (disc_no BETWEEN 0 AND 9999);
ALTER TABLE audio_tags ADD COLUMN disc_total INTEGER NOT NULL DEFAULT 0 CHECK (disc_total BETWEEN 0 AND 9999);
ALTER TABLE audio_tags ADD COLUMN year INTEGER NOT NULL DEFAULT 0 CHECK (year = 0 OR year BETWEEN 1000 AND 9999);

CREATE TABLE audio_lyrics (
    blob_id TEXT PRIMARY KEY REFERENCES blobs (id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    text TEXT NOT NULL CHECK (length(text) <= 32768)
) STRICT;
