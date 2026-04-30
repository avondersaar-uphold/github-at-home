package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/store"
	"github.com/nektos/github-at-home/internal/workflow"
	log "github.com/sirupsen/logrus"
)

// Dispatcher abstracts job dispatch (K8s or channel-based).
type Dispatcher interface {
	Dispatch(job *store.Job) (string, error)
}

// Scheduler orchestrates the pipeline: plan -> persist -> dispatch.
//
// Jobs live in the store from the moment they are planned. Stage 0 jobs are
// saved as queued; later stages are saved as blocked and flipped to queued
// only when the prior stage completes successfully. Dispatch claims queued
// jobs atomically via store.ClaimQueuedJob, so multiple replicas (and the
// periodic Run loop overlapping with event-driven dispatch) cannot pick up
// the same job twice.
//
// The bus is the producer side of the workflow event stream. Errors emitting
// events are logged but never block dispatch; the durable JetStream stream
// retains them for late consumers, but a transient bus failure cannot stop
// CI from running.
type Scheduler struct {
	dispatcher Dispatcher
	store      store.Backend
	bus        bus.Bus
}

func New(dispatcher Dispatcher, st store.Backend, b bus.Bus) *Scheduler {
	return &Scheduler{
		dispatcher: dispatcher,
		store:      st,
		bus:        b,
	}
}

// RepoConfig provides per-repo configuration for job creation.
type RepoConfig struct {
	Secrets           map[string]string
	Vars              map[string]string
	Env               map[string]string
	Platforms         map[string]string
	DefaultBranch     string
	GitRef            string
	GitSHA            string
	CloneURL          string
	TriggerAuto       bool
	ApprovalWorkflows []string
}

// SubmitEvent plans and queues all jobs for an event from a workflow directory.
func (s *Scheduler) SubmitEvent(ctx context.Context, repoPath, eventName string, eventJSON []byte, repoCfg RepoConfig) error {
	result, err := workflow.PlanEventFromDir(repoPath+"/.github/workflows", eventName)
	if err != nil {
		return err
	}

	return s.enqueuePlan(result, repoPath, eventName, eventJSON, repoCfg)
}

// SubmitEventFromBareRepo plans and queues all jobs for an event from a bare repo.
func (s *Scheduler) SubmitEventFromBareRepo(ctx context.Context, bareRepoPath, repoName, eventName string, eventJSON []byte, repoCfg RepoConfig, workflowFilter []string) error {
	result, err := workflow.PlanEventFromBareRepo(bareRepoPath, eventName, workflowFilter)
	if err != nil {
		return err
	}

	return s.enqueuePlan(result, repoName, eventName, eventJSON, repoCfg)
}

// SubmitWorkflow plans and queues a specific workflow trigger.
func (s *Scheduler) SubmitWorkflow(ctx context.Context, repoPath, eventName string, eventJSON []byte, repoCfg RepoConfig) error {
	result, err := workflow.PlanEventFromDir(repoPath+"/.github/workflows", eventName)
	if err != nil {
		return err
	}

	return s.enqueuePlan(result, repoPath, eventName, eventJSON, repoCfg)
}

