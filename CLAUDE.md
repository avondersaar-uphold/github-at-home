# github-at-home

Kubernetes-native self-hosted GitHub Actions replacement. Hosts bare git repositories directly — users `git push` to the service, which parses `.github/workflows/` files with a custom workflow engine, and dispatches jobs as ephemeral Kubernetes Job pods.

## Tech Stack
- **Language**: Go 1.25
- **Module path**: `github.com/nektos/github-at-home`
- **Key dependencies**: gRPC, protobuf, bbolt, go-git, logrus, gliderlabs/ssh, client-go, HTMX + Pico CSS (CDN)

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
    queue.go                          # Job queue with stage ordering
    scheduler.go                      # Plan -> queue -> dispatch, approval, run tracking
  k8s/
    client.go                         # Kubernetes client wrapper
    dispatcher.go                     # K8s Job creation (agent + DinD sidecar)
    watcher.go                        # K8s Job completion watcher
  hooks/
    hooks.go                          # Post-success hook runner interface
    push_remote.go                    # Push to GitHub remote (go-git)
    open_pr.go                        # Auto-open PR (stubbed)
    auth.go                           # Auth provider interface (stubbed)
  store/
    store.go                          # bbolt persistence (7 buckets)
    models.go                         # Data models (Job, RunRecord, RepoRecord, User, etc.)
  web/
    server.go                         # Web UI HTTP server + handlers
    sse.go                            # SSE log broker (pub/sub per job)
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
  -> read .github-at-home.yml from repo HEAD
  -> workflow parser (internal/workflow)
  -> scheduler queues jobs (or sets pending_approval)
  -> K8s Job created per workflow job (agent + DinD sidecar)
  -> agent pod: GetJobAssignment -> clone repo -> execute steps -> report result -> exit
  -> on all jobs success: run post-success hooks (push to remote, etc.)
  -> web UI shows live logs via SSE, approval buttons for gated workflows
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
Manifests in `deploy/`: namespace, RBAC, ConfigMap, StatefulSet (1 replica, 2 PVCs), Service (ClusterIP). Dockerfiles for both service and agent.

## Run State Machine
A Run groups all jobs from one push: `pending` -> `running` -> `hooks_running` -> `complete` | `failed` | `hooks_failed`
