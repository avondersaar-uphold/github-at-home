package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"gopkg.in/yaml.v3"
)

// ParseWorkflow parses a single .github/workflows/*.yml file.
func ParseWorkflow(data []byte) (*Workflow, error) {
	// First pass: unmarshal the raw YAML to handle the "on" field specially.
	var raw rawWorkflow
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse workflow YAML: %w", err)
	}

	w := &Workflow{
		Name:     raw.Name,
		Env:      raw.Env,
		Defaults: raw.Defaults,
	}

	// Parse trigger
	trigger, err := parseTrigger(raw.On)
	if err != nil {
		return nil, fmt.Errorf("parse trigger: %w", err)
	}
	w.On = trigger

	// Parse jobs
	w.Jobs = make(map[string]*Job)
	for id, rawJob := range raw.Jobs {
		job, err := parseJob(rawJob)
		if err != nil {
			return nil, fmt.Errorf("parse job %q: %w", id, err)
		}
		job.ID = id
		w.Jobs[id] = job
	}

	return w, nil
}

// ParseWorkflowDir reads all .yml/.yaml files from a directory.
func ParseWorkflowDir(dir string) (map[string]*Workflow, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read workflow dir: %w", err)
	}

	workflows := make(map[string]*Workflow)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		w, err := ParseWorkflow(data)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		w.File = name
		workflows[name] = w
	}

	return workflows, nil
}

// ParseWorkflowsFromBareRepo extracts and parses workflows from a bare git repo's HEAD.
// Uses go-git to read .github/workflows/ from the commit tree (no working directory needed).
func ParseWorkflowsFromBareRepo(bareRepoPath string) (map[string]*Workflow, error) {
	return ParseWorkflowsFromBareRepoRef(bareRepoPath, "")
}

// ParseWorkflowsFromBareRepoRef extracts workflows from a specific ref in a bare repo.
// If ref is empty, HEAD is used.
func ParseWorkflowsFromBareRepoRef(bareRepoPath, ref string) (map[string]*Workflow, error) {
	repo, err := git.PlainOpen(bareRepoPath)
	if err != nil {
		return nil, fmt.Errorf("open bare repo: %w", err)
	}

	var hash plumbing.Hash
	if ref == "" {
		head, err := repo.Head()
		if err != nil {
			return nil, fmt.Errorf("get HEAD: %w", err)
		}
		hash = head.Hash()
	} else {
		resolved, err := repo.ResolveRevision(plumbing.Revision(ref))
		if err != nil {
			return nil, fmt.Errorf("resolve ref %q: %w", ref, err)
		}
		hash = *resolved
	}

	commit, err := repo.CommitObject(hash)
	if err != nil {
		return nil, fmt.Errorf("get commit: %w", err)
	}

	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}

	// Navigate to .github/workflows/
	workflowTree, err := tree.Tree(".github/workflows")
	if err != nil {
		// No workflows directory — not an error, just no workflows
		return make(map[string]*Workflow), nil
	}

	workflows := make(map[string]*Workflow)
	for _, entry := range workflowTree.Entries {
		name := entry.Name
		if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		file, err := workflowTree.File(name)
		if err != nil {
			return nil, fmt.Errorf("read %s from tree: %w", name, err)
		}
		contents, err := file.Contents()
		if err != nil {
			return nil, fmt.Errorf("read contents of %s: %w", name, err)
		}
		w, err := ParseWorkflow([]byte(contents))
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		w.File = name
		workflows[name] = w
	}

	return workflows, nil
}

// rawWorkflow is used for initial YAML unmarshaling before custom processing.
type rawWorkflow struct {
	Name     string                  `yaml:"name"`
	On       yaml.Node               `yaml:"on"`
	Env      map[string]string       `yaml:"env"`
	Jobs     map[string]yaml.Node    `yaml:"jobs"`
	Defaults *Defaults               `yaml:"defaults"`
}

// parseTrigger handles the multiple formats of the "on:" field.
func parseTrigger(node yaml.Node) (Trigger, error) {
	var t Trigger

	switch node.Kind {
	case yaml.ScalarNode:
		// on: push
		t.RawEvents = []string{node.Value}
		applyRawEvents(&t)
	case yaml.SequenceNode:
		// on: [push, pull_request]
		var events []string
		if err := node.Decode(&events); err != nil {
			return t, fmt.Errorf("decode event list: %w", err)
		}
		t.RawEvents = events
		applyRawEvents(&t)
	case yaml.MappingNode:
		// on:
		//   push:
		//     branches: [main]
		if err := node.Decode(&t); err != nil {
			return t, fmt.Errorf("decode trigger map: %w", err)
		}
	case 0:
		// Empty node — no triggers
	default:
		return t, fmt.Errorf("unexpected trigger format (kind %d)", node.Kind)
	}

	return t, nil
}

