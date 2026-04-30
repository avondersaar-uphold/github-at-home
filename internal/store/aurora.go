package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// AuroraBackend is the Postgres-backed Store implementation that targets
// RDS Aurora PostgreSQL Multi-AZ in production and a local Postgres container
// in Tier 1 dev (see docs/local-dev.md).
//
// All app code should depend on the Backend interface, never on this concrete
// type. Production deployments select Aurora via Open(); the bbolt fallback
// only exists when built with `-tags localdev`.

type AuroraBackend struct {
	pool *pgxpool.Pool
}

// NewAurora opens a pgx connection pool against the given DSN, runs any
// outstanding migrations, and verifies connectivity. The pool is sized for
// many short-lived statements; tune via DSN params (pool_max_conns, etc).
//
// IRSA-based auth: production callers pre-resolve the IAM token and bake it
// into the DSN before calling NewAurora. We do not refresh tokens here.
func NewAurora(dsn string) (*AuroraBackend, error) {
	if dsn == "" {
		return nil, errors.New("aurora: empty DSN")
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("aurora: parse DSN: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("aurora: open pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("aurora: ping: %w", err)
	}

	if err := runMigrations(dsn); err != nil {
		pool.Close()
		return nil, fmt.Errorf("aurora: migrate: %w", err)
	}

	return &AuroraBackend{pool: pool}, nil
}

// runMigrations executes any outstanding migrations from the embedded
// migrations/ directory. Idempotent — calling on an up-to-date schema is a
// no-op.
func runMigrations(dsn string) error {
	src, err := iofs.New(migrationFS, "migrations")
	if err != nil {
		return fmt.Errorf("source: %w", err)
	}

	db := sql.OpenDB(stdlib.GetConnector(*mustParseConn(dsn)))
	defer db.Close()

	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{})
	if err != nil {
		return fmt.Errorf("driver: %w", err)
	}

	m, err := migrate.NewWithInstance("iofs", src, "pgx5", driver)
	if err != nil {
		return fmt.Errorf("migrator: %w", err)
	}

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	return nil
}

func mustParseConn(dsn string) *pgx.ConnConfig {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		panic(fmt.Sprintf("aurora: parse conn: %v", err))
	}
	return cfg
}

func (a *AuroraBackend) Close() error {
	a.pool.Close()
	return nil
}

// ---------- helpers ----------

// jsonb marshals to a []byte for JSONB columns. nil maps/slices write SQL NULL.
func jsonb(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case map[string]string:
		if x == nil {
			return nil, nil
		}
	case []string:
		if x == nil {
			return nil, nil
		}
	case []SSHKey:
		if x == nil {
			return nil, nil
		}
	}
	return json.Marshal(v)
}

func decodeJSON[T any](raw []byte, dst *T) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func nullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return *t
}

func timePtr(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time
}

// ---------- Jobs ----------

const jobColumns = `id, workflow_name, workflow_file, job_name, target_job_id, status,
    runner_id, repo_path, git_ref, git_sha, event_name, workflow_yaml, event_json,
    secrets, vars, env, platforms, labels, default_branch, clone_url, outputs,
    error_message, created_at, started_at, completed_at, stage_index, run_id`

