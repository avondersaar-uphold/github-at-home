-- push_events records every (repo, ref, new_sha) tuple we have ever
-- dispatched a workflow run for. The primary key acts as the idempotency
-- guard: a client retry, replica overlap, or post-receive hook double-fire
-- inserts onto the existing row instead of triggering a duplicate run.
--
-- We intentionally do not store the run_id here — recovery of "what run
-- did this push spawn?" can be answered by joining runs on (repo_name,
-- branch, sha). Keeping this table single-purpose lets the unique-insert
-- be a one-statement check.

CREATE TABLE IF NOT EXISTS push_events (
    repo_name   TEXT        NOT NULL,
    ref         TEXT        NOT NULL,
    new_sha     TEXT        NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (repo_name, ref, new_sha)
);
