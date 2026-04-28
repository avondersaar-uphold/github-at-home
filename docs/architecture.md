# Architecture

This document records the load-bearing design decisions for github-at-home as it
evolves from a single-replica K8s service into a highly-available, in-house
GitHub replacement for ~200 developers.

Every decision below records *why this and not that*, so future-us does not
re-litigate. Update this doc when a decision is revisited; do not delete history.

---

## Goals and non-goals

**Goals**
- Survive a GitHub.com outage. Devs can clone, push, open PRs, comment, run CI.
- No single point of failure. Pod restarts, AZ failures, and rolling deploys do
  not block the org.
- Stay in-house. We own the source so we can add features and respond to incidents.
- Remain stateless wherever possible. State lives in managed services
  (Aurora, S3) or in explicit, replicated layers (git nodes), never in pod memory.

**Non-goals (for now)**
- GitHub feature parity. We ship the core developer loop (browse, push, PR,
  comment, review, merge, run CI) and nothing else.
- Multi-region. Single-region multi-AZ is the bar.
- Self-service org/team admin. Auth and group membership ride on Okta.

---

## High-level shape

```
                            Okta (OIDC)
                                 |
                       +---------+---------+
                       |   ALB (HTTPS) +   |
                       |   NLB (SSH/TCP)   |
                       +---------+---------+
                                 |
              +------------------+------------------+
              |  Stateless replica pods (Deployment)|
              |  - Web UI       (:8080)             |
              |  - Git HTTP     (:3000)             |
              |  - Git SSH      (:2222)             |
              |  - gRPC service (:50051)            |
              |  - Scheduler (leader-elected)       |
              +--+----------+-------------+---------+
                 |          |             |
                 |          |             |
       +---------v--+   +---v---+   +-----v------+
       | Aurora PG  |   | NATS  |   | Git nodes  |
       | Multi-AZ   |   | JetStrm|  | (Spokes)   |
       | (rel state)|   | cluster|  | EBS+S3     |
       +------------+   +-------+   +------+-----+
                                           |
                                    +------v------+
                                    |   S3        |
                                    | (blobs +    |
                                    |  journal)   |
                                    +-------------+

                  K8s ephemeral Job pods (CI agents)
                  spawned per workflow job, gRPC back to service
```

---

## Storage by data shape

The single most important rule: **pick storage by data shape, not by AWS-ness.**

| Data | Where | Why |
|---|---|---|
| Auth, users, teams, repo metadata, permissions | **Aurora PG Multi-AZ** | Relational, transactional, low volume |
| PRs, comments, reviews, issues, timeline events | **Aurora PG** (separate schema) | Indexed queries, joins, JSONB for event payloads |
| Repo placement table (which nodes host which repos) | **Aurora PG** | Small, queryable, durable |
| Leader-election locks, job queue claims | **Aurora PG advisory locks** | Already present; one less service |
| Git pack objects | **S3** (content-addressed by SHA) | Immutable, dedup-friendly, cheap durable |
| Git refs journal (append-only log of ref updates) | **S3** append-log + PG mirror for query | S3 is source of truth; PG is the index |
| Hot git working state | **EBS per node** (Spokes-style) | Speed; replicated across N nodes for HA |
| PR attachments, cold archived PRs | **S3** | Large, cold, blob-shaped |
| Workflow run logs | **S3** with PG index | Append-only, big, cheap to archive |
| Full-text search across PRs/code | **PG `tsvector`** v1 -> OpenSearch later | Defer the second system until needed |
| Async messaging (events, log fanout, replication signals) | **NATS JetStream** | Durable streams, replay, fanout |
| Synchronous service-to-agent calls | **gRPC** | Already in place; right shape for request/response |

**Mental model:** content-addressed and immutable -> S3. Indexed and mutable ->
Aurora. Hot and serial -> EBS. Bus-shaped -> NATS. Don't mix.

---

## Why Aurora PG and not DynamoDB / S3 / etc.

PR data is **inherently relational** (PRs reference repos, comments reference
PRs, reviews reference users) and the query patterns are **rich**: filter, sort,
search, paginate, join. NoSQL means writing a new index for every query pattern.

S3 is wrong for hot mutable data: no atomic update, no indexing, slow LIST. It
is right for git blobs because git blobs are immutable and content-addressed.
PR comments are mutable and need indexing. Different shape, different tool.

Aurora PG Multi-AZ solves "PG isn't HA" cleanly: 6-way replicated storage across
3 AZs, sub-30s automatic failover, read replicas, point-in-time restore.

---

## Git storage: Spokes-style quorum

