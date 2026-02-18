package workflow

// Workflow represents a parsed GitHub Actions workflow file.
type Workflow struct {
	Name     string            `yaml:"name"`
	On       Trigger           `yaml:"-"` // custom unmarshal
	Env      map[string]string `yaml:"env"`
	Jobs     map[string]*Job   `yaml:"jobs"`
	Defaults *Defaults         `yaml:"defaults"`

	// File is the filename this workflow was loaded from (e.g., "ci.yml").
	File string `yaml:"-"`
}

// Defaults holds default settings for all jobs in the workflow.
type Defaults struct {
	Run *DefaultsRun `yaml:"run"`
}

// DefaultsRun holds default run settings.
type DefaultsRun struct {
	Shell      string `yaml:"shell"`
	WorkingDir string `yaml:"working-directory"`
}

// Trigger describes what events trigger a workflow.
type Trigger struct {
	Push             *PushTrigger             `yaml:"push"`
	PullRequest      *PullRequestTrigger      `yaml:"pull_request"`
	WorkflowDispatch *WorkflowDispatchTrigger `yaml:"workflow_dispatch"`
	Schedule         []CronTrigger            `yaml:"schedule"`
	// Raw event names for simple triggers like "on: push" or "on: [push, pull_request]"
	RawEvents []string `yaml:"-"`
}

// PushTrigger filters push events by branch, tag, or path.
type PushTrigger struct {
	Branches       []string `yaml:"branches"`
	BranchesIgnore []string `yaml:"branches-ignore"`
	Tags           []string `yaml:"tags"`
	TagsIgnore     []string `yaml:"tags-ignore"`
	Paths          []string `yaml:"paths"`
	PathsIgnore    []string `yaml:"paths-ignore"`
}

// PullRequestTrigger filters pull_request events.
type PullRequestTrigger struct {
	Branches       []string `yaml:"branches"`
	BranchesIgnore []string `yaml:"branches-ignore"`
	Types          []string `yaml:"types"`
	Paths          []string `yaml:"paths"`
	PathsIgnore    []string `yaml:"paths-ignore"`
}

// WorkflowDispatchTrigger allows manual dispatch with optional inputs.
type WorkflowDispatchTrigger struct {
	Inputs map[string]DispatchInput `yaml:"inputs"`
}

// DispatchInput defines an input for workflow_dispatch.
type DispatchInput struct {
	Description string `yaml:"description"`
	Required    bool   `yaml:"required"`
	Default     string `yaml:"default"`
	Type        string `yaml:"type"` // string, boolean, choice, environment
}

// CronTrigger defines a schedule trigger.
type CronTrigger struct {
	Cron string `yaml:"cron"`
}

// Job represents a single job in a workflow.
type Job struct {
	Name           string                `yaml:"name"`
	RunsOn         RunsOn                `yaml:"-"` // custom unmarshal
	Needs          Needs                 `yaml:"-"` // custom unmarshal
	If             string                `yaml:"if"`
	Env            map[string]string     `yaml:"env"`
	Steps          []Step                `yaml:"steps"`
	Strategy       *Strategy             `yaml:"strategy"`
	Container      *Container            `yaml:"container"`
	Services       map[string]*Container `yaml:"services"`
	TimeoutMinutes int                   `yaml:"timeout-minutes"`
	ContinueOnErr  bool                  `yaml:"continue-on-error"`
	Outputs        map[string]string     `yaml:"outputs"`

	// ID is the job's key in the jobs map (set during parsing).
	ID string `yaml:"-"`
}

// RunsOn holds the labels that specify what runner to use.
// Supports both string and list forms in YAML.
type RunsOn []string

// Needs holds job dependency names.
// Supports both string and list forms in YAML.
type Needs []string

// Step represents a single step in a job.
type Step struct {
	ID               string            `yaml:"id"`
	Name             string            `yaml:"name"`
	If               string            `yaml:"if"`
	Uses             string            `yaml:"uses"`
	Run              string            `yaml:"run"`
	With             map[string]string `yaml:"with"`
	Env              map[string]string `yaml:"env"`
	Shell            string            `yaml:"shell"`
	WorkingDirectory string            `yaml:"working-directory"`
	ContinueOnErr    bool              `yaml:"continue-on-error"`
	TimeoutMinutes   int               `yaml:"timeout-minutes"`
}

// Strategy defines a matrix strategy for a job.
type Strategy struct {
	Matrix      MatrixDef `yaml:"matrix"`
	FailFast    *bool     `yaml:"fail-fast"`
	MaxParallel *int      `yaml:"max-parallel"`
}

// MatrixDef holds the matrix configuration. The map values can be
// []interface{} for user-defined axes. Include/exclude are special keys.
type MatrixDef struct {
	Axes    map[string][]interface{} `yaml:"-"`
	Include []map[string]interface{} `yaml:"-"`
	Exclude []map[string]interface{} `yaml:"-"`
}

// Container specifies a Docker container for a job or service.
type Container struct {
	Image       string            `yaml:"image"`
	Env         map[string]string `yaml:"env"`
	Ports       []string          `yaml:"ports"`
	Volumes     []string          `yaml:"volumes"`
	Options     string            `yaml:"options"`
	Credentials *Credentials      `yaml:"credentials"`
}

// Credentials for a container registry.
type Credentials struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}
