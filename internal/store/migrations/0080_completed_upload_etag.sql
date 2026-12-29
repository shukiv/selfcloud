-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A finished upload also remembers the ETag its commit made (node_etag). The completed answer sends this tag, not the
-- file's current one, so a client that deletes the file by that tag (an undo) meets 412 when the file has changed since.
-- Rows made before this column get NULL with no backfill: the answer then names the file but sends no ETag.
ALTER TABLE completed_uploads ADD COLUMN node_etag TEXT;