The hot path is git push/clone/fetch from 200 devs plus CI workers. We want
local-disk speed (EBS), HA, and durable archive (S3). The architecture mirrors
GitHub's internal "Spokes" (formerly DGit).

### Layout

- Each repo is **placed** on N=3 git nodes. One is the **primary**, two are
  **secondaries**. Placement is recorded in `repos(id, primary_node, replica_nodes[])`
  in Aurora PG.
- All three nodes hold a full bare repo on local **EBS**. Reads can come from
  any of them.
- **S3** holds the durable source of truth: pack objects (content-addressed
  blobs) and a ref-update journal (append-only log).

### Write path

1. Client connects to any replica pod (router) via HTTPS or SSH.
2. Router looks up placement in PG, forwards `git-receive-pack` stream to the
   primary git node.
3. Primary runs `receive-pack`, produces a new pack file and updated refs.
4. Primary fans out the pack file + ref update to secondaries.
5. **Quorum: ack at W=2 (primary + 1 secondary).** Client gets success.
6. Async after ack: primary writes pack object to S3 (content-addressed key)
   and appends to the S3 journal.

### Read path

- Reads route to any of the 3 placement nodes (primary preferred for "no
  replication lag" v1).
- If all 3 are unhealthy, **cold-pull from S3**: a fresh node replays the
  journal and fetches blobs to reconstruct the repo.

### Why per-repo primary, not symmetric quorum

Git's `receive-pack` requires per-ref serialization (two clients pushing `main`
simultaneously must serialize). Electing a primary per repo (PG advisory lock,
~30s TTL) matches git's mental model. Failover = re-elect.

### Why the two S3 layers are separate

- **Blob store**: pack objects keyed by SHA. Immutable, write-once, dedup-y.
- **Journal**: ref updates `(repo, ref, old_sha, new_sha, ts, primary_node)`.
  Tiny, append-only.

Conflating them hides the fact that blobs can lag the journal asynchronously
without compromising durability — the journal *names* the blobs by hash.

### Why not EFS

EFS works (RWX, multi-AZ, no replication code to write) but is slower than EBS
for git's many-small-files access pattern. With 200 devs we can probably get
away with it; we choose Spokes because it scales further and gives us a real
recovery story via S3 journal.

If Spokes proves harder than expected, EFS is the explicit fallback.

---

## Deployment target: AWS

Locked in. Concrete service mapping:

| Layer | AWS service |
|---|---|
| Kubernetes control plane | **EKS** |
| Relational state | **Aurora PostgreSQL Multi-AZ** (Serverless v2 to start, switch to provisioned if cost shape demands) |
| Blob + journal | **S3** (one bucket, prefixes for blobs/journal/attachments/log-archive) |
| Hot git storage per node | **EBS gp3** volumes |
| Object cache (action tarballs, etc.) | **S3** (separate prefix) |
| HTTPS termination | **ALB** + **ACM** certs |
| Raw TCP for SSH | **NLB** |
| DNS | **Route 53** |
| Static asset CDN (optional) | **CloudFront** |
| Metrics | **Managed Prometheus** + **Managed Grafana** |
| Logs | **CloudWatch Logs** (or Loki on EKS — decide before P9) |
| Container registry | **ECR** |
| Secrets | **Secrets Manager** (Aurora creds, Okta client secret, NATS creds) |
| IAM for pods | **IRSA** (IAM Roles for Service Accounts) — Pod -> S3, Secrets Manager |

Single region, multi-AZ. Multi-region is explicitly out of scope.

### Sharp edges (named so we don't trip on them)

- **Force-push semantics.** Old SHAs become unreachable in git but stay in S3.
  That's the feature (recovery from "I rebased and lost work"). Need a GC
  policy: archive forever vs. prune unreachable blobs after N days.
- **Replication lag during writes.** W=2 acks before the third secondary
  catches up. v1: reads always go to primary (simple, primary becomes hot).
  v2: reads include "min ref version" client expects.
- **`git gc` / repacking.** Rewrites huge pack files. Coordinate on primary,
  replicate the new pack, then delete old packs from secondaries. Never let
  two replicas repack independently.
- **Symbolic refs and reflog.** `HEAD`, `refs/remotes/*`, reflogs need to
  round-trip in the journal. Audit the full set before locking the journal format.

---

## Stateless replica pods

The web, git-HTTP, git-SSH, and gRPC servers run as a `Deployment` (3+ replicas)
behind a Service, not a single-replica StatefulSet.

**Stateless implications, named:**

- **No in-process caches that matter.** Action cache and resolved-action
  tarballs go to shared storage (S3 or EFS), not pod local disk.
- **Sessions are cookie-signed (or in PG), never in-memory.**
- **Push idempotency.** `(repo, ref, new_sha)` dedupe key on post-receive
  events so client retries don't double-dispatch CI runs.
