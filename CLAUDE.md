# github-at-home

Kubernetes-native self-hosted GitHub Actions replacement. Hosts bare git repositories directly — users `git push` to the service, which parses `.github/workflows/` files with a custom workflow engine, and dispatches jobs as ephemeral Kubernetes Job pods.

## Tech Stack
- **Language**: Go 1.25
- **Module path**: `github.com/nektos/github-at-home`
- **Persistence**: Aurora PostgreSQL (deployed) via `pgx` + `golang-migrate`. bbolt is kept behind the `localdev` build tag for Tier-0 / offline dev only.
- **Message bus**: NATS + JetStream (deployed). In-memory fake under `internal/bus` for tests and Tier-0 dev.
- **Key dependencies**: gRPC, protobuf, pgx, golang-migrate, nats.go, go-git, logrus, gliderlabs/ssh, client-go, HTMX + Pico CSS (CDN). bbolt remains a dependency for the localdev backend.

See `docs/architecture.md` for the HA design (Aurora + NATS + Spokes-style git nodes) and `docs/phases.md` for the migration plan and current phase.

## Architecture

**Ephemeral K8s workers**: The service hosts bare git repos on a PVC. On `git push`, it parses workflows, creates K8s Jobs (one per workflow job) with a DinD sidecar. Each agent pod pulls its assignment via gRPC, clones the repo, executes steps, reports results, and exits.

**Web UI**: Lightweight Atlantis-style dashboard using Go `html/template` + HTMX + Pico CSS. Live log streaming via SSE. Approval buttons for gated workflows.

**Per-project config**: `.github-at-home.yml` in repo root controls trigger mode (auto/manual), workflow filtering, approval gates, and post-success hooks (push to remote, open PR).

### Project Structure
```
cmd/github-at-home/main.go           # Service daemon
cmd/github-at-home-agent/main.go     # Ephemeral agent (K8s Job pod)
api/proto/runner.proto                # gRPC service definitions
api/gen/                              # Generated protobuf Go code
deploy/                               # K8s manifests + Dockerfiles
internal/
  config/config.go                    # YAML config loading
  server/
    server.go                         # gRPC server (RunnerService + ControlService)
  gitserver/
    server.go                         # HTTP git server (git-http-backend CGI)
    ssh.go                            # SSH git server (gliderlabs/ssh)
    config.go                         # Per-project .github-at-home.yml reader
    event.go                          # GitHub-compatible push event JSON generation
    users.go                          # User + SSH key management
  workflow/
    model.go                          # GitHub Actions data model
    parser.go                         # Workflow YAML parser (custom, no act)
    expressions.go                    # ${{ }} expression evaluator
    planner.go                        # Event matching + job dependency ordering
    executor.go                       # Step execution engine (run/uses steps)
    actions.go                        # Action resolution + caching
  scheduler/
    scheduler.go                      # Plan -> persist -> dispatch via store.ClaimQueuedJob; approval, run tracking. Stages gated by JobStatusBlocked rather than an in-memory queue.
  leader/
    elector.go                        # Elector interface + LocalElector (always-leader, dev/tests)
    lease.go                          # LeaseElector via client-go leaderelection (coordination.k8s.io/v1 Lease, prod)
  k8s/
    client.go                         # Kubernetes client wrapper
    dispatcher.go                     # K8s Job creation (agent + DinD sidecar)
    watcher.go                        # K8s Job completion watcher (leader-only)
  hooks/
    hooks.go                          # Post-success hook runner interface
    push_remote.go                    # Push to GitHub remote (go-git)
    open_pr.go                        # Auto-open PR (stubbed)
    auth.go                           # Auth provider interface (stubbed)
  store/
    backend.go                        # Backend interface (the seam): jobs, runners, logs, repos, k8s_jobs, runs, users, push_events; ClaimQueuedJob/UnblockStage queue ops; TouchRunnerHeartbeat; RecordPushEvent.
    aurora.go                         # Postgres/Aurora impl (deployed)
    bbolt.go                          # bbolt impl (build tag `localdev` only)
    factory.go                        # Open(Config{DSN, LocalDevPath})
    factory_localdev.go / _release.go # build-tag-gated bbolt selection
    migrations.go + migrations/       # golang-migrate SQL migrations
    models.go                         # Data models (Job with JobStatusBlocked for stage gating, RunRecord, RepoRecord, User, etc.)
  bus/
    bus.go                            # Bus interface (Publish, PublishDurable, Subscribe)
    subjects.go                       # logs.<jobID>, events.push, events.workflow.<kind>, git.replication.<repoID>
    nats.go                           # NATS+JetStream impl (deployed)
    mem.go                            # In-process fake for tests / Tier-0
    factory.go                        # Open(Config{URL, LocalDev})
    events.go                         # PushEvent / WorkflowEvent payloads + helpers
  web/
    server.go                         # Web UI HTTP server + handlers
    sse.go                            # SSE log broker, bus-backed (logs.<jobID>)
    templates/                        # Go html/template files (embedded)
  agent/
    agent.go                          # gRPC client, heartbeat loop
    ephemeral.go                      # Single-job mode for K8s pods
    executor.go                       # Workflow execution via workflow.Executor
    reporter.go                       # Log streaming via gRPC
```

