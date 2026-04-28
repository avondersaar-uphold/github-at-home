# Local development

Three tiers of feedback loop, optimized for different work:

| Tier | Use when | Boot time | Realism |
|---|---|---|---|
| **0 — Offline** (`-tags localdev`) | On a plane; unit tests; quick smoke | <1s | Lowest |
| **1 — Compose deps + host binary** | 95% of feature work | ~10s | Medium |
| **2 — Full kind cluster** | K8s-specific paths; pre-PR integration | ~30s | High |

Pick the lowest tier that surfaces the bug you're hunting. Don't reach for kind to debug a SQL query.

---

## Tier 0 — Offline (`-tags localdev`)

```sh
make build TAGS=localdev    # binary uses bbolt, no external deps
make test                   # unit tests via -tags localdev
```

Useful for: pure logic bugs, parser changes, expression evaluator, model validation. Anything that doesn't actually need a database, message bus, or blob store.

`bbolt` is kept behind the build tag forever — never deployed, always available.

---

## Tier 1 — Compose deps + host binary

The day-to-day loop. Code runs on the host (`go run` or `air`), supporting services run in Docker.

```sh
make dev-up         # bring up postgres, nats, minio, dex
make run            # go run with dev env, hot reload via air
make dev-seed       # create test user, repo, sample workflow
make dev-logs       # tail compose service logs
make dev-reset      # nuke all volumes (postgres, nats, minio), fresh start
make dev-down
```

### Services

| Service | Image | Host port | Stand-in for |
|---|---|---|---|
| `postgres` | `postgres:16` | 5432 | Aurora PG Multi-AZ |
| `nats` | `nats:2-alpine` (`-js`) | 4222, 8222 | NATS JetStream cluster |
| `minio` | `minio/minio` | 9000 (API), 9001 (console) | S3 |
| `minio-bootstrap` | `minio/mc` (one-shot) | — | bucket creation |
| `dex` | `dexidp/dex` | 5556 | Okta OIDC |

The service binary itself runs on the host on the existing ports (3000 git-HTTP, 2222 SSH, 8080 web, 50051 gRPC).

### Why host binary, not in compose

- Hot reload via [air](https://github.com/cosmtrek/air) — sub-second rebuild on save
- Debugger attach (delve) works without container shenanigans
- The binary is the unit being iterated on; compose is the supporting cast
- Compose state survives binary restarts — fast iteration

### Dispatcher in Tier 1

Workflow jobs need to run somewhere, and Tier 1 has no K8s. The `scheduler.Dispatcher` interface has multiple implementations:

| Impl | Used in | What it does |
|---|---|---|
| `K8sDispatcher` (`internal/k8s/`) | prod, kind | Creates K8s Jobs |
| `LocalDockerDispatcher` (stub at `internal/scheduler/local_docker_dispatcher.go`) | Tier 1 | `docker run` against the host daemon |
| `InProcessDispatcher` (TODO) | Tier 0, fast tests | Runs the agent goroutine in-process |

Selection via `GAH_DISPATCHER=k8s|docker|inproc` env var, default `k8s` in real deploys, `docker` in `make run`.

---

## Tier 2 — Full kind cluster

For testing the actual K8s dispatch path, RBAC, leader election, rolling deploys.

```sh
make integ-up       # kind cluster + install full stack via helm/kustomize
make integ-test     # integration test suite against kind
make integ-down
```

Stack installed:
- 3-node kind cluster
- Service Deployment (3 replicas)
- Postgres via [CloudNativePG](https://cloudnative-pg.io/) — same operator pattern as prod (substitute for RDS Aurora)
- NATS via the [NATS helm chart](https://github.com/nats-io/k8s)
- MinIO via the MinIO operator
- Dex for OIDC

**Local registry**: kind binds a local Docker registry so `make integ-push` puts images in front of the cluster instantly without Hub round-trip.

---

## Configuration layering

Service reads config in this order (later wins):
1. Compiled defaults
2. `/etc/github-at-home/config.yml` (prod)
3. `./deploy/dev/config.yml` (dev)
4. `GAH_*` env vars

`GAH_PROFILE=dev` switches default endpoints to localhost (Postgres on `:5432`, NATS on `:4222`, MinIO on `:9000`, Dex on `:5556`).

---

## Sharp edges to know about

### MinIO ≠ S3 for everything
Mostly compatible, watch for:
- Multipart upload threshold defaults differ
- Eventual consistency: MinIO is strongly consistent; real S3 is too now, but legacy code patterns may differ
- Presigned URL signature versions
- IAM policy semantics — keep S3 IAM logic in code paths that have integration tests against real S3 in CI, not just MinIO

### Postgres ≠ Aurora
Postgres in Docker is fine for app correctness. Aurora-specific behaviors don't show up here:
- Parameter group tweaks
- Serverless v2 cold-start latency
- IAM database authentication (IRSA → DB)
- Read-replica routing

Keep schema portable. Avoid Aurora-only extensions for now (we don't use any).

### Dex ≠ Okta
Same OIDC protocol; different in:
- Group claim shapes
- SCIM provisioning (Okta has it, Dex doesn't)
- Custom authorization server rules
- Token lifetimes and refresh semantics

Don't write code that depends on Okta-specific claim shapes. Abstract the OIDC user → internal `User` mapping behind a small interface.

### NATS JetStream stream config drift
Streams should be declared by the app at startup, idempotently. If you set them up only via compose init, you'll get drift between dev and prod. Use the same declaration code path everywhere.

### `make dev-reset` must nuke everything
Forgetting one volume creates "works on my machine because of leftover state" bugs. The target wipes Postgres, NATS, *and* MinIO state. If we add a service with persistent state, update the target.

### Port collisions on the host
Tier 1 binds: 5432, 4222, 8222, 9000, 9001, 5556 (compose deps) + 3000, 2222, 8080, 50051 (the binary). If any conflict with what you have running, override with a `.env` file (compose reads it).

### `localdev` build tag must stay green in CI
Once Aurora-specific code lands, it's tempting to break Tier 0. CI lane builds with `-tags localdev` to catch this immediately.

---

## Seeding

`make dev-seed` runs `cmd/seed-dev/` (TODO) which creates:
- One test user (`alice`) with a deterministic SSH key
- One repo (`alice/hello`) initialized with a `.github/workflows/test.yml`
- One sample run in each terminal state for UI testing

Idempotent — safe to run repeatedly. Keep the seed dataset small and stable; if a feature needs more, add it to seed rather than spinning up fixtures inline.
