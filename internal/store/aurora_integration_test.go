package store

import (
	"context"
	"os"
	"strconv"
	"sync"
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

// queueTestJob is a minimal Job suitable for queue/claim tests. CreatedAt is
// truncated to microseconds (Postgres TIMESTAMPTZ resolution) so equality
// comparisons aren't broken by sub-microsecond timestamps the test sets.
func queueTestJob(id, runID string, stage int, status JobStatus, createdAt time.Time) *Job {
	return &Job{
		ID:            id,
		WorkflowName:  "ci",
		WorkflowFile:  "ci.yml",
		JobName:       "build",
		TargetJobID:   "build",
		Status:        status,
		RepoPath:      "/data/repos/test.git",
		GitRef:        "refs/heads/main",
		GitSHA:        "abc1234",
		EventName:     "push",
		WorkflowYAML:  []byte("name: ci"),
		EventJSON:     []byte("{}"),
		DefaultBranch: "main",
		CreatedAt:     createdAt.UTC().Truncate(time.Microsecond),
		StageIndex:    stage,
		RunID:         runID,
	}
}

func deleteRunJobs(t *testing.T, a *AuroraBackend, runIDs ...string) {
	t.Helper()
	// t.Context() is canceled by the time t.Cleanup runs, so we use a fresh
	// context with a small timeout. Without this the DELETEs silently fail
	// and rows accumulate across test runs, eventually causing the
	// concurrent claim test to see stale jobs.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, id := range runIDs {
		if _, err := a.pool.Exec(ctx, `DELETE FROM jobs WHERE run_id=$1`, id); err != nil {
			t.Logf("cleanup delete run %s: %v", id, err)
		}
	}
}

func TestAuroraClaimQueuedJob_oldestFirstAndSkipsBlocked(t *testing.T) {
	a := newTestAurora(t)
	runID := "claim-order-" + t.Name()
	t.Cleanup(func() { deleteRunJobs(t, a, runID) })

	// Three queued jobs with distinct CreatedAt + one blocked job that must
	// never be returned. Insert out of CreatedAt order to prove the claim
	// query orders, not the insert sequence.
	now := time.Now().UTC()
	jobs := []*Job{
		queueTestJob("claim-2-"+t.Name(), runID, 0, JobStatusQueued, now.Add(-1*time.Minute)),
		queueTestJob("claim-blocked-"+t.Name(), runID, 1, JobStatusBlocked, now.Add(-3*time.Minute)),
		queueTestJob("claim-1-"+t.Name(), runID, 0, JobStatusQueued, now.Add(-2*time.Minute)),
		queueTestJob("claim-3-"+t.Name(), runID, 0, JobStatusQueued, now),
	}
	for _, j := range jobs {
		if err := a.SaveJob(j); err != nil {
			t.Fatalf("SaveJob %s: %v", j.ID, err)
		}
	}

	wantOrder := []string{
		"claim-1-" + t.Name(),
		"claim-2-" + t.Name(),
		"claim-3-" + t.Name(),
	}
	for i, want := range wantOrder {
		got, err := a.ClaimQueuedJob()
		if err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		if got == nil {
			t.Fatalf("claim %d: got nil, want %s", i, want)
		}
		if got.ID != want {
			t.Errorf("claim %d: got %s, want %s", i, got.ID, want)
		}
		if got.Status != JobStatusAssigned {
			t.Errorf("claim %d (%s): status=%s, want assigned", i, got.ID, got.Status)
		}
	}

	// Nothing left to claim — blocked row must not be returned.
	got, err := a.ClaimQueuedJob()
	if err != nil {
		t.Fatalf("final claim: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil after exhausting queue, got %s (status=%s)", got.ID, got.Status)
	}
}