func (a *AuroraBackend) SaveJob(j *Job) error {
	ctx, cancel := defaultCtx()
	defer cancel()

	secrets, _ := jsonb(j.Secrets)
	vars, _ := jsonb(j.Vars)
	env, _ := jsonb(j.Env)
	platforms, _ := jsonb(j.Platforms)
	labels, _ := jsonb(j.Labels)
	outputs, _ := jsonb(j.Outputs)

	_, err := a.pool.Exec(ctx, `
        INSERT INTO jobs (`+jobColumns+`) VALUES (
            $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)
        ON CONFLICT (id) DO UPDATE SET
            workflow_name=EXCLUDED.workflow_name,
            workflow_file=EXCLUDED.workflow_file,
            job_name=EXCLUDED.job_name,
            target_job_id=EXCLUDED.target_job_id,
            status=EXCLUDED.status,
            runner_id=EXCLUDED.runner_id,
            repo_path=EXCLUDED.repo_path,
            git_ref=EXCLUDED.git_ref,
            git_sha=EXCLUDED.git_sha,
            event_name=EXCLUDED.event_name,
            workflow_yaml=EXCLUDED.workflow_yaml,
            event_json=EXCLUDED.event_json,
            secrets=EXCLUDED.secrets,
            vars=EXCLUDED.vars,
            env=EXCLUDED.env,
            platforms=EXCLUDED.platforms,
            labels=EXCLUDED.labels,
            default_branch=EXCLUDED.default_branch,
            clone_url=EXCLUDED.clone_url,
            outputs=EXCLUDED.outputs,
            error_message=EXCLUDED.error_message,
            started_at=EXCLUDED.started_at,
            completed_at=EXCLUDED.completed_at,
            stage_index=EXCLUDED.stage_index,
            run_id=EXCLUDED.run_id
    `,
		j.ID, j.WorkflowName, j.WorkflowFile, j.JobName, j.TargetJobID, string(j.Status),
		nullableString(j.RunnerID), j.RepoPath, j.GitRef, j.GitSHA, j.EventName,
		j.WorkflowYAML, j.EventJSON,
		secrets, vars, env, platforms, labels,
		j.DefaultBranch, nullableString(j.CloneURL), outputs,
		nullableString(j.ErrorMessage), j.CreatedAt,
		nullableTime(&j.StartedAt), nullableTime(&j.CompletedAt),
		j.StageIndex, j.RunID,
	)
	return err
}

func (a *AuroraBackend) GetJob(id string) (*Job, error) {
	ctx, cancel := defaultCtx()
	defer cancel()

	row := a.pool.QueryRow(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id=$1`, id)
	job, err := scanJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("job not found: %s", id)
	}
	return job, err
}

func (a *AuroraBackend) ListJobs(filter func(*Job) bool) ([]*Job, error) {
	ctx, cancel := defaultCtx()
	defer cancel()

	rows, err := a.pool.Query(ctx, `SELECT `+jobColumns+` FROM jobs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		if filter == nil || filter(j) {
			jobs = append(jobs, j)
		}
	}
	return jobs, rows.Err()
}

// ClaimQueuedJob atomically picks the oldest queued job and flips it to
// assigned. SKIP LOCKED lets a transiently-overlapping second claimer move on
// to the next row instead of blocking or seeing the same job twice.
func (a *AuroraBackend) ClaimQueuedJob() (*Job, error) {
	ctx, cancel := defaultCtx()
	defer cancel()

	row := a.pool.QueryRow(ctx, `
        UPDATE jobs SET status='assigned'
        WHERE id = (
            SELECT id FROM jobs
            WHERE status='queued'
            ORDER BY created_at
            LIMIT 1
            FOR UPDATE SKIP LOCKED
        )
        RETURNING `+jobColumns)
	job, err := scanJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return job, err
}

// UnblockStage flips every blocked job at (run_id, stage_index) to queued so
// the next ClaimQueuedJob picks them up. Idempotent — re-running on an already
// unblocked stage is a no-op.
func (a *AuroraBackend) UnblockStage(runID string, stageIndex int) error {
	ctx, cancel := defaultCtx()
	defer cancel()

	_, err := a.pool.Exec(ctx, `
        UPDATE jobs SET status='queued'
        WHERE run_id=$1 AND stage_index=$2 AND status='blocked'
    `, runID, stageIndex)
	return err
}