## Makefile Targets
```sh
make                # vet + build (default)
make build          # build both binaries to bin/
make test           # go test ./...
make test-v         # verbose tests
make test-race      # tests with race detector
make vet            # go vet ./...
make lint           # vet + golangci-lint
make proto          # regenerate protobuf
make docker         # build both Docker images
make up             # docker compose: start service locally
make down           # docker compose: tear down
make run-agent JOB_ID=<id>  # run an ephemeral agent for a job
make deploy         # kubectl apply -k deploy/
make tidy           # go mod tidy
make clean          # rm -rf bin/
```

## gRPC Services
- **RunnerService** (agent <-> service): Register, Heartbeat, ReportJobResult, StreamLogs, GetWorkspace, GetJobAssignment
- **ControlService** (CLI/UI <-> service): ListRunners, ListJobs, GetJobLogs, CancelJob, TriggerWorkflow, ApproveJob, RejectJob, CreateRepo, ListRepos

## Event Flow
```
git push (HTTP :3000 or SSH :2222)
  -> bare repo updated on PVC
  -> post-receive hook / SSH callback
  -> store.RecordPushEvent dedupes on (repo, ref, new_sha); duplicates dropped
  -> read .github-at-home.yml from repo HEAD
  -> workflow parser (internal/workflow)
  -> scheduler persists jobs to Aurora (stage 0 = queued, stage>0 = blocked); leader replica's dispatch loop picks up via ClaimQueuedJob
  -> K8s Job created per workflow job (agent + DinD sidecar)
  -> agent pod: GetJobAssignment -> clone repo -> execute steps -> report result -> exit
  -> leader's K8s Job watcher fires OnJobComplete -> UnblockStage(N+1) -> next stage dispatched
  -> on all jobs success: leader runs post-success hooks (push to remote, etc.)
  -> web UI shows live logs via SSE (bus-backed; any replica), approval buttons for gated workflows
```

## Ports
| Port | Service |
|------|---------|
| 50051 | gRPC (agent <-> service) |
| 3000 | Git HTTP (Smart HTTP protocol) |
| 2222 | Git SSH (public key auth) |
| 8080 | Web UI (dashboard, logs, approvals) |

## Per-Project Config (`.github-at-home.yml`)
```yaml
trigger: auto              # "auto" or "manual"
workflows: [test.yml]      # which workflows to run (omit for all)
approval: [deploy.yml]     # workflows requiring manual approval
on_success:
  push_to_remote:
    enabled: false
    url: https://github.com/user/repo.git
    branch: same
  open_pr:
    enabled: false         # stubbed for future
```

## Kubernetes Deployment
Manifests in `deploy/`: namespace, RBAC, ConfigMap, StatefulSet (1 replica, 2 PVCs), Service (ClusterIP), NATS StatefulSet (3 replicas, JetStream PVC). Dockerfiles for both service and agent. Aurora is provisioned out-of-band; the service connects via DSN from config.

## Run State Machine
A Run groups all jobs from one push: `pending` -> `running` -> `hooks_running` -> `complete` | `failed` | `hooks_failed`
