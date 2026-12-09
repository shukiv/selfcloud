-- A guarded upload replacement only applies to the file version the client read.
ALTER TABLE uploads ADD COLUMN if_match TEXT NOT NULL DEFAULT '';
