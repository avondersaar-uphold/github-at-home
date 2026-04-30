# Phases

Sequenced plan to take github-at-home from single-replica StatefulSet to
HA-for-200-devs. Each phase has an explicit **exit gate** — do not start phase
N+1 until phase N's gate is met in production.

Read `docs/architecture.md` first; this doc assumes those decisions.

---

## Status

| Phase | Status | Notes |
|---|---|---|
| P1 — Store abstraction + Aurora | **code complete** | Aurora is the deployed backend; bbolt behind `-tags localdev`. Production exit-gate items (Aurora Multi-AZ live, PITR + restore drill) are infra and tracked outside this repo. |
| P2 — NATS bus | **code complete** | `internal/bus` with NATS+JetStream prod impl and in-memory fake. SSE log fanout + workflow lifecycle events flow through the bus. NATS StatefulSet manifest in `deploy/nats.yaml`. JetStream backups + actual cluster bring-up are infra. |
| P3 — Stateless replicas + leader election | **code complete (manifest deferred)** | Pod-internal state moved into Aurora (queue, heartbeats, push-event dedupe). Leader election via `internal/leader` — Lease-based in K8s, always-leader locally. `cmd/github-at-home/main.go` gates `sched.Run` and `k8sClient.WatchJobs` behind the elector. **Manifest stays StatefulSet replicas=1 for now**: scaling out requires a shared `ReadWriteMany` repos volume (EFS), which is the same SPOF that P4–P5 already plan to dismantle by moving repos to S3-backed Spokes nodes. Doing EFS first then ripping it out for Spokes is throwaway work. |
| P4–P9 | not started | P4 dismantles the repos PVC; replicas=3 happens naturally once the repos volume is no longer pod-local. |

Update this table at the start of each phase and at exit-gate sign-off. The git log is the source of truth for what shipped; this table tells a fresh checkout where to pick up.

---

---

## Ordering rationale

HA is non-negotiable (200 devs, no SPOF). PR features are pressure but second.
Doing PR schema work on bbolt and migrating to Aurora later means writing the
schema twice plus a one-shot migrator. Therefore: **store swap first, features
second.**

```
P1 store abstraction + Aurora     ──┐
P2 NATS bus                          │ HA foundations
P3 stateless replicas + leader       │ (no user-visible features yet)
P4 Spokes single-node spike (S3)     │
P5 Spokes quorum (W=2/N=3)           │ <- HA achieved here
                                   ──┘
P6 Okta + HTTPS                       <- security baseline
P7 Git browse UI                      <- features begin
P8 PRs + comments + reviews
P9 Cold-pull recovery + hardening
```

---

## Phase 1 — Store abstraction + Aurora as primary

**Why first.** PR/comment schemas should land directly in their forever home.
Nothing is in production yet, so this is a clean build-against-Aurora-from-day-one,
not a migration.

**Work**
- Define `Store` interface in `internal/store/` covering all 7 current bbolt
  buckets (`jobs`, `runners`, `logs`, `repos`, `k8sjobs`, `runs`, `users`).
- Aurora impl using `pgx` + plain SQL (or `sqlc` if the team prefers).
- bbolt impl kept behind a `-tags localdev` build tag — useful for local dev
  and offline work, never deployed.
- **RDS Aurora PostgreSQL Multi-AZ**, Serverless v2 to start. Provisioned
  upgrade path if usage shape demands.
- IRSA for pod-to-Aurora auth (no long-lived DB passwords in env vars).
- Schema migrations via `golang-migrate` or `goose`. Versioned, forward-only by
  default, reversible only when trivially safe.

**Exit gate**
- Aurora running Multi-AZ.
- Service deployed against Aurora; runtime path has no bbolt code.
- `localdev` build tag verified — `make build TAGS=localdev` produces a binary
  that runs against bbolt for local testing.
- Backups (PITR) and restore drill verified.

**Once we have prod traffic**, schema evolution requires a real strategy. See
the "Future schema migrations" section at the bottom of this doc.

---

## Phase 2 — NATS bus