func (s *Scheduler) enqueuePlan(result *workflow.PlanResult, repoPath, eventName string, eventJSON []byte, cfg RepoConfig) error {
	runID := uuid.New().String()

	// Build approval set
	approvalSet := make(map[string]bool, len(cfg.ApprovalWorkflows))
	for _, w := range cfg.ApprovalWorkflows {
		approvalSet[w] = true
	}

	// Collect raw workflow YAML
	var jobIDs []string

	for stageIdx, stage := range result.Stages {
		for _, planned := range stage.Jobs {
			workflowYAML := result.WorkflowYAML[planned.WorkflowFile]

			// Stage 0 starts queued (eligible immediately). Later stages start
			// blocked and are flipped to queued by UnblockStage when the prior
			// stage finishes — that's the gate replacing the old in-memory
			// per-stage queue.
			initialStatus := store.JobStatusQueued
			if stageIdx > 0 {
				initialStatus = store.JobStatusBlocked
			}

			job := &store.Job{
				ID:            uuid.New().String(),
				WorkflowName:  planned.WorkflowFile,
				WorkflowFile:  planned.WorkflowFile,
				JobName:       planned.JobID,
				TargetJobID:   planned.JobID,
				Status:        initialStatus,
				RepoPath:      repoPath,
				GitRef:        cfg.GitRef,
				GitSHA:        cfg.GitSHA,
				EventName:     eventName,
				WorkflowYAML:  workflowYAML,
				EventJSON:     eventJSON,
				Secrets:       cfg.Secrets,
				Vars:          cfg.Vars,
				Env:           cfg.Env,
				Platforms:     cfg.Platforms,
				Labels:        planned.Labels,
				DefaultBranch: cfg.DefaultBranch,
				CloneURL:      cfg.CloneURL,
				CreatedAt:     time.Now(),
				StageIndex:    stageIdx,
				RunID:         runID,
			}

			// Approval / manual-trigger override the stage gate.
			if approvalSet[planned.WorkflowFile] || !cfg.TriggerAuto {
				job.Status = store.JobStatusPendingApproval
			}

			if s.store != nil {
				if err := s.store.SaveJob(job); err != nil {
					log.WithError(err).Warn("failed to persist job")
				}
			}

			jobIDs = append(jobIDs, job.ID)

			if err := bus.PublishWorkflowEvent(context.Background(), s.bus, bus.WorkflowEvent{
				Kind:         bus.WorkflowKindQueued,
				RunID:        job.RunID,
				JobID:        job.ID,
				WorkflowName: job.WorkflowName,
				JobName:      job.JobName,
				Status:       string(job.Status),
			}); err != nil {
				log.WithError(err).Warn("publish workflow queued event")
			}

			log.WithFields(log.Fields{
				"job_id":   job.ID,
				"job_name": job.JobName,
				"stage":    stageIdx,
				"labels":   planned.Labels,
				"status":   job.Status,
			}).Info("job created")
		}
	}

	// Create run record
	if s.store != nil {
		run := &store.RunRecord{
			ID:        runID,
			RepoName:  repoPath,
			Branch:    cfg.GitRef,
			SHA:       cfg.GitSHA,
			JobIDs:    jobIDs,
			Status:    "pending",
			CreatedAt: time.Now(),
		}
		if err := s.store.SaveRun(run); err != nil {
			log.WithError(err).Warn("failed to persist run")
		}
	}

	// Announce the push on the durable bus stream. Late subscribers (audit,
	// webhooks, metrics) attach without changing this code.
	if err := bus.PublishPushEvent(context.Background(), s.bus, bus.PushEvent{
		RunID:     runID,
		Repo:      repoPath,
		EventName: eventName,
		Ref:       cfg.GitRef,
		SHA:       cfg.GitSHA,
		JobIDs:    jobIDs,
	}); err != nil {
		log.WithError(err).Warn("publish push event")
	}

	// Dispatch any newly queued (stage-0) jobs.
	s.dispatchPending()

	return nil
}

// dispatchPending claims and dispatches every queued job that's ready right
// now. Each iteration claims one job atomically (queued -> assigned). On
// dispatch failure we flip the job back to queued; the next tick of Run() or
// the next OnJobComplete will retry. Stops as soon as nothing is claimable
// or a dispatch fails (typical cause: no available runner).
func (s *Scheduler) dispatchPending() {
	if s.store == nil {
		return
	}
	for {
		job, err := s.store.ClaimQueuedJob()
		if err != nil {
			log.WithError(err).Warn("claim queued job")
			return
		}
		if job == nil {
			return
		}
		if _, err := s.dispatcher.Dispatch(job); err != nil {
			log.WithError(err).WithField("job_id", job.ID).Warn("failed to dispatch job, requeueing")
			if rerr := s.store.UpdateJobStatus(job.ID, store.JobStatusQueued); rerr != nil {
				log.WithError(rerr).WithField("job_id", job.ID).Warn("requeue after dispatch failure")
			}
			return
		}
		s.publishStarted(job)
	}
}

// publishStarted emits an events.workflow.started message. Best-effort.
func (s *Scheduler) publishStarted(job *store.Job) {
	if err := bus.PublishWorkflowEvent(context.Background(), s.bus, bus.WorkflowEvent{
		Kind:         bus.WorkflowKindStarted,
		RunID:        job.RunID,
		JobID:        job.ID,
		WorkflowName: job.WorkflowName,
		JobName:      job.JobName,
		Status:       string(job.Status),
	}); err != nil {
		log.WithError(err).Warn("publish workflow started event")
	}
}

