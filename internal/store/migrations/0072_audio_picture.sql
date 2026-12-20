-- A tag read can identify a cover before the first thumbnail request.
-- Only the flag is stored. The picture itself stays in the audio file.
ALTER TABLE audio_tags ADD COLUMN has_picture INTEGER NOT NULL DEFAULT 0 CHECK (has_picture IN (0, 1));
