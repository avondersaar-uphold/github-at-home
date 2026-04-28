-- Initial schema for the Aurora-backed Store. Mirrors the seven bbolt buckets
-- used in the legacy localdev backend: jobs, runners, logs, repos, k8sjobs,
-- runs, users.
--
-- Forward-only by default (per docs/phases.md). The matching down migration
-- exists for local dev resets only.

CREATE TABLE IF NOT EXISTS jobs (
    id              TEXT PRIMARY KEY,
    workflow_name   TEXT NOT NULL,
    workflow_file   TEXT NOT NULL,
    job_name        TEXT NOT NULL,
    target_job_id   TEXT NOT NULL,
    status          TEXT NOT NULL,
    runner_id       TEXT,
    repo_path       TEXT NOT NULL,
    git_ref         TEXT NOT NULL,
    git_sha         TEXT NOT NULL,
    event_name      TEXT NOT NULL,
    workflow_yaml   BYTEA,
    event_json      BYTEA,
    secrets         JSONB,
    vars            JSONB,
    env             JSONB,
    platforms       JSONB,
    labels          JSONB,
    default_branch  TEXT NOT NULL,
    clone_url       TEXT,
    outputs         JSONB,
    error_message   TEXT,
    created_at      TIMESTAMPTZ NOT NULL,
    started_at      TIMESTAMPTZ,
    completed_at    TIMESTAMPTZ,
    stage_index     INTEGER NOT NULL DEFAULT 0,
    run_id          TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS jobs_status_idx ON jobs (status);
CREATE INDEX IF NOT EXISTS jobs_run_id_idx ON jobs (run_id);

CREATE TABLE IF NOT EXISTS runners (
    id              TEXT PRIMARY KEY,
    labels          JSONB NOT NULL,
    max_concurrent  INTEGER NOT NULL,
    active_jobs     JSONB,
    hostname        TEXT NOT NULL,
    os              TEXT NOT NULL,
    arch            TEXT NOT NULL,
    registered_at   TIMESTAMPTZ NOT NULL,
    last_heartbeat  TIMESTAMPTZ,
    online          BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS logs (
    job_id      TEXT NOT NULL,
    line_number BIGINT NOT NULL,
    step_id     TEXT,
    timestamp   TIMESTAMPTZ NOT NULL,
    message     TEXT NOT NULL,
    level       TEXT,
    PRIMARY KEY (job_id, line_number)
);

CREATE INDEX IF NOT EXISTS logs_job_id_idx ON logs (job_id);

CREATE TABLE IF NOT EXISTS repos (
    name                TEXT PRIMARY KEY,
    default_branch      TEXT NOT NULL,
    trigger_auto        BOOLEAN NOT NULL DEFAULT TRUE,
    workflow_filter     JSONB,
    approval_workflows  JSONB,
    created_at          TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS k8s_jobs (
    job_id     TEXT PRIMARY KEY,
    k8s_name   TEXT NOT NULL,
    namespace  TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    phase      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
    id           TEXT PRIMARY KEY,
    repo_name    TEXT NOT NULL,
    branch       TEXT NOT NULL,
    sha          TEXT NOT NULL,
    job_ids      JSONB NOT NULL,
    status       TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS runs_repo_name_idx ON runs (repo_name);
CREATE INDEX IF NOT EXISTS runs_status_idx ON runs (status);

CREATE TABLE IF NOT EXISTS users (
    name       TEXT PRIMARY KEY,
    ssh_keys   JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);
