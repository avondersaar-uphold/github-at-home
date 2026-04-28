package bus

import (
	"context"
	"encoding/json"
	"time"
)

// PushEvent is published on SubjectEventsPush after the workflow planner
// accepts a post-receive event. Durable: late consumers (audit, webhooks,
// metrics) may replay from the JetStream stream.
//
// Field set is intentionally narrow — the original push event JSON lives in
// the store under each Job's EventJSON. Subscribers that need the full
// payload can fetch it; subscribers that just want to react to "a push
// happened" stay decoupled from the GitHub event schema.
type PushEvent struct {
	RunID     string    `json:"run_id"`
	Repo      string    `json:"repo"`
	EventName string    `json:"event_name"`
	Ref       string    `json:"ref"`
	SHA       string    `json:"sha"`
	JobIDs    []string  `json:"job_ids"`
	Timestamp time.Time `json:"timestamp"`
}

// WorkflowEvent is published on WorkflowEventSubject(kind) at job lifecycle
// transitions. Kind ∈ {queued, started, finished}. Finished events set Status
// to the terminal store.JobStatus string.
type WorkflowEvent struct {
	Kind         string    `json:"kind"`
	RunID        string    `json:"run_id"`
	JobID        string    `json:"job_id"`
	WorkflowName string    `json:"workflow_name"`
	JobName      string    `json:"job_name"`
	Status       string    `json:"status,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
}

// PublishPushEvent durably publishes a PushEvent. Errors are returned for the
// caller to log; this function does not log itself so it can be used from
// scheduler tests without pulling logrus in.
func PublishPushEvent(ctx context.Context, b Bus, e PushEvent) error {
	if b == nil {
		return nil
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return b.PublishDurable(ctx, SubjectEventsPush, data)
}

// PublishWorkflowEvent durably publishes a WorkflowEvent under
// events.workflow.<kind>.
func PublishWorkflowEvent(ctx context.Context, b Bus, e WorkflowEvent) error {
	if b == nil {
		return nil
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return b.PublishDurable(ctx, WorkflowEventSubject(e.Kind), data)
}
