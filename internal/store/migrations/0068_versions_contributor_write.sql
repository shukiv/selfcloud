-- 1 marks a version made when a writer below editor replaced the content; it never counts toward the
-- version count limit and is never removed by that limit, including by the sweep. Age and keep-forever rules apply.
ALTER TABLE versions ADD COLUMN contributor_write INTEGER NOT NULL DEFAULT 0 CHECK (contributor_write IN (0, 1));
