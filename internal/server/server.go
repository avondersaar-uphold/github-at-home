package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	pb "github.com/nektos/github-at-home/api/gen"
	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SchedulerInterface defines the methods the server needs from the scheduler.
type SchedulerInterface interface {
	ApproveJob(jobID string) error
	RejectJob(jobID, reason string) error
}

// Server implements both RunnerService and ControlService gRPC interfaces.
//
// Live log fanout to local SSE handlers and to gRPC GetJobLogs(follow=true)
// callers flows through the message bus rather than an in-process map. This
// is what lets a producer on replica A reach a subscriber on replica B
// (Phase 3 depends on it).
type Server struct {
	pb.UnimplementedRunnerServiceServer
	pb.UnimplementedControlServiceServer

	store     store.Backend
	bus       bus.Bus
	scheduler SchedulerInterface
}

func New(st store.Backend, b bus.Bus) *Server {
	return &Server{
		store: st,
		bus:   b,
	}
}

func (s *Server) SetScheduler(sched SchedulerInterface) {
	s.scheduler = sched
}

// --- RunnerService implementation ---

func (s *Server) Register(_ context.Context, req *pb.RegisterRequest) (*pb.RegisterResponse, error) {
	now := time.Now()
	info := &store.RunnerInfo{
		ID:            req.RunnerId,
		Labels:        req.Labels,
		MaxConcurrent: int(req.MaxConcurrent),
		Hostname:      req.Hostname,
		OS:            req.Os,
		Arch:          req.Arch,
		RegisteredAt:  now,
		LastHeartbeat: now,
		Online:        true,
	}

	if s.store != nil {
		_ = s.store.SaveRunner(info)
	}

	log.WithFields(log.Fields{
		"runner_id": req.RunnerId,
		"labels":    req.Labels,
		"hostname":  req.Hostname,
	}).Info("runner registered")

	return &pb.RegisterResponse{
		Accepted: true,
		Message:  "registered",
	}, nil
}

func (s *Server) Heartbeat(stream pb.RunnerService_HeartbeatServer) error {
	// First message identifies the runner
	msg, err := stream.Recv()
	if err != nil {
		return err
	}
	runnerID := msg.RunnerId

	log.WithField("runner_id", runnerID).Info("heartbeat stream opened")
	defer log.WithField("runner_id", runnerID).Info("heartbeat stream closed")

	// Keep reading heartbeats (no job dispatch over heartbeat in K8s mode).
	// Each beat advances the runner's last_heartbeat in the store; staleness
	// detection at read time uses now()-last_heartbeat against a TTL, which
	// is the correct shape for a multi-replica world where any pod can host
	// the heartbeat stream.
	for {
		msg, err = stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		log.WithField("runner_id", msg.RunnerId).Debug("heartbeat received")
		if s.store != nil {
			if err := s.store.TouchRunnerHeartbeat(msg.RunnerId); err != nil {
				log.WithError(err).WithField("runner_id", msg.RunnerId).Warn("touch heartbeat")
			}
		}
	}
}

func (s *Server) ReportJobResult(_ context.Context, req *pb.ReportJobResultRequest) (*pb.ReportJobResultResponse, error) {
	log.WithFields(log.Fields{
		"job_id":    req.JobId,
		"runner_id": req.RunnerId,
		"status":    req.Status.String(),
	}).Info("job result reported")

	if s.store != nil {
		status := pbStatusToStore(req.Status)
		if err := s.store.UpdateJobStatus(req.JobId, status); err != nil {
			log.WithError(err).Warn("failed to update job status in store")
		}
	}

	return &pb.ReportJobResultResponse{Acknowledged: true}, nil
}

