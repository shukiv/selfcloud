-- SPDX-License-Identifier: AGPL-3.0-or-later

-- With foreign keys on, SQLite looks up the child rows each time a parent row goes. When the child column leads no
-- index, that lookup scans the whole child table, across all accounts, inside the write transaction: purging a folder of
-- 10,000 nodes scans each such table 10,000 times while every other writer waits. These indexes turn each lookup into a
-- search (media_bookmarks_node, migration 0060, does the same for its table).

-- parent nodes
CREATE INDEX account_templates_node_fk ON account_templates (node_id);
CREATE INDEX book_annotations_node_fk ON book_annotations (node_id);
CREATE INDEX import_jobs_parent_fk ON import_jobs (parent_id);
CREATE INDEX media_resume_node_fk ON media_resume (node_id);
CREATE INDEX reading_positions_node_fk ON reading_positions (node_id);
CREATE INDEX share_notifications_node_fk ON share_notifications (node_id);
CREATE INDEX stars_node_fk ON stars (node_id);
CREATE INDEX uploads_parent_fk ON uploads (parent_id);
CREATE INDEX wopi_sessions_node_fk ON wopi_sessions (node_id);
-- parent versions
CREATE INDEX wopi_locks_version_fk ON wopi_locks (version_id);
-- parent comments
CREATE INDEX comments_parent_fk ON comments (parent_id);
-- parent access_requests
CREATE INDEX share_notifications_request_fk ON share_notifications (request_id);
-- parent folders
CREATE INDEX bundle_jobs_folder_fk ON bundle_jobs (folder_id);
CREATE INDEX hidden_folders_folder_fk ON hidden_folders (folder_id);
CREATE INDEX import_jobs_folder_fk ON import_jobs (folder_id);
CREATE INDEX uploads_folder_fk ON uploads (folder_id);
