-- The derived budget reads the sum of the ready sizes, on every install and every eviction pass, and the install
-- does it inside the single write transaction. derived_lru (state, last_used_at) has no size, so that sum read every
-- ready row of every account from the table. This index holds (state, size), so the sum reads only the index.
-- A partial index over the ready rows (size WHERE state = 'ready') was tried first: SQLite's planner kept choosing
-- derived_lru for the equality on state and never used it, so the plain two-column index is used instead.
CREATE INDEX derived_ready_size ON derived (state, size);