func (s *Server) StreamLogs(stream pb.RunnerService_StreamLogsServer) error {
	ctx := stream.Context()
	var count int64
	for {
		entry, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&pb.StreamLogsResponse{LinesReceived: count})
		}
		if err != nil {
			return err
		}
		count++

		storeEntry := &store.LogEntry{
			JobID:      entry.JobId,
			StepID:     entry.StepId,
			LineNumber: entry.LineNumber,
			Timestamp:  entry.Timestamp.AsTime(),
			Message:    entry.Message,
			Level:      entry.Level.String(),
		}

		if s.store != nil {
			_ = s.store.AppendLog(storeEntry)
		}

		// Fan out via the bus. Replicas on other pods subscribed to
		// logs.<job_id> will receive this entry.
		if s.bus != nil {
			if data, err := json.Marshal(storeEntry); err == nil {
				if err := s.bus.Publish(ctx, bus.LogSubject(entry.JobId), data); err != nil {
					log.WithError(err).WithField("job_id", entry.JobId).Warn("publish log to bus")
				}
			}
		}
	}
}

func (s *Server) GetWorkspace(_ *pb.GetWorkspaceRequest, _ pb.RunnerService_GetWorkspaceServer) error {
	// TODO: implement workspace archive streaming
	return nil
}

// --- ControlService implementation ---

func (s *Server) ListRunners(_ context.Context, _ *pb.ListRunnersRequest) (*pb.ListRunnersResponse, error) {
	if s.store == nil {
		return &pb.ListRunnersResponse{}, nil
	}
	runners, err := s.store.ListRunners()
	if err != nil {
		return nil, err
	}
	resp := &pb.ListRunnersResponse{}
	for _, r := range runners {
		status := pb.RunnerStatus_RUNNER_STATUS_IDLE
		if len(r.ActiveJobs) > 0 {
			status = pb.RunnerStatus_RUNNER_STATUS_BUSY
		}
		resp.Runners = append(resp.Runners, &pb.RunnerInfo{
			RunnerId:      r.ID,
			Labels:        r.Labels,
			Status:        status,
			MaxConcurrent: int32(r.MaxConcurrent),
			ActiveJobs:    int32(len(r.ActiveJobs)),
			Hostname:      r.Hostname,
			Os:            r.OS,
			Arch:          r.Arch,
			LastHeartbeat: timestamppb.New(r.LastHeartbeat),
			RegisteredAt:  timestamppb.New(r.RegisteredAt),
		})
	}
	return resp, nil
}

