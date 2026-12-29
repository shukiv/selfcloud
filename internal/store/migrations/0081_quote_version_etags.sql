-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A version made from a file with an unquoted tag such as etg_abc kept that tag. keepVersionID copies the node's
-- current tag into the version it makes when a file's content is replaced, and a chunked folder copy (before 0079)
-- gave files such a tag. The version download serves versions.etag, and clients refuse the unquoted form (If-Range),
-- so that version's download could not resume. Give each such row a fresh tag of the usual shape; a tag that starts
-- with a quote stays.
-- 0079 said versions.etag never held such a tag. That was wrong, for the reason above.
UPDATE versions SET etag = '"' || lower(hex(randomblob(16))) || '"' WHERE etag NOT LIKE '"%';