**Why second.** Phase 3 (stateless replicas) needs a cross-replica fanout
mechanism for SSE log streaming. Phase 5 (Spokes quorum) needs a replication
signal channel. Stand the bus up before either.

**Work**
- Deploy 3-replica NATS cluster in EKS, JetStream enabled.
- Define subjects:
  - `logs.{job_id}` — agent log stream, fan-out to SSE subscribers
  - `events.push` — post-receive events (durable stream)
  - `events.workflow.{kind}` — workflow lifecycle (queued, started, finished)
  - `git.replication.{repo_id}` — primary -> secondary replication signals
- Move `internal/web/sse.go` `LogBroker` from in-process pub/sub to NATS
  consumer.
- Wrap NATS client behind a `Bus` interface so tests can use an in-memory
  fake.

**Exit gate**
- All log fanout flows through NATS in prod.
- A single replica restart does not interrupt SSE streams to connected clients
  (streams reconnect via NATS).
- JetStream backups configured.

---

## Phase 3 — Stateless replicas + leader election

**Why now.** With Aurora and NATS in place, the pod processes are finally
stateless. The goal of P3 is to make every pod-internal piece of state
durable and to gate the singleton goroutines behind a Lease, so that
scaling out is purely a manifest change later.

**Work — what shipped**
- Job queue moved into Aurora. `internal/scheduler/Queue` is gone;
  `Backend.ClaimQueuedJob` (FOR UPDATE SKIP LOCKED) and `UnblockStage`
  replace it. Stage>0 jobs are saved as `JobStatusBlocked` and flipped
  to `queued` only when the prior stage succeeds.
- Runner heartbeats persisted via `Backend.TouchRunnerHeartbeat`. `Register`
  now writes RegisteredAt/LastHeartbeat/Online. Staleness is read-time
  TTL against `last_heartbeat`, the same answer on every replica.
- Post-receive idempotency via a `push_events` table keyed on
  `(repo_name, ref, new_sha)`. The gitserver edge filters duplicates
  before invoking the scheduler. Manual UI/CLI re-runs intentionally
  bypass.
- Leader election in `internal/leader`. `LocalElector` is always-leader
  for Tier-0 dev/tests; `LeaseElector` wraps client-go leaderelection
  against a `coordination.k8s.io/v1` Lease. RBAC updated.
- `cmd/github-at-home/main.go` gates `sched.Run` and `k8sClient.WatchJobs`
  (and the post-success hook trigger inside it) behind the elector's
  OnLead callback. gRPC, web UI, git HTTP/SSH, and SSE log fanout
  continue to run on every replica.

**Work — deferred, with reason**
- StatefulSet → Deployment, replicas=3. Deferred until P4. Scaling out
  requires a shared `ReadWriteMany` repos volume (EFS, since EBS is
  RWO) or a redesign that doesn't put bare repos on a pod-local volume.
  P4–P5 dismantle that volume entirely by moving repos to S3-backed
  Spokes nodes, so adding EFS now would be infra we'd then rip out.
  Code is already replica-safe; the manifest flip is one commit when
  the repos volume is gone.
- Sessions. No login flow exists yet (P6 introduces Okta). When sessions
  are added, default to cookie-signed; revisit PG-backed if revocation
  becomes a requirement.

**Exit gate (current)**
- All pod-internal state is in Aurora, NATS, or per-request scope.
  Verified by the audit referenced in the P3 commits.
- LocalElector covered by unit test; LeaseElector wraps client-go and
  is exercised in deploy.
- ClaimQueuedJob and RecordPushEvent multi-claimer races covered by
  Aurora integration tests against a real Postgres.

**Exit gate (deferred to P4)**
- 3 replicas in prod, rolling deploys with zero failed requests.
- Leader failover tested (kill leader pod, verify another takes over <30s).
- gRPC, web, SSE all serve from any replica.

---

## Phase 4 — Spokes single-node spike (S3 journal + blobs)

**Why before quorum.** Get the S3 journal/blob format right with one node
before adding replication. Recovery is the property we care most about; if
the format is wrong, everything built on it is wrong.

