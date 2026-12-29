-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A chunked folder copy gave every node it made an unquoted tag such as etg_abc, where every other writer gives a
-- strong quoted one. Clients refuse the unquoted form (If-Range, If-Match), so a copied file could not be resumed,
-- mounted or saved over. Give each such row a fresh tag of the usual shape, so an unquoted tag is never served again;
-- a tag that starts with a quote stays. Folders are left alone: a folder never serves its stored tag (dirETag
-- answers), so a stray one on a folder is inert.
-- The nodes_changes_update trigger (0062) records a journal row for each node this changes. That is wanted: the tag
-- changed.
-- No other table needs it: a copy carries no versions, so versions.etag never held such a tag.
UPDATE nodes SET etag = '"' || lower(hex(randomblob(16))) || '"' WHERE kind = 'file' AND etag NOT LIKE '"%';
