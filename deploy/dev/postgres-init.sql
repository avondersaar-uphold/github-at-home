-- Initial schema bootstrap. Real schema lives in versioned migrations; this
-- file just ensures the database exists with sensible defaults for dev.
--
-- DO NOT add application tables here. Add them as migrations under
-- internal/store/migrations/ once that directory exists.

CREATE SCHEMA IF NOT EXISTS gah;

-- Tracks future expand-contract migrations. Empty in dev; populated when
-- prod schema evolutions need it.
CREATE TABLE IF NOT EXISTS gah.migration_state (
    component TEXT PRIMARY KEY,
    mode      TEXT NOT NULL CHECK (mode IN (
        'old_only',
        'dual_write_old_read',
        'dual_write_new_read',
        'new_only'
    )),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