- **SSH is fine.** `git-upload-pack` / `git-receive-pack` are short-lived per
  connection, no session state to share. NLB round-robin works.
- **SSE fanout via NATS** so a log producer on replica A reaches a subscriber
  on replica B. Optional: sticky-by-cookie at the ingress to reduce fanout cost.

### Leader election

Only the **scheduler dispatch loop** and **K8s Job watcher** run on a single
leader. Everything else (HTTP, gRPC, git, web, SSE, NATS consumers) runs on
every replica.

Leader election uses `k8s.io/client-go/tools/leaderelection` with a Lease object,
or PG advisory locks if we want the dependency graph smaller. Default: K8s Lease.

Keep the leader-only surface tight. If it grows, HA degrades to active/passive.

---

## Messaging: NATS JetStream

NATS is the async event spine. One bus, not three IPC mechanisms grown ad hoc.

**Used for:**
- SSE log broker fanout across replicas (replaces in-process pub/sub and the
  earlier idea of PG `LISTEN/NOTIFY` — NATS handles bigger payloads with replay).
- Workflow event bus: `git-receive` -> scheduler -> dispatcher -> agents.
  Decouples producers from consumers; new consumers (audit, webhooks, metrics)
  attach without changing producers.
- Git replication signals between primary and secondaries ("new pack at this
  S3 key, fetch and apply").
- Future webhook delivery, audit fanout.

**Not used for:**
- Synchronous agent ↔ service calls. Those stay on **gRPC** (registration,
  heartbeats, job assignment). Right shape, already working.
- Service discovery for pods. K8s already does that.
- Repo placement state. That lives in PG.
- Monitoring. Prometheus scrapes NATS like everything else.

### Topology

3-replica NATS cluster, JetStream enabled, deployed in EKS. Single binary,
embedded ops cost is low.

---

## Auth: Okta OIDC direct

- Web UI: Okta OIDC via `coreos/go-oidc`. Session cookies, middleware on web
  handlers.
- Git over HTTPS: short-lived **PATs** minted post-Okta-login. Git basic auth
  cannot do OIDC directly.
- Git over SSH: self-service "paste your key after Okta login" page. Maps key
  -> user in the existing `users` bucket / table.
- No Cognito. Cognito only adds value if we federate multiple IdPs. We don't.

---

## Network and ingress

| Concern | Choice |
|---|---|
| HTTPS termination | **ALB + ACM** (free certs) for web (:8080) + git HTTP (:3000) |
| TCP for SSH | **NLB** for git SSH (:2222). ALB doesn't do raw TCP |
| Static assets | **CloudFront** in front of UI assets (optional, low effort) |
| Pod networking | EKS default (VPC CNI) |

---

## Observability

- **Prometheus + Grafana** (or Managed Grafana) for metrics. NATS, Aurora,
  pods, K8s control plane all expose metrics; Prometheus scrapes.
- **Loki or CloudWatch Logs** for logs.
- **OpenTelemetry** for traces (deferred until pain).

NATS is *monitored by* Prometheus, not the other way around. NATS is a bus, not
a monitoring platform.

---

## PR data model (preview, not final)

The schema design that's load-bearing right now is **how diff comments anchor**.
Decision before any PR code lands:

| Option | Anchor | Force-push behavior |
|---|---|---|
| 1 | `(file, line, commit_sha)` | Mark outdated when line moves |
| 2 | `(file, line, blob_sha + diff_position)` | Survives some edits |
| 3 | Patience-diff stable position | Survives most edits (GitHub's approach) |

**v1: option 1.** Design the schema so option 3 is reachable later. Do not
paint into a corner.

Other tables (preview):
- `prs(id, repo_id, number, title, body, author_id, head_ref, base_ref, head_sha, base_sha, state, created_at, updated_at)`
- `pr_comments(id, pr_id, author_id, body, anchor_file, anchor_line, anchor_commit_sha, created_at, outdated_at)`
- `pr_reviews(id, pr_id, reviewer_id, state, body, submitted_at)`
- `pr_events(id, pr_id, kind, payload jsonb, actor_id, ts)` -- timeline, JSONB
  for forward compat

---

## Things explicitly deferred

- Multi-region.
- Reusable workflows beyond what GitHub Actions parser already supports.
- Marketplace action proxy (we already pull from `github.com/actions/*`).
- In-browser merge conflict resolution. v1 surfaces conflicts; resolution is
  CLI-side.
- OIDC token issuance to running CI jobs (`GITHUB_TOKEN` parity).
- Notifications (email, Slack). Hooks framework exists; wire later.