func (s *Server) ListJobs(_ context.Context, req *pb.ListJobsRequest) (*pb.ListJobsResponse, error) {
	if s.store == nil {
		return &pb.ListJobsResponse{}, nil
	}
	jobs, err := s.store.ListJobs(func(j *store.Job) bool {
		if req.StatusFilter != pb.JobStatus_JOB_STATUS_QUEUED && req.StatusFilter != 0 {
			if pbStatusToStore(req.StatusFilter) != j.Status {
				return false
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}

	resp := &pb.ListJobsResponse{}
	limit := int(req.Limit)
	if limit <= 0 {
		limit = 100
	}
	for i, j := range jobs {
		if i >= limit {
			break
		}
		resp.Jobs = append(resp.Jobs, &pb.JobInfo{
			JobId:        j.ID,
			WorkflowName: j.WorkflowName,
			JobName:      j.JobName,
			Status:       storeStatusToPb(j.Status),
			RunnerId:     j.RunnerID,
			RepoPath:     j.RepoPath,
			GitRef:       j.GitRef,
			GitSha:       j.GitSHA,
			EventName:    j.EventName,
			CreatedAt:    timestamppb.New(j.CreatedAt),
			StartedAt:    timestamppb.New(j.StartedAt),
			CompletedAt:  timestamppb.New(j.CompletedAt),
			ErrorMessage: j.ErrorMessage,
		})
	}
	return resp, nil
}

func (s *Server) GetJobLogs(req *pb.GetJobLogsRequest, stream pb.ControlService_GetJobLogsServer) error {
	if s.store == nil {
		return nil
	}

	// Send existing logs
	entries, err := s.store.GetJobLogs(req.JobId)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := stream.Send(&pb.LogEntry{
			JobId:      e.JobID,
			StepId:     e.StepID,
			LineNumber: e.LineNumber,
			Timestamp:  timestamppb.New(e.Timestamp),
			Message:    e.Message,
		}); err != nil {
			return err
		}
	}

	if !req.Follow {
		return nil
	}

	// Subscribe for live logs via the bus. The bus delivers the same JSON
	// payload that StreamLogs published; we decode and convert back to proto
	// on the way out.
	if s.bus == nil {
		<-stream.Context().Done()
		return stream.Context().Err()
	}

	sub, err := s.bus.Subscribe(bus.LogSubject(req.JobId))
	if err != nil {
		return fmt.Errorf("subscribe logs: %w", err)
	}
	defer sub.Unsubscribe()

	for {
		select {
		case msg, ok := <-sub.C():
			if !ok {
				return nil
			}
			var e store.LogEntry
			if err := json.Unmarshal(msg.Data, &e); err != nil {
				log.WithError(err).Warn("decode log entry from bus")
				continue
			}
			if err := stream.Send(&pb.LogEntry{
				JobId:      e.JobID,
				StepId:     e.StepID,
				LineNumber: e.LineNumber,
				Timestamp:  timestamppb.New(e.Timestamp),
				Message:    e.Message,
			}); err != nil {
				return err
			}
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

func (s *Server) CancelJob(_ context.Context, req *pb.CancelJobRequest) (*pb.CancelJobResponse, error) {
	log.WithField("job_id", req.JobId).Info("cancel job requested")
	if s.store != nil {
		if err := s.store.UpdateJobStatus(req.JobId, store.JobStatusCancelled); err != nil {
			return &pb.CancelJobResponse{Cancelled: false, Message: err.Error()}, nil
		}
	}
	// TODO: send cancel command to runner via heartbeat stream
	return &pb.CancelJobResponse{Cancelled: true}, nil
}

func (s *Server) TriggerWorkflow(_ context.Context, req *pb.TriggerWorkflowRequest) (*pb.TriggerWorkflowResponse, error) {
	log.WithFields(log.Fields{
		"repo":     req.RepoPath,
		"workflow": req.WorkflowFile,
		"event":    req.EventName,
	}).Info("manual workflow trigger")

	// This will be wired to the scheduler
	return &pb.TriggerWorkflowResponse{
		Message: "trigger received, will be processed by scheduler",
	}, nil
}

func (s *Server) GetJobAssignment(_ context.Context, req *pb.GetJobAssignmentRequest) (*pb.JobAssignment, error) {
	if s.store == nil {
		return nil, fmt.Errorf("store not configured")
	}
	job, err := s.store.GetJob(req.JobId)
	if err != nil {
		return nil, err
	}
	return jobToAssignment(job), nil
}

func (s *Server) ApproveJob(_ context.Context, req *pb.ApproveJobRequest) (*pb.ApproveJobResponse, error) {
	if s.scheduler == nil {
		return nil, fmt.Errorf("scheduler not configured")
	}
	if err := s.scheduler.ApproveJob(req.JobId); err != nil {
		return &pb.ApproveJobResponse{Approved: false, Message: err.Error()}, nil
	}
	return &pb.ApproveJobResponse{Approved: true, Message: "job approved"}, nil
}

func (s *Server) RejectJob(_ context.Context, req *pb.RejectJobRequest) (*pb.RejectJobResponse, error) {
	if s.scheduler == nil {
		return nil, fmt.Errorf("scheduler not configured")
	}
	if err := s.scheduler.RejectJob(req.JobId, req.Reason); err != nil {
		return &pb.RejectJobResponse{Rejected: false, Message: err.Error()}, nil
	}
	return &pb.RejectJobResponse{Rejected: true, Message: "job rejected"}, nil
}

func (s *Server) CreateRepo(_ context.Context, req *pb.CreateRepoRequest) (*pb.CreateRepoResponse, error) {
	if s.store == nil {
		return nil, fmt.Errorf("store not configured")
	}
	repo := &store.RepoRecord{
		Name:          req.Name,
		DefaultBranch: req.DefaultBranch,
		TriggerAuto:   true,
		CreatedAt:     time.Now(),
	}
	if repo.DefaultBranch == "" {
		repo.DefaultBranch = "main"
	}
	if err := s.store.SaveRepo(repo); err != nil {
		return nil, err
	}
	return &pb.CreateRepoResponse{
		Name:    repo.Name,
		Message: "repo created",
	}, nil
}

func (s *Server) ListRepos(_ context.Context, _ *pb.ListReposRequest) (*pb.ListReposResponse, error) {
	if s.store == nil {
		return &pb.ListReposResponse{}, nil
	}
	repos, err := s.store.ListRepos()
	if err != nil {
		return nil, err
	}
	resp := &pb.ListReposResponse{}
	for _, r := range repos {
		triggerMode := "auto"
		if !r.TriggerAuto {
			triggerMode = "manual"
		}
		resp.Repos = append(resp.Repos, &pb.RepoInfo{
			Name:          r.Name,
			DefaultBranch: r.DefaultBranch,
			TriggerMode:   triggerMode,
			CreatedAt:     timestamppb.New(r.CreatedAt),
		})
	}
	return resp, nil
}

// --- helpers ---

func jobToAssignment(job *store.Job) *pb.JobAssignment {
	platforms := make(map[string]string)
	for k, v := range job.Platforms {
		platforms[k] = v
	}
	secrets := make(map[string]string)
	for k, v := range job.Secrets {
		secrets[k] = v
	}
	vars := make(map[string]string)
	for k, v := range job.Vars {
		vars[k] = v
	}
	env := make(map[string]string)
	for k, v := range job.Env {
		env[k] = v
	}

	return &pb.JobAssignment{
		JobId:         job.ID,
		WorkflowName:  job.WorkflowName,
		JobName:       job.JobName,
		WorkflowYaml:  job.WorkflowYAML,
		EventJson:     job.EventJSON,
		EventName:     job.EventName,
		TargetJobId:   job.TargetJobID,
		Secrets:       secrets,
		Vars:          vars,
		Env:           env,
		Platforms:     platforms,
		RepoPath:      job.RepoPath,
		GitRef:        job.GitRef,
		GitSha:        job.GitSHA,
		DefaultBranch: job.DefaultBranch,
	}
}

func pbStatusToStore(s pb.JobStatus) store.JobStatus {
	switch s {
	case pb.JobStatus_JOB_STATUS_QUEUED:
		return store.JobStatusQueued
	case pb.JobStatus_JOB_STATUS_ASSIGNED:
		return store.JobStatusAssigned
	case pb.JobStatus_JOB_STATUS_RUNNING:
		return store.JobStatusRunning
	case pb.JobStatus_JOB_STATUS_SUCCESS:
		return store.JobStatusSuccess
	case pb.JobStatus_JOB_STATUS_FAILURE:
		return store.JobStatusFailure
	case pb.JobStatus_JOB_STATUS_CANCELLED:
		return store.JobStatusCancelled
	case pb.JobStatus_JOB_STATUS_ERROR:
		return store.JobStatusError
	case pb.JobStatus_JOB_STATUS_PENDING_APPROVAL:
		return store.JobStatusPendingApproval
	default:
		return store.JobStatusQueued
	}
}

func storeStatusToPb(s store.JobStatus) pb.JobStatus {
	switch s {
	case store.JobStatusQueued:
		return pb.JobStatus_JOB_STATUS_QUEUED
	case store.JobStatusAssigned:
		return pb.JobStatus_JOB_STATUS_ASSIGNED
	case store.JobStatusRunning:
		return pb.JobStatus_JOB_STATUS_RUNNING
	case store.JobStatusSuccess:
		return pb.JobStatus_JOB_STATUS_SUCCESS
	case store.JobStatusFailure:
		return pb.JobStatus_JOB_STATUS_FAILURE
	case store.JobStatusCancelled:
		return pb.JobStatus_JOB_STATUS_CANCELLED
	case store.JobStatusError:
		return pb.JobStatus_JOB_STATUS_ERROR
	case store.JobStatusPendingApproval:
		return pb.JobStatus_JOB_STATUS_PENDING_APPROVAL
	default:
		return pb.JobStatus_JOB_STATUS_QUEUED
	}
}

// unused but reserved for future
var _ = time.Now
