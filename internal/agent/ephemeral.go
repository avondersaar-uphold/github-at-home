package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	pb "github.com/nektos/github-at-home/api/gen"
	"github.com/nektos/github-at-home/internal/workflow"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// RunEphemeral executes a single job and exits.
// This is the mode used by K8s Job pods.
func RunEphemeral(ctx context.Context, serverAddr, jobID, workDir string) error {
	log.WithFields(log.Fields{
		"server": serverAddr,
		"job_id": jobID,
	}).Info("starting ephemeral agent")

	// Connect to server
	conn, err := grpc.NewClient(serverAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close()

	client := pb.NewRunnerServiceClient(conn)

	// Get job assignment
	assignment, err := client.GetJobAssignment(ctx, &pb.GetJobAssignmentRequest{
		JobId: jobID,
	})
	if err != nil {
		return fmt.Errorf("get job assignment: %w", err)
	}

	log.WithFields(log.Fields{
		"job_id":   assignment.JobId,
		"workflow": assignment.WorkflowName,
		"job_name": assignment.JobName,
	}).Info("received job assignment")

	// Set up log streaming
	reporter := NewLogReporter(client, jobID)
	logHook, err := NewLogHook(ctx, reporter)
	if err != nil {
		log.WithError(err).Warn("failed to set up log streaming")
	} else {
		log.AddHook(logHook)
		defer logHook.Close()
	}

	// Execute the job
	execErr := executeWorkflowJob(ctx, assignment, workDir)

	// Report result
	status := pb.JobStatus_JOB_STATUS_SUCCESS
	var errMsg string
	if execErr != nil {
		status = pb.JobStatus_JOB_STATUS_FAILURE
		errMsg = execErr.Error()
		log.WithError(execErr).Error("job failed")
	} else {
		log.Info("job completed successfully")
	}

	hostname, _ := os.Hostname()
	_, reportErr := client.ReportJobResult(ctx, &pb.ReportJobResultRequest{
		RunnerId:     "ephemeral-" + hostname,
		JobId:        jobID,
		Status:       status,
		ErrorMessage: errMsg,
		CompletedAt:  timestamppb.Now(),
	})
	if reportErr != nil {
		log.WithError(reportErr).Warn("failed to report job result")
	}

	return execErr
}

// executeWorkflowJob runs a job using the workflow executor (replaces act).
func executeWorkflowJob(ctx context.Context, assignment *pb.JobAssignment, workDir string) error {
	// Create workspace
	jobDir := filepath.Join(workDir, assignment.JobId)
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return fmt.Errorf("create job dir: %w", err)
	}
	defer os.RemoveAll(jobDir)

	// Clone the repo
	if assignment.CloneUrl != "" {
		log.WithField("clone_url", assignment.CloneUrl).Info("cloning repository")
		cmd := exec.CommandContext(ctx, "git", "clone", assignment.CloneUrl, jobDir)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git clone: %w", err)
		}
		// Checkout the specific ref/SHA
		if assignment.GitSha != "" {
			cmd = exec.CommandContext(ctx, "git", "-C", jobDir, "checkout", assignment.GitSha)
			cmd.Stderr = os.Stderr
			_ = cmd.Run() // best effort
		}
	} else {
		// Write workflow YAML to temp directory for parsing
		wfDir := filepath.Join(jobDir, ".github", "workflows")
		if err := os.MkdirAll(wfDir, 0o755); err != nil {
			return fmt.Errorf("create workflow dir: %w", err)
		}
		wfName := assignment.WorkflowName
		if wfName == "" {
			wfName = "workflow.yml"
		}
		if err := os.WriteFile(filepath.Join(wfDir, wfName), assignment.WorkflowYaml, 0o644); err != nil {
			return fmt.Errorf("write workflow: %w", err)
		}
	}

	// Parse the workflow
	w, err := workflow.ParseWorkflow(assignment.WorkflowYaml)
	if err != nil {
		return fmt.Errorf("parse workflow: %w", err)
	}

	// Find the target job
	job, ok := w.Jobs[assignment.TargetJobId]
	if !ok {
		return fmt.Errorf("job %q not found in workflow", assignment.TargetJobId)
	}

	// Build expression context
	exprCtx := buildExprContext(assignment)

	// Create executor
	executor := workflow.NewExecutor(ctx, job, jobDir, exprCtx, func(stepID, message string) {
		log.WithField("step", stepID).Info(message)
	})

	// Set workflow-level defaults
	if w.Defaults != nil {
		executor.SetDefaults(w.Defaults)
	}

	return executor.Run()
}

// buildExprContext creates the expression context from a job assignment.
func buildExprContext(assignment *pb.JobAssignment) *workflow.Context {
	return &workflow.Context{
		GitHub: workflow.GitHubContext{
			SHA:       assignment.GitSha,
			Ref:       assignment.GitRef,
			EventName: assignment.EventName,
			Workflow:  assignment.WorkflowName,
			Workspace: "/github/workspace",
			Token:     assignment.Secrets["GITHUB_TOKEN"],
		},
		Env:     mapCopy(assignment.Env),
		Secrets: mapCopy(assignment.Secrets),
		Vars:    mapCopy(assignment.Vars),
		Steps:   make(map[string]workflow.StepResult),
		Runner: workflow.RunnerContext{
			OS:   runtime.GOOS,
			Arch: runtime.GOARCH,
			Name: "github-at-home-agent",
		},
	}
}

func mapCopy(m map[string]string) map[string]string {
	if m == nil {
		return make(map[string]string)
	}
	result := make(map[string]string, len(m))
	for k, v := range m {
		result[k] = v
	}
	return result
}