// applyRawEvents creates empty trigger structs for raw event names.
func applyRawEvents(t *Trigger) {
	for _, event := range t.RawEvents {
		switch event {
		case "push":
			if t.Push == nil {
				t.Push = &PushTrigger{}
			}
		case "pull_request":
			if t.PullRequest == nil {
				t.PullRequest = &PullRequestTrigger{}
			}
		case "workflow_dispatch":
			if t.WorkflowDispatch == nil {
				t.WorkflowDispatch = &WorkflowDispatchTrigger{}
			}
		}
	}
}

// parseJob handles custom unmarshaling of a job node.
func parseJob(node yaml.Node) (*Job, error) {
	// First decode the standard fields
	var job Job
	if err := node.Decode(&job); err != nil {
		return nil, err
	}

	// Now handle runs-on and needs which can be string or list
	var raw struct {
		RunsOn yaml.Node `yaml:"runs-on"`
		Needs  yaml.Node `yaml:"needs"`
	}
	if err := node.Decode(&raw); err != nil {
		return nil, err
	}

	if raw.RunsOn.Kind == yaml.ScalarNode {
		job.RunsOn = RunsOn{raw.RunsOn.Value}
	} else if raw.RunsOn.Kind == yaml.SequenceNode {
		var labels []string
		if err := raw.RunsOn.Decode(&labels); err != nil {
			return nil, fmt.Errorf("decode runs-on: %w", err)
		}
		job.RunsOn = RunsOn(labels)
	}

	if raw.Needs.Kind == yaml.ScalarNode {
		job.Needs = Needs{raw.Needs.Value}
	} else if raw.Needs.Kind == yaml.SequenceNode {
		var needs []string
		if err := raw.Needs.Decode(&needs); err != nil {
			return nil, fmt.Errorf("decode needs: %w", err)
		}
		job.Needs = Needs(needs)
	}

	// Handle matrix custom unmarshaling
	if job.Strategy != nil {
		var stratRaw struct {
			Matrix yaml.Node `yaml:"matrix"`
		}
		var strategyNode struct {
			Strategy yaml.Node `yaml:"strategy"`
		}
		if err := node.Decode(&strategyNode); err == nil && strategyNode.Strategy.Kind != 0 {
			if err := strategyNode.Strategy.Decode(&stratRaw); err == nil && stratRaw.Matrix.Kind == yaml.MappingNode {
				job.Strategy.Matrix = parseMatrixDef(stratRaw.Matrix)
			}
		}
	}

	return &job, nil
}

// parseMatrixDef handles the matrix definition which has special keys (include/exclude)
// mixed with arbitrary axes.
func parseMatrixDef(node yaml.Node) MatrixDef {
	def := MatrixDef{
		Axes: make(map[string][]interface{}),
	}

	if node.Kind != yaml.MappingNode {
		return def
	}

	for i := 0; i < len(node.Content)-1; i += 2 {
		key := node.Content[i].Value
		val := node.Content[i+1]

		switch key {
		case "include":
			var include []map[string]interface{}
			if err := val.Decode(&include); err == nil {
				def.Include = include
			}
		case "exclude":
			var exclude []map[string]interface{}
			if err := val.Decode(&exclude); err == nil {
				def.Exclude = exclude
			}
		default:
			var values []interface{}
			if err := val.Decode(&values); err == nil {
				def.Axes[key] = values
			}
		}
	}

	return def
}

// CollectWorkflowYAMLDir reads raw YAML bytes for workflow files referenced in a plan.
func CollectWorkflowYAMLDir(dir string, fileNames []string) (map[string][]byte, error) {
	result := make(map[string][]byte)
	for _, name := range fileNames {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read workflow %q: %w", name, err)
		}
		result[name] = data
	}
	return result, nil
}

// CollectWorkflowYAMLFromBareRepo reads raw YAML bytes from a bare repo's HEAD.
func CollectWorkflowYAMLFromBareRepo(bareRepoPath string, fileNames []string) (map[string][]byte, error) {
	repo, err := git.PlainOpen(bareRepoPath)
	if err != nil {
		return nil, fmt.Errorf("open bare repo: %w", err)
	}

	head, err := repo.Head()
	if err != nil {
		return nil, fmt.Errorf("get HEAD: %w", err)
	}

	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, fmt.Errorf("get commit: %w", err)
	}

	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}

	workflowTree, err := tree.Tree(".github/workflows")
	if err != nil {
		return nil, fmt.Errorf("no .github/workflows in repo: %w", err)
	}

	result := make(map[string][]byte)
	for _, name := range fileNames {
		file, err := workflowTree.File(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		contents, err := file.Contents()
		if err != nil {
			return nil, fmt.Errorf("read contents of %s: %w", name, err)
		}
		result[name] = []byte(contents)
	}

	return result, nil
}
