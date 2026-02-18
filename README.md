# "We don't need GitHub, we have GitHub at home"

**GitHub at home:**

---

A Kubernetes-native self-hosted GitHub Actions replacement. Push to a built-in git server, get your workflows executed in ephemeral pods. Same workflow YAML you already know, running on your own infrastructure.

![github-at-home](ghh.png)

## How It Works

```
git push http://service:3000/myrepo.git
  -> bare repo updated
  -> post-receive hook fires
  -> read .github-at-home.yml (trigger mode, approval gates, hooks)
  -> parse .github/workflows/*.yml
  -> schedule jobs (respecting needs: dependencies)
  -> create K8s Job per workflow job (agent + Docker-in-Docker sidecar)
  -> agent clones repo, executes steps, streams logs, reports result, exits
  -> all jobs pass? run post-success hooks (push to GitHub, open PR, etc.)
```

## Architecture

- **Service** (`github-at-home`): Hosts bare git repos on a PVC, parses workflows with a custom engine, dispatches K8s Jobs, tracks state in bbolt, serves a web UI
- **Ephemeral agents** (`github-at-home-agent`): K8s Job pods that pull a single job assignment via gRPC, execute it with Docker, report results, and exit
- **Git server**: Smart HTTP (`:3000`) via `git-http-backend` + SSH (`:2222`) via `gliderlabs/ssh` with public key auth
- **Web UI** (`:8080`): Atlantis-style dashboard — live logs via SSE, approval buttons for gated workflows, user/SSH key management
- **Per-project config**: `.github-at-home.yml` in repo root controls triggers, workflow selection, approval gates, and post-success hooks

## Tech Stack

- Go 1.25
- gRPC + Protobuf
- Custom GitHub Actions workflow parser + executor (no external dependencies)
- Kubernetes client-go (Job creation + watching)
- bbolt (embedded persistence)
- go-git
- gliderlabs/ssh
- HTMX + Pico CSS (web UI, no build step)

## Building

```sh
make              # vet + build
make build        # build both binaries to bin/
make docker       # build both Docker images
```

## Local Testing (Docker Compose)

```sh
make up           # start the service (git server + web UI + gRPC)
make down         # tear down
make run-agent JOB_ID=<id>  # run an agent for a specific job
```

The service starts with all ports exposed — push repos, view the web UI, and manually trigger agents.

## Deploying to Kubernetes

```sh
make deploy       # kubectl apply -k deploy/
```

## Usage

```sh
# Add the service as a git remote
git remote add home http://localhost:3000/myrepo.git

# Push to trigger workflows
git push home main

# Or use SSH (after adding your public key via the web UI)
git remote add home ssh://git@localhost:2222/myrepo.git
git push home main
```

The web UI at `http://localhost:8080` shows runs, jobs, live logs, and approval controls.

## Per-Project Config

Place `.github-at-home.yml` in your repo root:

```yaml
trigger: auto              # "auto" (default) or "manual"
workflows:                 # which workflows to run (omit for all)
  - test.yml
  - build.yml
  - deploy.yml
approval:                  # workflows requiring manual approval
  - deploy.yml
on_success:                # hooks after all jobs succeed
  push_to_remote:
    enabled: false
    url: https://github.com/user/repo.git
    branch: same           # push to same branch, or specify a name
  open_pr:
    enabled: false         # stubbed for future
```

## Ports

| Port | Service |
|------|---------|
| 50051 | gRPC (agent <-> service) |
| 3000 | Git HTTP |
| 2222 | Git SSH |
| 8080 | Web UI |

## Status

The full K8s-native architecture is implemented: custom workflow engine, git HTTP/SSH servers, K8s Job dispatch with DinD sidecars, ephemeral agent mode, approval workflows, post-success hooks (push to remote), web UI with live log streaming. Remaining work: TLS, token auth for git remotes, `open_pr` hook implementation, and tests.
