package store

import (
	"os"
	"testing"
	"time"
)

// Aurora integration tests run only when GAH_TEST_DSN is set. CI is expected
// to start a Postgres container and export this; local devs can:
//
//   docker compose -f docker-compose.dev.yml up -d postgres
//   GAH_TEST_DSN=postgres://gah:gah@localhost:5432/gah?sslmode=disable go test ./internal/store/
//
// The test creates and tears down its own data; it expects an empty schema
// (the migrator handles initial creation).

func newTestAurora(t *testing.T) *AuroraBackend {
	t.Helper()
	dsn := os.Getenv("GAH_TEST_DSN")
	if dsn == "" {
		t.Skip("GAH_TEST_DSN not set; skipping Aurora integration test")
	}
	a, err := NewAurora(dsn)
	if err != nil {
		t.Fatalf("NewAurora: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func TestAuroraJobRoundTrip(t *testing.T) {
	a := newTestAurora(t)

	j := &Job{
		ID:           "test-job-" + t.Name(),
		WorkflowName: "ci",
		WorkflowFile: "ci.yml",
		JobName:      "build",
		TargetJobID:  "build",
		Status:       JobStatusQueued,
		RepoPath:     "/data/repos/test.git",
		GitRef:       "refs/heads/main",
		GitSHA:       "abc1234",
		EventName:    "push",
		WorkflowYAML: []byte("name: ci"),
		EventJSON:    []byte("{}"),
		Secrets:      map[string]string{"FOO": "bar"},
		Labels:       []string{"ubuntu-latest"},
		CreatedAt:    time.Now().UTC().Truncate(time.Microsecond),
		RunID:        "run-1",
	}
	t.Cleanup(func() { _, _ = a.pool.Exec(t.Context(), `DELETE FROM jobs WHERE id=$1`, j.ID) })

	if err := a.SaveJob(j); err != nil {
		t.Fatalf("SaveJob: %v", err)
	}

	got, err := a.GetJob(j.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.JobName != j.JobName || got.Status != j.Status {
		t.Errorf("job mismatch: got %+v", got)
	}
	if got.Secrets["FOO"] != "bar" {
		t.Errorf("secrets not round-tripped: %v", got.Secrets)
	}

	if err := a.UpdateJobStatus(j.ID, JobStatusRunning); err != nil {
		t.Fatalf("UpdateJobStatus: %v", err)
	}
	got2, _ := a.GetJob(j.ID)
	if got2.Status != JobStatusRunning {
		t.Errorf("status not updated: %s", got2.Status)
	}
	if got2.StartedAt.IsZero() {
		t.Errorf("StartedAt not set on running")
	}
}

func TestAuroraRepoRoundTrip(t *testing.T) {
	a := newTestAurora(t)
	r := &RepoRecord{
		Name:           "test-repo-" + t.Name(),
		DefaultBranch:  "main",
		TriggerAuto:    true,
		WorkflowFilter: []string{"ci.yml"},
		CreatedAt:      time.Now().UTC().Truncate(time.Microsecond),
	}
	t.Cleanup(func() { _, _ = a.pool.Exec(t.Context(), `DELETE FROM repos WHERE name=$1`, r.Name) })

	if err := a.SaveRepo(r); err != nil {
		t.Fatalf("SaveRepo: %v", err)
	}
	got, err := a.GetRepo(r.Name)
	if err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if got.DefaultBranch != "main" || len(got.WorkflowFilter) != 1 {
		t.Errorf("repo mismatch: %+v", got)
	}
}

func TestAuroraLogAppendOrdered(t *testing.T) {
	a := newTestAurora(t)
	jobID := "test-log-job-" + t.Name()
	t.Cleanup(func() { _, _ = a.pool.Exec(t.Context(), `DELETE FROM logs WHERE job_id=$1`, jobID) })

	for i := int64(1); i <= 5; i++ {
		if err := a.AppendLog(&LogEntry{
			JobID:      jobID,
			LineNumber: i,
			Message:    "line",
			Timestamp:  time.Now().UTC(),
		}); err != nil {
			t.Fatalf("AppendLog %d: %v", i, err)
		}
	}
	entries, err := a.GetJobLogs(jobID)
	if err != nil {
		t.Fatalf("GetJobLogs: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("expected 5 entries, got %d", len(entries))
	}
	for i, e := range entries {
		if e.LineNumber != int64(i+1) {
			t.Errorf("entry %d: expected line=%d got %d", i, i+1, e.LineNumber)
		}
	}
}
