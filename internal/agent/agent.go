package agent

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	pb "github.com/nektos/github-at-home/api/gen"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Agent connects to the github-at-home service and executes jobs.
type Agent struct {
	serverAddr    string
	runnerID      string
	labels        []string
	maxConcurrent int
	workDir       string
	platforms     map[string]string

	conn   *grpc.ClientConn
	client pb.RunnerServiceClient

	activeJobs map[string]context.CancelFunc
}

func New(serverAddr, runnerID string, labels []string, maxConcurrent int, workDir string, platforms map[string]string) *Agent {
	return &Agent{
		serverAddr:    serverAddr,
		runnerID:      runnerID,
		labels:        labels,
		maxConcurrent: maxConcurrent,
		workDir:       workDir,
		platforms:     platforms,
		activeJobs:    make(map[string]context.CancelFunc),
	}
}

// Run connects to the server, registers, and starts the heartbeat loop.
func (a *Agent) Run(ctx context.Context) error {
	var err error
	a.conn, err = grpc.NewClient(a.serverAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("connect to server: %w", err)
	}
	defer a.conn.Close()

	a.client = pb.NewRunnerServiceClient(a.conn)

	// Register
	hostname, _ := os.Hostname()
	resp, err := a.client.Register(ctx, &pb.RegisterRequest{
		RunnerId:      a.runnerID,
		Labels:        a.labels,
		MaxConcurrent: int32(a.maxConcurrent),
		Hostname:      hostname,
		Os:            runtime.GOOS,
		Arch:          runtime.GOARCH,
	})
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	if !resp.Accepted {
		return fmt.Errorf("registration rejected: %s", resp.Message)
	}

	log.WithFields(log.Fields{
		"runner_id": a.runnerID,
		"labels":    a.labels,
	}).Info("registered with service")

	// Start heartbeat loop
	return a.heartbeatLoop(ctx)
}

func (a *Agent) heartbeatLoop(ctx context.Context) error {
	stream, err := a.client.Heartbeat(ctx)
	if err != nil {
		return fmt.Errorf("open heartbeat stream: %w", err)
	}

	// Send initial heartbeat
	if err := stream.Send(&pb.HeartbeatRequest{
		RunnerId:   a.runnerID,
		Status:     a.currentStatus(),
		ActiveJobs: a.activeJobIDs(),
	}); err != nil {
		return fmt.Errorf("send initial heartbeat: %w", err)
	}

	// Goroutine to send periodic heartbeats
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := stream.Send(&pb.HeartbeatRequest{
					RunnerId:   a.runnerID,
					Status:     a.currentStatus(),
					ActiveJobs: a.activeJobIDs(),
				}); err != nil {
					log.WithError(err).Warn("failed to send heartbeat")
					return
				}
			}
		}
	}()

	// Receive job assignments and cancel commands
	for {
		resp, err := stream.Recv()
		if err != nil {
			return fmt.Errorf("heartbeat recv: %w", err)
		}

		switch action := resp.Action.(type) {
		case *pb.HeartbeatResponse_JobAssignment:
			go a.handleJobAssignment(ctx, action.JobAssignment)
		case *pb.HeartbeatResponse_CancelJob:
			a.handleCancelJob(action.CancelJob)
		}
	}
}

func (a *Agent) handleJobAssignment(ctx context.Context, assignment *pb.JobAssignment) {
	log.WithFields(log.Fields{
		"job_id":   assignment.JobId,
		"job_name": assignment.JobName,
	}).Info("received job assignment")

	jobCtx, cancel := context.WithCancel(ctx)
	a.activeJobs[assignment.JobId] = cancel

	defer func() {
		cancel()
		delete(a.activeJobs, assignment.JobId)
	}()

	err := ExecuteJob(jobCtx, assignment, a.workDir, a.client)

	// Report result
	status := pb.JobStatus_JOB_STATUS_SUCCESS
	var errMsg string
	if err != nil {
		status = pb.JobStatus_JOB_STATUS_FAILURE
		errMsg = err.Error()
		log.WithError(err).WithField("job_id", assignment.JobId).Error("job failed")
	} else {
		log.WithField("job_id", assignment.JobId).Info("job completed successfully")
	}

	_, reportErr := a.client.ReportJobResult(ctx, &pb.ReportJobResultRequest{
		RunnerId:     a.runnerID,
		JobId:        assignment.JobId,
		Status:       status,
		ErrorMessage: errMsg,
		CompletedAt:  timestamppb.Now(),
	})
	if reportErr != nil {
		log.WithError(reportErr).Warn("failed to report job result")
	}
}

func (a *Agent) handleCancelJob(cmd *pb.CancelJobCommand) {
	log.WithField("job_id", cmd.JobId).Info("cancelling job")
	if cancel, ok := a.activeJobs[cmd.JobId]; ok {
		cancel()
	}
}

func (a *Agent) currentStatus() pb.RunnerStatus {
	if len(a.activeJobs) >= a.maxConcurrent {
		return pb.RunnerStatus_RUNNER_STATUS_BUSY
	}
	if len(a.activeJobs) > 0 {
		return pb.RunnerStatus_RUNNER_STATUS_BUSY
	}
	return pb.RunnerStatus_RUNNER_STATUS_IDLE
}

func (a *Agent) activeJobIDs() []string {
	ids := make([]string, 0, len(a.activeJobs))
	for id := range a.activeJobs {
		ids = append(ids, id)
	}
	return ids
}