// OnJobComplete should be called when a job finishes to trigger next stages.
func (s *Scheduler) OnJobComplete(jobID string, success bool) {
	if s.store == nil {
		return
	}
	job, err := s.store.GetJob(jobID)
	if err != nil {
		return
	}

	finishedStatus := string(store.JobStatusSuccess)
	if !success {
		finishedStatus = string(store.JobStatusFailure)
	}
	if err := bus.PublishWorkflowEvent(context.Background(), s.bus, bus.WorkflowEvent{
		Kind:         bus.WorkflowKindFinished,
		RunID:        job.RunID,
		JobID:        job.ID,
		WorkflowName: job.WorkflowName,
		JobName:      job.JobName,
		Status:       finishedStatus,
	}); err != nil {
		log.WithError(err).Warn("publish workflow finished event")
	}

	if success {
		// Unblock the next stage of this run, then dispatch anything that's
		// now eligible.
		if job.RunID != "" {
			if err := s.store.UnblockStage(job.RunID, job.StageIndex+1); err != nil {
				log.WithError(err).WithFields(log.Fields{
					"run_id": job.RunID,
					"stage":  job.StageIndex + 1,
				}).Warn("unblock next stage")
			}
		}
		s.dispatchPending()

		// Check if all jobs in the run are complete
		s.checkRunCompletion(job.RunID)
	} else {
		// Mark run as failed
		if job.RunID != "" {
			_ = s.store.UpdateRunStatus(job.RunID, "failure")
		}
	}
}

// checkRunCompletion checks if all jobs in a run have completed.
func (s *Scheduler) checkRunCompletion(runID string) {
	if runID == "" {
		return
	}
	run, err := s.store.GetRun(runID)
	if err != nil {
		return
	}

	allSuccess := true
	allComplete := true
	for _, jobID := range run.JobIDs {
		job, err := s.store.GetJob(jobID)
		if err != nil {
			continue
		}
		if !job.Status.IsTerminal() {
			allComplete = false
			break
		}
		if job.Status != store.JobStatusSuccess {
			allSuccess = false
		}
	}

	if !allComplete {
		return
	}

	if allSuccess {
		_ = s.store.UpdateRunStatus(runID, "success")
		log.WithField("run_id", runID).Info("all jobs in run succeeded")
	} else {
		_ = s.store.UpdateRunStatus(runID, "failure")
	}
}

// ApproveJob transitions a pending_approval job to queued and dispatches it.
func (s *Scheduler) ApproveJob(jobID string) error {
	if s.store == nil {
		return fmt.Errorf("store not configured")
	}

	job, err := s.store.GetJob(jobID)
	if err != nil {
		return err
	}

	if job.Status != store.JobStatusPendingApproval {
		return fmt.Errorf("job %s is not pending approval (status: %s)", jobID, job.Status)
	}

	job.Status = store.JobStatusQueued
	if err := s.store.SaveJob(job); err != nil {
		return err
	}

	s.dispatchPending()

	log.WithField("job_id", jobID).Info("job approved")
	return nil
}

// RejectJob transitions a pending_approval job to cancelled.
func (s *Scheduler) RejectJob(jobID, reason string) error {
	if s.store == nil {
		return fmt.Errorf("store not configured")
	}

	job, err := s.store.GetJob(jobID)
	if err != nil {
		return err
	}

	if job.Status != store.JobStatusPendingApproval {
		return fmt.Errorf("job %s is not pending approval (status: %s)", jobID, job.Status)
	}

	job.Status = store.JobStatusCancelled
	job.ErrorMessage = reason
	job.CompletedAt = time.Now()
	if err := s.store.SaveJob(job); err != nil {
		return err
	}

	log.WithFields(log.Fields{
		"job_id": jobID,
		"reason": reason,
	}).Info("job rejected")
	return nil
}

// Run starts a dispatch loop that periodically tries to dispatch queued jobs.
// In Phase 3 this needs to run on the leader replica only — kicking off
// dispatches from every replica is safe (ClaimQueuedJob is atomic) but wastes
// work. The leader-election gate lives in cmd/github-at-home, not here.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.dispatchPending()
		}
	}
}