**Work**
- Define journal entry format (`{repo, ref, old_sha, new_sha, ts, primary_node, pack_blob_keys[]}`).
- Define blob store layout (`s3://.../packs/{sha[:2]}/{sha}.pack`, similar for
  loose objects if we keep them).
- On primary `receive-pack` success: write pack blob(s) to S3, append journal
  entry. Both async after client ack.
- Recovery tool: `github-at-home recover --repo X --to-node Y` replays journal
  + fetches blobs to reconstruct a fresh node.
- Test: kill the node's local repo, recover from S3, verify byte-identical
  refs and reachable objects.

**Exit gate**
- Recovery from S3 demonstrated on a non-trivial repo (>1k commits, >100
  refs).
- Journal format reviewed and frozen (or explicitly versioned).
- `git fsck` clean on a recovered repo.

---

## Phase 5 — Spokes quorum (W=2 / N=3)

**Why here.** Single-node Spokes is durable but not HA — losing the node
blocks pushes until recovery. Add 2 secondaries with primary-elected
replication.

**Work**
- Placement table in Aurora: `repos(id, primary_node, replica_nodes[])`.
- Per-repo primary election via PG advisory lock with TTL (~30s).
- Replication: primary fans out pack file + ref update to secondaries via
  NATS signal + direct pull. Ack at W=2.
- Router: web/gRPC/git pods look up placement and forward to right node.
- Failover: when primary dies, surviving secondaries re-elect; new primary
  resumes ack-at-W=2 (with N=2 temporarily).
- Migration: existing repos placed onto a starter pool of 3 nodes, journal
  bootstrapped from current state.

**Exit gate**
- Kill primary mid-push: client retry succeeds against new primary, no data
  loss.
- Kill 2 of 3 nodes: reads still served from the surviving node; writes
  blocked (correct behavior — quorum lost).
- Restore the killed nodes: they catch up from journal automatically.
- HA goal met. Document the failure modes (1 node down = degraded but writable;
  2 down = read-only).

---

## Phase 6 — Okta + HTTPS

**Why now.** Until Phase 5, the system is internal experimental. Once HA, it's
on the path to prod use; security baseline goes in before features expand the
attack surface.

**Work**
- Okta OIDC flow on web UI (`coreos/go-oidc`), session cookies, middleware
  guarding handlers.
- ALB + ACM for HTTPS termination (web :8080, git HTTP :3000).
- NLB for git SSH (:2222) — no termination needed, just L4.
- Per-user PATs for git over HTTPS (Okta-gated UI mints; basic-auth presents).
- SSH key self-service page (Okta-authed; key -> user mapping in `users`).

**Exit gate**
- All web routes require Okta login (except health check).
- Git over HTTPS rejects without valid PAT.
- Git over SSH rejects unknown keys.
- Cert renewal automated via ACM.

---

## Phase 7 — Git browse UI

**Why now.** Features start. Browse is the most self-contained feature and
unblocks PR diff views in Phase 8.

**Work**
- `internal/gitbrowse/` over `go-git`: branches, tags, tree, blob, commit log,
  diff between refs, compare view.
- Templates: `repo.html`, `tree.html`, `blob.html`, `commits.html`, `commit.html`,
  `compare.html`.
