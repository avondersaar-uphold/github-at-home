package agent

import (
	"context"

	pb "github.com/nektos/github-at-home/api/gen"
)

// ExecuteJob runs a job assignment using the workflow executor.
// This replaces the previous act-based execution.
func ExecuteJob(ctx context.Context, assignment *pb.JobAssignment, workDir string, client pb.RunnerServiceClient) error {
	return executeWorkflowJob(ctx, assignment, workDir)
}