// TestAuroraClaimQueuedJob_concurrent is the load-bearing test for P3
// multi-replica safety: SKIP LOCKED must prevent two concurrent claimers from
// returning the same job, and every queued row must be claimed exactly once.
func TestAuroraClaimQueuedJob_concurrent(t *testing.T) {
	a := newTestAurora(t)
	runID := "claim-concurrent-" + t.Name()
	t.Cleanup(func() { deleteRunJobs(t, a, runID) })

	const total = 50
	const claimers = 8
	now := time.Now().UTC()
	for i := range total {
		j := queueTestJob(
			"concurrent-"+t.Name()+"-"+strconv.Itoa(i),
			runID, 0, JobStatusQueued,
			now.Add(time.Duration(i)*time.Microsecond),
		)
		if err := a.SaveJob(j); err != nil {
			t.Fatalf("SaveJob %d: %v", i, err)
		}
	}

	var (
		mu      sync.Mutex
		claimed = make(map[string]int)
	)
	var wg sync.WaitGroup
	wg.Add(claimers)
	for range claimers {
		go func() {
			defer wg.Done()
			for {
				got, err := a.ClaimQueuedJob()
				if err != nil {
					t.Errorf("claim error: %v", err)
					return
				}
				if got == nil {
					return
				}
				mu.Lock()
				claimed[got.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(claimed) != total {
		t.Errorf("expected %d distinct jobs claimed, got %d", total, len(claimed))
	}
	for id, count := range claimed {
		if count != 1 {
			t.Errorf("job %s claimed %d times, expected exactly 1", id, count)
		}
	}
}

func TestAuroraUnblockStage_scopedToRunAndStage(t *testing.T) {
	a := newTestAurora(t)
	runA := "unblock-A-" + t.Name()
	runB := "unblock-B-" + t.Name()
	t.Cleanup(func() { deleteRunJobs(t, a, runA, runB) })

	now := time.Now().UTC()
	jobs := []*Job{
		queueTestJob("ub-A-s0-"+t.Name(), runA, 0, JobStatusSuccess, now),
		queueTestJob("ub-A-s1-"+t.Name(), runA, 1, JobStatusBlocked, now),
		queueTestJob("ub-A-s2-"+t.Name(), runA, 2, JobStatusBlocked, now),
		queueTestJob("ub-B-s1-"+t.Name(), runB, 1, JobStatusBlocked, now),
	}
	for _, j := range jobs {
		if err := a.SaveJob(j); err != nil {
			t.Fatalf("SaveJob %s: %v", j.ID, err)
		}
	}

	if err := a.UnblockStage(runA, 1); err != nil {
		t.Fatalf("UnblockStage: %v", err)
	}

	wantStatus := map[string]JobStatus{
		"ub-A-s0-" + t.Name(): JobStatusSuccess, // untouched
		"ub-A-s1-" + t.Name(): JobStatusQueued,  // flipped
		"ub-A-s2-" + t.Name(): JobStatusBlocked, // wrong stage, untouched
		"ub-B-s1-" + t.Name(): JobStatusBlocked, // wrong run, untouched
	}
	for id, want := range wantStatus {
		got, err := a.GetJob(id)
		if err != nil {
			t.Fatalf("GetJob %s: %v", id, err)
		}
		if got.Status != want {
			t.Errorf("%s: status=%s, want %s", id, got.Status, want)
		}
	}

	// Idempotent: calling again on a stage with nothing blocked left is a
	// no-op, no error.
	if err := a.UnblockStage(runA, 1); err != nil {
		t.Fatalf("UnblockStage (idempotent): %v", err)
	}
}

func deleteRunner(t *testing.T, a *AuroraBackend, runnerID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.pool.Exec(ctx, `DELETE FROM runners WHERE id=$1`, runnerID); err != nil {
		t.Logf("cleanup delete runner %s: %v", runnerID, err)
	}
}

func TestAuroraTouchRunnerHeartbeat_advancesAndUpdatesOnline(t *testing.T) {
	a := newTestAurora(t)
	runnerID := "rnr-" + t.Name()
	t.Cleanup(func() { deleteRunner(t, a, runnerID) })

	// Seed an offline runner with a stale heartbeat. Truncate to microseconds
	// so the comparison below isn't fooled by Postgres's TIMESTAMPTZ
	// resolution.
	stale := time.Now().UTC().Add(-1 * time.Hour).Truncate(time.Microsecond)
	r := &RunnerInfo{
		ID:            runnerID,
		Labels:        []string{"linux"},
		MaxConcurrent: 1,
		Hostname:      "test-host",
		OS:            "linux",
		Arch:          "amd64",
		RegisteredAt:  stale,
		LastHeartbeat: stale,
		Online:        false,
	}
	if err := a.SaveRunner(r); err != nil {
		t.Fatalf("SaveRunner: %v", err)
	}

	// Touching should advance the heartbeat past the stale value and flip
	// online to true.
	before := time.Now().UTC()
	if err := a.TouchRunnerHeartbeat(runnerID); err != nil {
		t.Fatalf("TouchRunnerHeartbeat: %v", err)
	}

	got, err := a.GetRunner(runnerID)
	if err != nil {
		t.Fatalf("GetRunner: %v", err)
	}
	if !got.Online {
		t.Errorf("expected Online=true after touch")
	}
	if !got.LastHeartbeat.After(stale) {
		t.Errorf("expected LastHeartbeat advanced past stale; got %v, stale %v", got.LastHeartbeat, stale)
	}
	// Allow a tiny clock skew between the test process and Postgres, but
	// the touch must land within a reasonable window of "now".
	if got.LastHeartbeat.Before(before.Add(-1 * time.Second)) {
		t.Errorf("LastHeartbeat too old: %v vs before=%v", got.LastHeartbeat, before)
	}
}

func TestAuroraTouchRunnerHeartbeat_unknownRunner(t *testing.T) {
	a := newTestAurora(t)
	err := a.TouchRunnerHeartbeat("does-not-exist-" + t.Name())
	if err == nil {
		t.Errorf("expected not-found error for unknown runner; got nil")
	}
}

func deletePushEvents(t *testing.T, a *AuroraBackend, repoName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.pool.Exec(ctx, `DELETE FROM push_events WHERE repo_name=$1`, repoName); err != nil {
		t.Logf("cleanup delete push_events for %s: %v", repoName, err)
	}
}

func TestAuroraRecordPushEvent_freshThenDuplicate(t *testing.T) {
	a := newTestAurora(t)
	repoName := "push-evt-" + t.Name()
	t.Cleanup(func() { deletePushEvents(t, a, repoName) })

	// First insert is fresh.
	fresh, err := a.RecordPushEvent(repoName, "refs/heads/main", "deadbeef")
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if !fresh {
		t.Errorf("first insert: expected fresh=true")
	}

	// Same tuple is a duplicate.
	fresh, err = a.RecordPushEvent(repoName, "refs/heads/main", "deadbeef")
	if err != nil {
		t.Fatalf("duplicate insert: %v", err)
	}
	if fresh {
		t.Errorf("duplicate insert: expected fresh=false")
	}

	// Different SHA on the same ref is a different push.
	fresh, err = a.RecordPushEvent(repoName, "refs/heads/main", "cafef00d")
	if err != nil {
		t.Fatalf("different sha: %v", err)
	}
	if !fresh {
		t.Errorf("different sha: expected fresh=true")
	}

	// Different ref is a different push.
	fresh, err = a.RecordPushEvent(repoName, "refs/heads/feature", "deadbeef")
	if err != nil {
		t.Fatalf("different ref: %v", err)
	}
	if !fresh {
		t.Errorf("different ref: expected fresh=true")
	}
}

// TestAuroraRecordPushEvent_concurrent confirms exactly one of N concurrent
// callers wins the insert race. This is the multi-replica safety property:
// even if two pods receive the same event simultaneously, only one dispatches.
func TestAuroraRecordPushEvent_concurrent(t *testing.T) {
	a := newTestAurora(t)
	repoName := "push-evt-concurrent-" + t.Name()
	t.Cleanup(func() { deletePushEvents(t, a, repoName) })

	const callers = 16
	var (
		wg         sync.WaitGroup
		freshCount int
		mu         sync.Mutex
	)
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			fresh, err := a.RecordPushEvent(repoName, "refs/heads/main", "raceshazzam")
			if err != nil {
				t.Errorf("RecordPushEvent: %v", err)
				return
			}
			if fresh {
				mu.Lock()
				freshCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if freshCount != 1 {
		t.Errorf("expected exactly 1 caller to see fresh=true, got %d", freshCount)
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