- Syntax highlighting via [chroma](https://github.com/alecthomas/chroma)
  (pure Go, no CGO).
- Routes scoped under `/{owner}/{repo}/...` matching GitHub URL shape so muscle
  memory transfers.

**Exit gate**
- Devs can browse any repo's tree, view files with highlighting, diff any two
  refs, view full commit history.
- Performance acceptable on the largest repo (define "acceptable" with a
  measurement, not a feeling).

---

## Phase 8 — PRs + comments + reviews

**Why now.** All foundations in place. PR schema lands directly in Aurora.

**Work**
- Schema in Aurora: `prs`, `pr_comments`, `pr_reviews`, `pr_events`. See
  architecture doc for column sketches.
- **Comment anchoring: option 1** (`(file, line, commit_sha)`, mark outdated
  when line moves). Schema designed so option 3 (patience-diff stable) is
  reachable later.
- Merge engine: go-git fast-forward + three-way merge. Surface conflicts in
  UI; resolution is CLI-side for v1.
- Wire merge into existing scheduler: `pull_request` and `pull_request_target`
  events trigger workflow runs.
- Templates: PR list, PR detail (conversation tab + files-changed tab),
  inline comment threads.

**Exit gate**
- Devs can open PR, leave inline + general comments, request review, approve,
  merge. CI runs trigger on PR events.
- Force-push outdates affected comments (does not delete them).

---

## Phase 9 — Cold-pull recovery + operational hardening

**Why last.** This is the recovery path, not the hot path. We tested recovery
in Phase 4, but cold-pull during a live AZ failure (no placement nodes
available) is a different scenario.

**Work**
- Router: on placement-miss (all 3 placement nodes unhealthy), pull repo from
  S3 onto a fresh cold node and serve.
- Operational runbooks: AZ failure, primary loss, full-cluster restore from
  S3 (DR drill).
- `git gc` coordination: scheduled, primary-only, replicates new pack files
  to secondaries before deleting old.
- Force-push GC policy: archive forever vs. prune unreachable after N days.
  Pick a default; expose per-repo override.
- Capacity planning: what does adding the 11th git node look like? Document
  the rebalance procedure.

**Exit gate**
- DR drill: full cluster wipe, restore from S3, all repos accessible. Time
  recorded.
- AZ failure simulation: zone yanked, traffic shifts, no errors visible to
  devs.
- Runbooks linked from on-call rotation.

---

## What's not on this list

- **Notifications, webhooks delivery, audit log surfacing.** All can ride on
  the NATS bus from Phase 2 onward; pick them up opportunistically.
- **OpenSearch for full-text search.** Defer until PG `tsvector` is measurably
  insufficient.
- **Multi-region.** Out of scope.

---

## Future schema migrations (post-launch reference)

Once 200 devs depend on the system, schema changes can't take downtime. The
pattern below is the playbook — record here so we don't reinvent it under
pressure.

### Expand-contract via migration mode flag

Driven by a row in Aurora itself, watched by all pods:

```sql
CREATE TABLE migration_state (
  component TEXT PRIMARY KEY,
  mode TEXT NOT NULL  -- old_only | dual_write_old_read |
                      -- dual_write_new_read | new_only
);
```

Six steps, each independently reversible (until the last):

1. **Ship the seam.** New schema/store deployed alongside old. Mode = `old_only`.
   Pure refactor — no runtime change.
2. **Backfill.** One-shot copy from old → new. Idempotent. Old still serves all
   traffic. Re-runnable.
3. **`dual_write_old_read`.** Mutations write old first, then new. Old failure
   = real error; new failure = warning + reconciler picks it up. Reads come
   from old. Periodic reconciler scans for drift.
4. **`dual_write_new_read` with shadow comparison.** Reads come from new. A
   sampled fraction (1% → 100% over days) also reads from old and diffs.
   Mismatches are a metric watched for ~1 week with zero anomalies before
   moving on. **This is where bugs surface cheaply.**
5. **`new_only`.** Stop writing old. New is sole source of truth. Old becomes
   frozen as a rollback option.
6. **Contract.** PR removes old code path. Point of no return.

### Sharp edges

- **Always write old-first, then new** during step 3. Crashes leave old as
  authoritative; reconciler trivially fixes the gap.
- **Single-flight reconciler** (PG advisory lock) so multiple replicas don't
  fight.
- **High-write tables** (heartbeats, log indexes): consider async dual-write to
  avoid doubling hot-path latency.
- **Skip dual-write for data that's moving to S3 anyway** — don't migrate
  data twice.
- **Step 4 soak window is the deliverable.** Resist pressure to shorten it.
  The whole strategy depends on shadow-read divergence being detectable
  before it matters.

### Rollback at each step

| At step | Action | Time |
|---|---|---|
| 1 | Redeploy without seam | minutes |
| 2 | None (new path is dark) | 0 |
| 3 | `UPDATE migration_state SET mode='old_only'` | seconds |
| 4 | `UPDATE migration_state SET mode='dual_write_old_read'` | seconds |
| 5 | Set back to step-4 mode; reconcile old from new before serving reads | minutes |
| 6 | Revert PR | hours |
