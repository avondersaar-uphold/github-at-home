package store

import "time"

type JobStatus string

const (
	JobStatusQueued          JobStatus = "queued"
	JobStatusBlocked         JobStatus = "blocked"
	JobStatusAssigned        JobStatus = "assigned"
	JobStatusRunning         JobStatus = "running"
	JobStatusSuccess         JobStatus = "success"
	JobStatusFailure         JobStatus = "failure"
	JobStatusCancelled       JobStatus = "cancelled"
	JobStatusError           JobStatus = "error"
	JobStatusPendingApproval JobStatus = "pending_approval"
)

func (s JobStatus) IsTerminal() bool {
	return s == JobStatusSuccess || s == JobStatusFailure || s == JobStatusCancelled || s == JobStatusError
}

type Job struct {
	ID            string            `json:"id"`
	WorkflowName  string            `json:"workflow_name"`
	WorkflowFile  string            `json:"workflow_file"`
	JobName       string            `json:"job_name"`
	TargetJobID   string            `json:"target_job_id"`
	Status        JobStatus         `json:"status"`
	RunnerID      string            `json:"runner_id,omitempty"`
	RepoPath      string            `json:"repo_path"`
	GitRef        string            `json:"git_ref"`
	GitSHA        string            `json:"git_sha"`
	EventName     string            `json:"event_name"`
	WorkflowYAML  []byte            `json:"workflow_yaml"`
	EventJSON     []byte            `json:"event_json"`
	Secrets       map[string]string `json:"secrets,omitempty"`
	Vars          map[string]string `json:"vars,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Platforms     map[string]string `json:"platforms,omitempty"`
	Labels        []string          `json:"labels"`
	DefaultBranch string            `json:"default_branch"`
	CloneURL      string            `json:"clone_url,omitempty"`
	Outputs       map[string]string `json:"outputs,omitempty"`
	ErrorMessage  string            `json:"error_message,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	StartedAt     time.Time         `json:"started_at,omitempty"`
	CompletedAt   time.Time         `json:"completed_at,omitempty"`
	StageIndex    int               `json:"stage_index"`
	RunID         string            `json:"run_id"`
}

type RunnerInfo struct {
	ID            string    `json:"id"`
	Labels        []string  `json:"labels"`
	MaxConcurrent int       `json:"max_concurrent"`
	ActiveJobs    []string  `json:"active_jobs"`
	Hostname      string    `json:"hostname"`
	OS            string    `json:"os"`
	Arch          string    `json:"arch"`
	RegisteredAt  time.Time `json:"registered_at"`
	LastHeartbeat time.Time `json:"last_heartbeat"`
	Online        bool      `json:"online"`
}

type LogEntry struct {
	JobID      string    `json:"job_id"`
	StepID     string    `json:"step_id"`
	LineNumber int64     `json:"line_number"`
	Timestamp  time.Time `json:"timestamp"`
	Message    string    `json:"message"`
	Level      string    `json:"level"`
}

type RepoRecord struct {
	Name              string    `json:"name"`
	DefaultBranch     string    `json:"default_branch"`
	TriggerAuto       bool      `json:"trigger_auto"`
	WorkflowFilter    []string  `json:"workflow_filter,omitempty"`
	ApprovalWorkflows []string  `json:"approval_workflows,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

type K8sJobRecord struct {
	JobID     string    `json:"job_id"`
	K8sName   string    `json:"k8s_name"`
	Namespace string    `json:"namespace"`
	CreatedAt time.Time `json:"created_at"`
	Phase     string    `json:"phase"` // Pending, Running, Succeeded, Failed
}

type RunRecord struct {
	ID          string    `json:"id"`
	RepoName    string    `json:"repo_name"`
	Branch      string    `json:"branch"`
	SHA         string    `json:"sha"`
	JobIDs      []string  `json:"job_ids"`
	Status      string    `json:"status"` // pending, running, success, failure, hooks_running, hooks_complete, hooks_failed
	CreatedAt   time.Time `json:"created_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

type User struct {
	Name      string    `json:"name"`
	SSHKeys   []SSHKey  `json:"ssh_keys"`
	CreatedAt time.Time `json:"created_at"`
}

type SSHKey struct {
	Name        string    `json:"name"`
	PublicKey   string    `json:"public_key"`
	Fingerprint string   `json:"fingerprint"`
	AddedAt     time.Time `json:"added_at"`
}
