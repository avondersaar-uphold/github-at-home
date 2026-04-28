package bus

// Subject layout for github-at-home. Centralized so producers and consumers
// can't drift, and so the topology is auditable in one file.
//
//   logs.<jobID>                  — agent log stream, fan-out to SSE subscribers.
//                                   Ephemeral; not durable. Persistent storage
//                                   is the store (AppendLog).
//
//   events.push                   — post-receive events. Durable JetStream
//                                   stream; consumers may include audit,
//                                   webhooks, metrics.
//
//   events.workflow.<kind>        — workflow lifecycle. kind ∈ {queued, started,
//                                   finished}. Durable.
//
//   git.replication.<repoID>      — primary→secondary replication signals.
//                                   Used by Phase 5 (Spokes quorum); subject
//                                   reserved here so Phase 2 deployment lays
//                                   the JetStream config before consumers exist.

const (
	// SubjectEventsPush is the post-receive event subject. Durable.
	SubjectEventsPush = "events.push"

	// SubjectEventsWorkflow is the wildcard pattern for workflow lifecycle
	// events; format the concrete subject with WorkflowEventSubject.
	SubjectEventsWorkflow = "events.workflow.>"

	// JetStream stream names. One stream per logical event family so retention
	// and limits can diverge later.
	StreamEvents = "EVENTS"
)

// Workflow event kinds. String constants kept here so the producer side can't
// emit a kind the consumer doesn't expect.
const (
	WorkflowKindQueued   = "queued"
	WorkflowKindStarted  = "started"
	WorkflowKindFinished = "finished"
)

// LogSubject returns the per-job log subject. Job IDs are UUIDs, which are
// valid NATS subject tokens (no `.`, `*`, `>`, or whitespace).
func LogSubject(jobID string) string { return "logs." + jobID }

// WorkflowEventSubject returns the concrete subject for a lifecycle kind.
// Use the WorkflowKind* constants; passing an unknown kind is allowed but
// future consumers may ignore it.
func WorkflowEventSubject(kind string) string { return "events.workflow." + kind }

// GitReplicationSubject returns the per-repo replication signal subject.
// Reserved for Phase 5; no producer in Phase 2.
func GitReplicationSubject(repoID string) string { return "git.replication." + repoID }
