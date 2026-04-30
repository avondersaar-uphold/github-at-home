-- Index supporting the scheduler's queue-on-store claim path.
--
-- ClaimQueuedJob does:
--     SELECT id FROM jobs WHERE status='queued' ORDER BY created_at
--     LIMIT 1 FOR UPDATE SKIP LOCKED
-- so we want a single ordered scan of just the queued rows.
--
-- UnblockStage does:
--     UPDATE jobs SET status='queued'
--     WHERE run_id=$1 AND stage_index=$2 AND status='blocked'
-- which is satisfied well enough by the existing jobs_run_id_idx.

CREATE INDEX IF NOT EXISTS jobs_status_created_at_idx
    ON jobs (status, created_at)
    WHERE status IN ('queued', 'blocked');
