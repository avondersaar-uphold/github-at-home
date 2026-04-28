package store

import "errors"

// AuroraBackend is the Postgres-backed Store implementation that targets
// RDS Aurora PostgreSQL Multi-AZ in production and a local Postgres container
// in Tier 1 dev (see docs/local-dev.md).
//
// All methods are stubs. Phase 1 of docs/phases.md fills them in. The type
// exists now so callers can depend on the Backend interface and so the
// scaffold compiles.

var ErrNotImplemented = errors.New("aurora backend: not implemented")

type AuroraBackend struct {
	dsn string
}

// NewAurora opens a connection pool against the given DSN. Stub: connection
// pool wiring (pgx), schema migrations, and IRSA-based auth land in Phase 1.
func NewAurora(dsn string) (*AuroraBackend, error) {
	return &AuroraBackend{dsn: dsn}, nil
}

func (a *AuroraBackend) Close() error { return nil }

func (a *AuroraBackend) SaveJob(*Job) error                            { return ErrNotImplemented }
func (a *AuroraBackend) GetJob(string) (*Job, error)                   { return nil, ErrNotImplemented }
func (a *AuroraBackend) ListJobs(func(*Job) bool) ([]*Job, error)      { return nil, ErrNotImplemented }
func (a *AuroraBackend) UpdateJobStatus(string, JobStatus) error       { return ErrNotImplemented }

func (a *AuroraBackend) SaveRunner(*RunnerInfo) error                  { return ErrNotImplemented }
func (a *AuroraBackend) GetRunner(string) (*RunnerInfo, error)         { return nil, ErrNotImplemented }
func (a *AuroraBackend) ListRunners() ([]*RunnerInfo, error)           { return nil, ErrNotImplemented }

func (a *AuroraBackend) AppendLog(*LogEntry) error                     { return ErrNotImplemented }
func (a *AuroraBackend) GetJobLogs(string) ([]*LogEntry, error)        { return nil, ErrNotImplemented }

func (a *AuroraBackend) SaveRepo(*RepoRecord) error                    { return ErrNotImplemented }
func (a *AuroraBackend) GetRepo(string) (*RepoRecord, error)           { return nil, ErrNotImplemented }
func (a *AuroraBackend) ListRepos() ([]*RepoRecord, error)             { return nil, ErrNotImplemented }

func (a *AuroraBackend) SaveK8sJob(*K8sJobRecord) error                { return ErrNotImplemented }
func (a *AuroraBackend) GetK8sJobByJobID(string) (*K8sJobRecord, error) { return nil, ErrNotImplemented }
func (a *AuroraBackend) UpdateK8sJobPhase(string, string) error        { return ErrNotImplemented }

func (a *AuroraBackend) SaveRun(*RunRecord) error                      { return ErrNotImplemented }
func (a *AuroraBackend) GetRun(string) (*RunRecord, error)             { return nil, ErrNotImplemented }
func (a *AuroraBackend) ListRuns(func(*RunRecord) bool) ([]*RunRecord, error) {
	return nil, ErrNotImplemented
}
func (a *AuroraBackend) UpdateRunStatus(string, string) error          { return ErrNotImplemented }

func (a *AuroraBackend) SaveUser(*User) error                          { return ErrNotImplemented }
func (a *AuroraBackend) GetUser(string) (*User, error)                 { return nil, ErrNotImplemented }
func (a *AuroraBackend) ListUsers() ([]*User, error)                   { return nil, ErrNotImplemented }
func (a *AuroraBackend) DeleteUser(string) error                       { return ErrNotImplemented }

var _ Backend = (*AuroraBackend)(nil)