func (a *AuroraBackend) UpdateJobStatus(id string, status JobStatus) error {
	ctx, cancel := defaultCtx()
	defer cancel()

	now := time.Now()
	var startedAt, completedAt any
	if status == JobStatusRunning {
		startedAt = now
	}
	if status.IsTerminal() {
		completedAt = now
	}

	_, err := a.pool.Exec(ctx, `
        UPDATE jobs SET
            status=$2,
            started_at=COALESCE($3, started_at),
            completed_at=COALESCE($4, completed_at)
        WHERE id=$1
    `, id, string(status), startedAt, completedAt)
	if err != nil {
		return err
	}
	return nil
}

// scanner is satisfied by both pgx.Row and pgx.Rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanJob(row scanner) (*Job, error) {
	var j Job
	var (
		runnerID, cloneURL, errMsg sql.NullString
		startedAt, completedAt     sql.NullTime
		secrets, vars, env         []byte
		platforms, labels, outputs []byte
		status                     string
	)
	err := row.Scan(
		&j.ID, &j.WorkflowName, &j.WorkflowFile, &j.JobName, &j.TargetJobID, &status,
		&runnerID, &j.RepoPath, &j.GitRef, &j.GitSHA, &j.EventName,
		&j.WorkflowYAML, &j.EventJSON,
		&secrets, &vars, &env, &platforms, &labels,
		&j.DefaultBranch, &cloneURL, &outputs,
		&errMsg, &j.CreatedAt, &startedAt, &completedAt, &j.StageIndex, &j.RunID,
	)
	if err != nil {
		return nil, err
	}
	j.Status = JobStatus(status)
	j.RunnerID = runnerID.String
	j.CloneURL = cloneURL.String
	j.ErrorMessage = errMsg.String
	j.StartedAt = timePtr(startedAt)
	j.CompletedAt = timePtr(completedAt)
	if err := decodeJSON(secrets, &j.Secrets); err != nil {
		return nil, err
	}
	if err := decodeJSON(vars, &j.Vars); err != nil {
		return nil, err
	}
	if err := decodeJSON(env, &j.Env); err != nil {
		return nil, err
	}
	if err := decodeJSON(platforms, &j.Platforms); err != nil {
		return nil, err
	}
	if err := decodeJSON(labels, &j.Labels); err != nil {
		return nil, err
	}
	if err := decodeJSON(outputs, &j.Outputs); err != nil {
		return nil, err
	}
	return &j, nil
}

// ---------- Runners ----------

func (a *AuroraBackend) SaveRunner(r *RunnerInfo) error {
	ctx, cancel := defaultCtx()
	defer cancel()

	labels, _ := jsonb(r.Labels)
	active, _ := jsonb(r.ActiveJobs)

	_, err := a.pool.Exec(ctx, `
        INSERT INTO runners (id, labels, max_concurrent, active_jobs, hostname, os, arch, registered_at, last_heartbeat, online)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
        ON CONFLICT (id) DO UPDATE SET
            labels=EXCLUDED.labels,
            max_concurrent=EXCLUDED.max_concurrent,
            active_jobs=EXCLUDED.active_jobs,
            hostname=EXCLUDED.hostname,
            os=EXCLUDED.os,
            arch=EXCLUDED.arch,
            registered_at=EXCLUDED.registered_at,
            last_heartbeat=EXCLUDED.last_heartbeat,
            online=EXCLUDED.online
    `, r.ID, labels, r.MaxConcurrent, active, r.Hostname, r.OS, r.Arch,
		r.RegisteredAt, nullableTime(&r.LastHeartbeat), r.Online)
	return err
}

func (a *AuroraBackend) GetRunner(id string) (*RunnerInfo, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	row := a.pool.QueryRow(ctx, `
        SELECT id, labels, max_concurrent, active_jobs, hostname, os, arch, registered_at, last_heartbeat, online
        FROM runners WHERE id=$1`, id)
	r, err := scanRunner(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("runner not found: %s", id)
	}
	return r, err
}

