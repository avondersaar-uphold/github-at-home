package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	pb "github.com/nektos/github-at-home/api/gen"
	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/config"
	"github.com/nektos/github-at-home/internal/gitserver"
	"github.com/nektos/github-at-home/internal/hooks"
	"github.com/nektos/github-at-home/internal/k8s"
	"github.com/nektos/github-at-home/internal/leader"
	"github.com/nektos/github-at-home/internal/scheduler"
	"github.com/nektos/github-at-home/internal/server"
	"github.com/nektos/github-at-home/internal/store"
	"github.com/nektos/github-at-home/internal/web"
	"github.com/nektos/github-at-home/internal/workflow"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
)

func main() {
	configPath := flag.String("config", "github-at-home.yml", "path to config file")
	verbose := flag.Bool("verbose", false, "enable debug logging")
	seed := flag.Bool("seed", false, "insert test jobs on startup for UI development")
	flag.Parse()

	if *verbose {
		log.SetLevel(log.DebugLevel)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.WithError(err).Fatal("failed to load config")
	}

	// Ensure repos directory exists
	if err := os.MkdirAll(cfg.Server.ReposDir, 0o755); err != nil {
		log.WithError(err).Fatal("failed to create repos directory")
	}

	// Open store. DSN selects Aurora; otherwise the binary must be built with
	// -tags localdev to fall back to bbolt at LocalDevPath. Production builds
	// without a DSN fail fast.
	st, err := store.Open(store.Config{
		DSN:          cfg.Storage.DSN,
		LocalDevPath: cfg.Storage.LocalDevPath,
	})
	if err != nil {
		log.WithError(err).Fatal("failed to open store")
	}
	defer st.Close()

	// Open bus. URL selects NATS; LocalDev=true falls back to in-memory.
	// Production deploys without a URL fail fast — the same posture as the
	// store, since cross-replica log fanout depends on the bus.
	msgBus, err := bus.Open(bus.Config{
		URL:      cfg.Bus.URL,
		LocalDev: cfg.Bus.LocalDev,
	})
	if err != nil {
		log.WithError(err).Fatal("failed to open bus")
	}
	defer msgBus.Close()

	// Seed test data if requested (via --seed flag or GAH_SEED=1 env var)
	if *seed || os.Getenv("GAH_SEED") == "1" {
		seedTestData(st)
	}

	// Create K8s client (optional — if not in K8s, uses local dispatcher)
	var dispatcher scheduler.Dispatcher
	var k8sClient *k8s.Client

	srv := server.New(st, msgBus)

	k8sClient, err = k8s.NewClient(k8s.K8sConfig{
		Namespace:          cfg.K8s.Namespace,
		AgentImage:         cfg.K8s.AgentImage,
		ServiceAddr:        cfg.K8s.ServiceAddr,
		TTLAfterFinished:   cfg.K8s.TTLAfterFinished,
		ResourceRequestCPU: cfg.K8s.ResourceRequestCPU,
		ResourceRequestMem: cfg.K8s.ResourceRequestMem,
	})
	if err != nil {
		log.WithError(err).Warn("K8s client not available, using log-only dispatcher")
		dispatcher = &logDispatcher{}
	} else {
		dispatcher = k8s.NewDispatcher(k8sClient, st)
	}

	startGRPCServer(cfg, st, srv)

	// Create scheduler
	sched := scheduler.New(dispatcher, st, msgBus)
	srv.SetScheduler(sched)

	// Create log broker for web UI SSE. Backed by the bus so a producer on
	// any replica reaches a subscriber on any other.
	logBroker := web.NewLogBroker(msgBus)

	// Create git HTTP server
	gitSrv := gitserver.NewServer(cfg.Server.ReposDir, st, func(repoName string, pushes []gitserver.PushInfo) {
		handlePushes(sched, st, cfg, repoName, pushes)
	})

	// Create git SSH server
	sshSrv := gitserver.NewSSHServer(cfg.Server.ReposDir, st, func(repoName string, pushes []gitserver.PushInfo) {
		handlePushes(sched, st, cfg, repoName, pushes)
	})

	// Create web UI server
	webSrv := web.NewServer(st, sched, logBroker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Pick a leader-election impl. Without K8s we run as a single-replica
	// always-leader; with K8s we contend for a Lease. The gRPC, web, git
	// HTTP/SSH, and SSE log fanout below all run on every replica — only
	// the dispatch loop and the K8s Job watcher must be singleton.
	elector, err := buildElector(k8sClient, cfg)
	if err != nil {
		log.WithError(err).Fatal("build elector")
	}

	go func() {
		if err := elector.Run(ctx, func(leadCtx context.Context) {
			log.Info("running leader-only goroutines")
			defer log.Info("leader-only goroutines stopped")

			// Scheduler dispatch loop. Safe to also run on non-leaders
			// (ClaimQueuedJob is atomic) but pointless — gating it saves
			// duplicate Postgres traffic.
			go sched.Run(leadCtx)

			// K8s job completion watcher. Must be singleton: each
			// Succeeded/Failed event flows into sched.OnJobComplete and
			// runPostSuccessHooksIfReady, both of which would otherwise
			// fire once per replica.
			if k8sClient != nil {
				k8sClient.WatchJobs(leadCtx, func(jobID string, succeeded bool) {
					sched.OnJobComplete(jobID, succeeded)
					if succeeded {
						runPostSuccessHooksIfReady(leadCtx, st, sched, cfg, jobID)
					}
				})
			} else {
				<-leadCtx.Done()
			}
		}); err != nil && ctx.Err() == nil {
			log.WithError(err).Error("elector exited with error")
		}
	}()

	// Start git HTTP server
	go func() {
		if err := gitSrv.ListenAndServe(cfg.Server.GitHTTPAddr); err != nil {
			log.WithError(err).Error("git HTTP server error")
		}
	}()

	// Start git SSH server
	go func() {
		if err := sshSrv.ListenAndServe(cfg.Server.GitSSHAddr); err != nil {
			log.WithError(err).Error("git SSH server error")
		}
	}()

	// Start web UI
	go func() {
		if err := webSrv.ListenAndServe(cfg.Server.WebUIAddr); err != nil {
			log.WithError(err).Error("web UI error")
		}
	}()

	// Handle shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.WithField("signal", sig).Info("shutting down")
	cancel()
	gitSrv.Shutdown(context.Background())
	sshSrv.Close()

	log.Info("github-at-home stopped")
}

// buildElector returns a LeaseElector when running in K8s and a LocalElector
// otherwise. Local-dev (no K8s client) must keep working without RBAC for
// coordination.k8s.io leases.
func buildElector(k8sClient *k8s.Client, cfg *config.Config) (leader.Elector, error) {
	if k8sClient == nil {
		log.Info("no K8s client; using local always-leader elector")
		return leader.NewLocal(), nil
	}
	return leader.NewLease(leader.LeaseConfig{
		Clientset: k8sClient.Clientset(),
		Namespace: cfg.K8s.Namespace,
	})
}

// logDispatcher is a fallback dispatcher that just logs jobs when K8s is not available.
type logDispatcher struct{}

func (d *logDispatcher) Dispatch(job *store.Job) (string, error) {
	log.WithFields(log.Fields{
		"job_id":   job.ID,
		"workflow": job.WorkflowName,
		"job_name": job.JobName,
	}).Warn("job dispatched but no K8s cluster available — job will not execute")
	return "", nil
}

// startGRPCServer starts the gRPC server in a goroutine.
func startGRPCServer(cfg *config.Config, st store.Backend, srv *server.Server) {
	go func() {
		lis, err := net.Listen("tcp", cfg.Server.GRPCAddr)
		if err != nil {
			log.WithError(err).Fatal("failed to listen for gRPC")
		}

		grpcServer := grpc.NewServer()
		pb.RegisterRunnerServiceServer(grpcServer, srv)
		pb.RegisterControlServiceServer(grpcServer, srv)

		log.WithField("addr", cfg.Server.GRPCAddr).Info("gRPC server starting")
		if err := grpcServer.Serve(lis); err != nil {
			log.WithError(err).Fatal("gRPC server error")
		}
	}()
}

// handlePushes processes push events from the git server.
func handlePushes(sched *scheduler.Scheduler, st store.Backend, cfg *config.Config, repoName string, pushes []gitserver.PushInfo) {
	for _, push := range pushes {
		if push.NewSHA == "0000000000000000000000000000000000000000" {
			continue // deleted ref
		}

		repoPath := cfg.Server.ReposDir + "/" + repoName + ".git"

		// Read per-project config
		projCfg, err := gitserver.ReadProjectConfig(repoPath)
		if err != nil {
			log.WithError(err).Warn("failed to read project config")
			projCfg = gitserver.DefaultProjectConfig()
		}

		// Determine event name
		eventName := "push"
		if strings.HasPrefix(push.Ref, "refs/tags/") {
			eventName = "create"
		}

		// Generate event JSON
		defaultBranch := "main"
		if repo, err := st.GetRepo(repoName); err == nil && repo.DefaultBranch != "" {
			defaultBranch = repo.DefaultBranch
		}

		cloneURL := "http://localhost" + cfg.Server.GitHTTPAddr + "/" + repoName + ".git"

		eventJSON, err := gitserver.GeneratePushEvent(
			repoPath, repoName, push.OldSHA, push.NewSHA, push.Ref,
			cloneURL, defaultBranch,
		)
		if err != nil {
			log.WithError(err).Error("failed to generate event JSON")
			continue
		}

		branch := hooks.ExtractBranchName(push.Ref)

		repoCfg := scheduler.RepoConfig{
			DefaultBranch:     defaultBranch,
			GitRef:            push.Ref,
			GitSHA:            push.NewSHA,
			CloneURL:          cloneURL,
			TriggerAuto:       projCfg.Trigger != "manual",
			ApprovalWorkflows: projCfg.Approval,
		}

		ctx := context.Background()
		if err := sched.SubmitEventFromBareRepo(ctx, repoPath, repoName, eventName, eventJSON, repoCfg, projCfg.Workflows); err != nil {
			log.WithError(err).WithFields(log.Fields{
				"repo":   repoName,
				"branch": branch,
			}).Error("failed to submit event")
		} else {
			log.WithFields(log.Fields{
				"repo":   repoName,
				"branch": branch,
				"event":  eventName,
			}).Info("event submitted")
		}
	}
}

// runPostSuccessHooksIfReady checks if a run is fully complete and runs hooks.
func runPostSuccessHooksIfReady(ctx context.Context, st store.Backend, sched *scheduler.Scheduler, cfg *config.Config, jobID string) {
	job, err := st.GetJob(jobID)
	if err != nil || job.RunID == "" {
		return
	}

	run, err := st.GetRun(job.RunID)
	if err != nil || run.Status != "success" {
		return
	}

	// Check if all jobs succeeded
	allSuccess := true
	for _, jid := range run.JobIDs {
		j, err := st.GetJob(jid)
		if err != nil || j.Status != store.JobStatusSuccess {
			allSuccess = false
			break
		}
	}

	if !allSuccess {
		return
	}

	// Read project config for hooks
	repoPath := cfg.Server.ReposDir + "/" + run.RepoName + ".git"
	projCfg, err := gitserver.ReadProjectConfig(repoPath)
	if err != nil || projCfg.OnSuccess == nil {
		return
	}

	// Build hooks
	var runHooks []hooks.RunHook
	if projCfg.OnSuccess.PushToRemote != nil {
		runHooks = append(runHooks, hooks.NewPushToRemoteHook(projCfg.OnSuccess.PushToRemote, nil))
	}
	if projCfg.OnSuccess.OpenPR != nil {
		runHooks = append(runHooks, hooks.NewOpenPRHook(projCfg.OnSuccess.OpenPR, nil))
	}

	if len(runHooks) == 0 {
		return
	}

	_ = st.UpdateRunStatus(run.ID, "hooks_running")

	params := hooks.HookParams{
		RepoName:     run.RepoName,
		BareRepoPath: repoPath,
		Branch:       hooks.ExtractBranchName(run.Branch),
		SHA:          run.SHA,
		RunID:        run.ID,
	}

	if err := hooks.RunPostSuccessHooks(ctx, runHooks, params); err != nil {
		log.WithError(err).Error("post-success hooks failed")
		_ = st.UpdateRunStatus(run.ID, "hooks_failed")
	} else {
		_ = st.UpdateRunStatus(run.ID, "hooks_complete")
	}
}

// Ensure workflow package is used (referenced by scheduler now)
var _ = workflow.ParseWorkflow

// seedTestData inserts sample jobs, a runner, and a repo so the web UI has
// content to display during local development.
func seedTestData(st store.Backend) {
	now := time.Now()

	// Seed a repo
	_ = st.SaveRepo(&store.RepoRecord{
		Name:          "demo-app",
		DefaultBranch: "main",
		TriggerAuto:   true,
		CreatedAt:     now.Add(-24 * time.Hour),
	})

	runID := uuid.New().String()

	// Seed a run
	jobs := []struct {
		name     string
		wf       string
		status   store.JobStatus
		started  time.Duration
		finished time.Duration
	}{
		{"lint", "ci", store.JobStatusSuccess, -10 * time.Minute, -8 * time.Minute},
		{"test", "ci", store.JobStatusSuccess, -8 * time.Minute, -5 * time.Minute},
		{"build", "ci", store.JobStatusRunning, -5 * time.Minute, 0},
		{"deploy", "deploy", store.JobStatusPendingApproval, 0, 0},
	}

	var jobIDs []string
	for _, j := range jobs {
		id := uuid.New().String()
		jobIDs = append(jobIDs, id)

		workflowYAML := fmt.Sprintf(`name: %s
on: push
jobs:
  %s:
    runs-on: ubuntu-latest
    steps:
      - name: Run
        run: echo "running %s"
`, j.wf, j.name, j.name)

		event := map[string]any{
			"ref":        "refs/heads/main",
			"repository": map[string]any{"full_name": "demo-app", "default_branch": "main"},
		}
		eventJSON, _ := json.Marshal(event)

		job := &store.Job{
			ID:            id,
			WorkflowName:  j.wf,
			WorkflowFile:  j.wf + ".yml",
			JobName:       j.name,
			TargetJobID:   j.name,
			Status:        j.status,
			RepoPath:      "/data/repos/demo-app.git",
			GitRef:        "refs/heads/main",
			GitSHA:        "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2",
			EventName:     "push",
			WorkflowYAML:  []byte(workflowYAML),
			EventJSON:     eventJSON,
			DefaultBranch: "main",
			CloneURL:      "http://localhost:3000/demo-app.git",
			Labels:        []string{"ubuntu-latest"},
			CreatedAt:     now.Add(-10 * time.Minute),
			RunID:         runID,
		}
		if j.started != 0 {
			job.StartedAt = now.Add(j.started)
		}
		if j.finished != 0 {
			job.CompletedAt = now.Add(j.finished)
		}

		_ = st.SaveJob(job)
		log.WithFields(log.Fields{"job_id": id, "name": j.name, "status": j.status}).Info("seeded test job")
	}

	_ = st.SaveRun(&store.RunRecord{
		ID:        runID,
		RepoName:  "demo-app",
		Branch:    "refs/heads/main",
		SHA:       "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2",
		JobIDs:    jobIDs,
		Status:    "running",
		CreatedAt: now.Add(-10 * time.Minute),
	})

	// Seed a runner
	_ = st.SaveRunner(&store.RunnerInfo{
		ID:            "runner-local-1",
		Labels:        []string{"ubuntu-latest", "self-hosted"},
		MaxConcurrent: 4,
		Hostname:      "dev-machine",
		OS:            "linux",
		Arch:          "amd64",
		RegisteredAt:  now.Add(-1 * time.Hour),
		LastHeartbeat: now.Add(-30 * time.Second),
		Online:        true,
	})

	log.WithField("run_id", runID).Info("seeded test data for UI development")
}
