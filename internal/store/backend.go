package store

// Backend is the storage contract every implementation must satisfy.
//
// Two implementations exist:
//
//   - *Store (bbolt) — the legacy single-process embedded store. Kept behind
//     the `localdev` build tag once the Aurora swap completes; useful for
//     offline work and unit tests.
//   - *AuroraBackend (Postgres) — the deployed implementation. See aurora.go.
//
// New code should depend on Backend, not on a concrete type. The bbolt *Store
// already satisfies this interface (its method set was the source).

type Backend interface {
	Close() error

	// Jobs
	SaveJob(*Job) error
	GetJob(id string) (*Job, error)
	ListJobs(filter func(*Job) bool) ([]*Job, error)
	UpdateJobStatus(id string, status JobStatus) error

	// ClaimQueuedJob atomically transitions the oldest job with status=queued
	// to status=assigned and returns it. Returns (nil, nil) when nothing is
	// ready. Multi-replica safe: in Aurora this is FOR UPDATE SKIP LOCKED so
	// concurrent claimers never see the same job.
	ClaimQueuedJob() (*Job, error)

	// UnblockStage flips every job in the given run+stage from blocked to
	// queued. Called when the previous stage completes successfully so the
	// scheduler's next ClaimQueuedJob picks them up.
	UnblockStage(runID string, stageIndex int) error

	// Runners
	SaveRunner(*RunnerInfo) error
	GetRunner(id string) (*RunnerInfo, error)
	ListRunners() ([]*RunnerInfo, error)

	// TouchRunnerHeartbeat advances last_heartbeat to now() and marks the
	// runner online. Lightweight one-statement update — used on the hot
	// heartbeat path where a full SaveRunner upsert would be wasteful.
	// Returns a not-found error if the runner has not been registered yet.
	TouchRunnerHeartbeat(runnerID string) error

	// Logs
	AppendLog(*LogEntry) error
	GetJobLogs(jobID string) ([]*LogEntry, error)

	// Repos
	SaveRepo(*RepoRecord) error
	GetRepo(name string) (*RepoRecord, error)
	ListRepos() ([]*RepoRecord, error)

	// K8s Jobs
	SaveK8sJob(*K8sJobRecord) error
	GetK8sJobByJobID(jobID string) (*K8sJobRecord, error)
	UpdateK8sJobPhase(jobID, phase string) error

	// Runs
	SaveRun(*RunRecord) error
	GetRun(id string) (*RunRecord, error)
	ListRuns(filter func(*RunRecord) bool) ([]*RunRecord, error)
	UpdateRunStatus(id, status string) error

	// Users
	SaveUser(*User) error
	GetUser(name string) (*User, error)
	ListUsers() ([]*User, error)
	DeleteUser(name string) error

	// RecordPushEvent records a (repo, ref, new_sha) tuple as having been
	// observed. Returns fresh=true only on the first insert; subsequent calls
	// for the same tuple return fresh=false with no error. The gitserver
	// post-receive path uses this to drop duplicate pushes before they reach
	// the scheduler, so a client retry or replica overlap cannot double-
	// dispatch a run.
	RecordPushEvent(repoName, ref, newSHA string) (fresh bool, err error)
}