func (a *AuroraBackend) ListRunners() ([]*RunnerInfo, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	rows, err := a.pool.Query(ctx, `
        SELECT id, labels, max_concurrent, active_jobs, hostname, os, arch, registered_at, last_heartbeat, online
        FROM runners`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runners []*RunnerInfo
	for rows.Next() {
		r, err := scanRunner(rows)
		if err != nil {
			return nil, err
		}
		runners = append(runners, r)
	}
	return runners, rows.Err()
}

// TouchRunnerHeartbeat is the hot-path heartbeat write. We deliberately
// avoid a full upsert: the heartbeat loop fires every few seconds per agent
// and only the timestamp + online flag change. Returns a not-found error
// when the runner row doesn't exist so callers can surface a registration
// error to a misbehaving agent.
func (a *AuroraBackend) TouchRunnerHeartbeat(runnerID string) error {
	ctx, cancel := defaultCtx()
	defer cancel()

	tag, err := a.pool.Exec(ctx, `
        UPDATE runners SET last_heartbeat=$2, online=TRUE WHERE id=$1
    `, runnerID, time.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("runner not found: %s", runnerID)
	}
	return nil
}

func scanRunner(row scanner) (*RunnerInfo, error) {
	var r RunnerInfo
	var labels, active []byte
	var lastHB sql.NullTime
	if err := row.Scan(&r.ID, &labels, &r.MaxConcurrent, &active, &r.Hostname,
		&r.OS, &r.Arch, &r.RegisteredAt, &lastHB, &r.Online); err != nil {
		return nil, err
	}
	r.LastHeartbeat = timePtr(lastHB)
	if err := decodeJSON(labels, &r.Labels); err != nil {
		return nil, err
	}
	if err := decodeJSON(active, &r.ActiveJobs); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---------- Logs ----------

func (a *AuroraBackend) AppendLog(e *LogEntry) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	_, err := a.pool.Exec(ctx, `
        INSERT INTO logs (job_id, line_number, step_id, timestamp, message, level)
        VALUES ($1,$2,$3,$4,$5,$6)
        ON CONFLICT (job_id, line_number) DO UPDATE SET
            step_id=EXCLUDED.step_id,
            timestamp=EXCLUDED.timestamp,
            message=EXCLUDED.message,
            level=EXCLUDED.level
    `, e.JobID, e.LineNumber, nullableString(e.StepID), e.Timestamp, e.Message, nullableString(e.Level))
	return err
}

func (a *AuroraBackend) GetJobLogs(jobID string) ([]*LogEntry, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	rows, err := a.pool.Query(ctx, `
        SELECT job_id, line_number, step_id, timestamp, message, level
        FROM logs WHERE job_id=$1 ORDER BY line_number`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []*LogEntry
	for rows.Next() {
		var e LogEntry
		var stepID, level sql.NullString
		if err := rows.Scan(&e.JobID, &e.LineNumber, &stepID, &e.Timestamp, &e.Message, &level); err != nil {
			return nil, err
		}
		e.StepID = stepID.String
		e.Level = level.String
		entries = append(entries, &e)
	}
	return entries, rows.Err()
}

// ---------- Repos ----------

func (a *AuroraBackend) SaveRepo(r *RepoRecord) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	filter, _ := jsonb(r.WorkflowFilter)
	approval, _ := jsonb(r.ApprovalWorkflows)
	_, err := a.pool.Exec(ctx, `
        INSERT INTO repos (name, default_branch, trigger_auto, workflow_filter, approval_workflows, created_at)
        VALUES ($1,$2,$3,$4,$5,$6)
        ON CONFLICT (name) DO UPDATE SET
            default_branch=EXCLUDED.default_branch,
            trigger_auto=EXCLUDED.trigger_auto,
            workflow_filter=EXCLUDED.workflow_filter,
            approval_workflows=EXCLUDED.approval_workflows
    `, r.Name, r.DefaultBranch, r.TriggerAuto, filter, approval, r.CreatedAt)
	return err
}

func (a *AuroraBackend) GetRepo(name string) (*RepoRecord, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	row := a.pool.QueryRow(ctx, `
        SELECT name, default_branch, trigger_auto, workflow_filter, approval_workflows, created_at
        FROM repos WHERE name=$1`, name)
	r, err := scanRepo(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("repo not found: %s", name)
	}
	return r, err
}

func (a *AuroraBackend) ListRepos() ([]*RepoRecord, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	rows, err := a.pool.Query(ctx, `
        SELECT name, default_branch, trigger_auto, workflow_filter, approval_workflows, created_at
        FROM repos ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var repos []*RepoRecord
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

func scanRepo(row scanner) (*RepoRecord, error) {
	var r RepoRecord
	var filter, approval []byte
	if err := row.Scan(&r.Name, &r.DefaultBranch, &r.TriggerAuto, &filter, &approval, &r.CreatedAt); err != nil {
		return nil, err
	}
	if err := decodeJSON(filter, &r.WorkflowFilter); err != nil {
		return nil, err
	}
	if err := decodeJSON(approval, &r.ApprovalWorkflows); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---------- K8s Jobs ----------

func (a *AuroraBackend) SaveK8sJob(r *K8sJobRecord) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	_, err := a.pool.Exec(ctx, `
        INSERT INTO k8s_jobs (job_id, k8s_name, namespace, created_at, phase)
        VALUES ($1,$2,$3,$4,$5)
        ON CONFLICT (job_id) DO UPDATE SET
            k8s_name=EXCLUDED.k8s_name,
            namespace=EXCLUDED.namespace,
            phase=EXCLUDED.phase
    `, r.JobID, r.K8sName, r.Namespace, r.CreatedAt, r.Phase)
	return err
}

func (a *AuroraBackend) GetK8sJobByJobID(jobID string) (*K8sJobRecord, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	var r K8sJobRecord
	err := a.pool.QueryRow(ctx, `
        SELECT job_id, k8s_name, namespace, created_at, phase FROM k8s_jobs WHERE job_id=$1
    `, jobID).Scan(&r.JobID, &r.K8sName, &r.Namespace, &r.CreatedAt, &r.Phase)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("k8s job not found: %s", jobID)
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (a *AuroraBackend) UpdateK8sJobPhase(jobID, phase string) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	tag, err := a.pool.Exec(ctx, `UPDATE k8s_jobs SET phase=$2 WHERE job_id=$1`, jobID, phase)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("k8s job not found: %s", jobID)
	}
	return nil
}

// ---------- Runs ----------

func (a *AuroraBackend) SaveRun(r *RunRecord) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	jobIDs, _ := jsonb(r.JobIDs)
	_, err := a.pool.Exec(ctx, `
        INSERT INTO runs (id, repo_name, branch, sha, job_ids, status, created_at, completed_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
        ON CONFLICT (id) DO UPDATE SET
            repo_name=EXCLUDED.repo_name,
            branch=EXCLUDED.branch,
            sha=EXCLUDED.sha,
            job_ids=EXCLUDED.job_ids,
            status=EXCLUDED.status,
            completed_at=EXCLUDED.completed_at
    `, r.ID, r.RepoName, r.Branch, r.SHA, jobIDs, r.Status, r.CreatedAt, nullableTime(&r.CompletedAt))
	return err
}

func (a *AuroraBackend) GetRun(id string) (*RunRecord, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	row := a.pool.QueryRow(ctx, `
        SELECT id, repo_name, branch, sha, job_ids, status, created_at, completed_at
        FROM runs WHERE id=$1`, id)
	r, err := scanRun(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("run not found: %s", id)
	}
	return r, err
}

func (a *AuroraBackend) ListRuns(filter func(*RunRecord) bool) ([]*RunRecord, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	rows, err := a.pool.Query(ctx, `
        SELECT id, repo_name, branch, sha, job_ids, status, created_at, completed_at
        FROM runs ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []*RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		if filter == nil || filter(r) {
			runs = append(runs, r)
		}
	}
	return runs, rows.Err()
}

func (a *AuroraBackend) UpdateRunStatus(id, status string) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	var completedAt any
	if status == "success" || status == "failure" || status == "hooks_complete" || status == "hooks_failed" {
		completedAt = time.Now()
	}
	tag, err := a.pool.Exec(ctx, `
        UPDATE runs SET status=$2,
            completed_at=COALESCE($3, completed_at)
        WHERE id=$1
    `, id, status, completedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("run not found: %s", id)
	}
	return nil
}

func scanRun(row scanner) (*RunRecord, error) {
	var r RunRecord
	var jobIDs []byte
	var completedAt sql.NullTime
	if err := row.Scan(&r.ID, &r.RepoName, &r.Branch, &r.SHA, &jobIDs, &r.Status, &r.CreatedAt, &completedAt); err != nil {
		return nil, err
	}
	r.CompletedAt = timePtr(completedAt)
	if err := decodeJSON(jobIDs, &r.JobIDs); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---------- Users ----------

func (a *AuroraBackend) SaveUser(u *User) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	keys, _ := jsonb(u.SSHKeys)
	_, err := a.pool.Exec(ctx, `
        INSERT INTO users (name, ssh_keys, created_at) VALUES ($1,$2,$3)
        ON CONFLICT (name) DO UPDATE SET ssh_keys=EXCLUDED.ssh_keys
    `, u.Name, keys, u.CreatedAt)
	return err
}

func (a *AuroraBackend) GetUser(name string) (*User, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	var u User
	var keys []byte
	err := a.pool.QueryRow(ctx, `
        SELECT name, ssh_keys, created_at FROM users WHERE name=$1
    `, name).Scan(&u.Name, &keys, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("user not found: %s", name)
	}
	if err != nil {
		return nil, err
	}
	if err := decodeJSON(keys, &u.SSHKeys); err != nil {
		return nil, err
	}
	return &u, nil
}

func (a *AuroraBackend) ListUsers() ([]*User, error) {
	ctx, cancel := defaultCtx()
	defer cancel()
	rows, err := a.pool.Query(ctx, `SELECT name, ssh_keys, created_at FROM users ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*User
	for rows.Next() {
		var u User
		var keys []byte
		if err := rows.Scan(&u.Name, &keys, &u.CreatedAt); err != nil {
			return nil, err
		}
		if err := decodeJSON(keys, &u.SSHKeys); err != nil {
			return nil, err
		}
		users = append(users, &u)
	}
	return users, rows.Err()
}

func (a *AuroraBackend) DeleteUser(name string) error {
	ctx, cancel := defaultCtx()
	defer cancel()
	_, err := a.pool.Exec(ctx, `DELETE FROM users WHERE name=$1`, name)
	return err
}

// ---------- Push events (idempotency) ----------

// RecordPushEvent inserts (repo, ref, new_sha) and returns fresh=true if the
// row was actually inserted. ON CONFLICT DO NOTHING + RowsAffected is the
// atomic signal: a duplicate insert reports 0 rows affected without raising
// a unique-violation, so callers don't need to inspect error codes.
func (a *AuroraBackend) RecordPushEvent(repoName, ref, newSHA string) (bool, error) {
	ctx, cancel := defaultCtx()
	defer cancel()

	tag, err := a.pool.Exec(ctx, `
        INSERT INTO push_events (repo_name, ref, new_sha, recorded_at)
        VALUES ($1, $2, $3, $4)
        ON CONFLICT (repo_name, ref, new_sha) DO NOTHING
    `, repoName, ref, newSHA, time.Now())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ---------- misc ----------

func defaultCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// guard against the unused-import gun: keep iofs/fs referenced even if a future
// edit removes it inline.
var _ fs.FS = migrationFS

var _ Backend = (*AuroraBackend)(nil)
