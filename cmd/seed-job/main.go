//go:build localdev

// seed-job inserts a test job into the bbolt database so you can test the
// agent and web UI locally without needing a real git push. Tier 0 only;
// production builds (without -tags localdev) omit this binary.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nektos/github-at-home/internal/store"
)

func main() {
	dbPath := flag.String("db", "github-at-home.db", "path to bbolt database file")
	repoName := flag.String("repo", "test-repo", "repository name")
	workflowName := flag.String("workflow", "ci", "workflow name")
	jobName := flag.String("job", "build", "job name within workflow")
	flag.Parse()

	st, err := store.New(*dbPath)
	if err != nil {
		fmt.Printf("failed to open store at %s: %v\n", *dbPath, err)
		return
	}
	defer st.Close()

	jobID := uuid.New().String()

	// Minimal workflow YAML the agent can execute
	workflowYAML := fmt.Sprintf(`name: %s
on: push
jobs:
  %s:
    runs-on: ubuntu-latest
    steps:
      - name: Hello
        run: echo "Hello from seed job %s"
      - name: Date
        run: date
      - name: Env
        run: env | sort
`, *workflowName, *jobName, jobID)

	// Minimal push event JSON
	event := map[string]any{
		"ref": "refs/heads/main",
		"repository": map[string]any{
			"full_name":      *repoName,
			"default_branch": "main",
		},
	}
	eventJSON, _ := json.Marshal(event)

	job := &store.Job{
		ID:            jobID,
		WorkflowName:  *workflowName,
		WorkflowFile:  *workflowName + ".yml",
		JobName:       *jobName,
		TargetJobID:   *jobName,
		Status:        store.JobStatusQueued,
		RepoPath:      "/data/repos/" + *repoName + ".git",
		GitRef:        "refs/heads/main",
		GitSHA:        "abc1234567890000000000000000000000000000",
		EventName:     "push",
		WorkflowYAML:  []byte(workflowYAML),
		EventJSON:     eventJSON,
		DefaultBranch: "main",
		CloneURL:      "http://localhost:3000/" + *repoName + ".git",
		Labels:        []string{"ubuntu-latest"},
		CreatedAt:     time.Now(),
	}

	if err := st.SaveJob(job); err != nil {
		fmt.Printf("failed to save job: %v\n", err)
		return
	}

	fmt.Printf("Job created:\n")
	fmt.Printf("  ID:       %s\n", job.ID)
	fmt.Printf("  Workflow: %s\n", job.WorkflowName)
	fmt.Printf("  Job:      %s\n", job.JobName)
	fmt.Printf("  Status:   %s\n", job.Status)
	fmt.Printf("  DB:       %s\n", *dbPath)
	fmt.Printf("\nRun the agent with:\n")
	fmt.Printf("  bin/github-at-home-agent --server-addr=localhost:50051 --job-id=%s\n", jobID)
}
