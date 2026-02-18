package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PlanResult holds the planned stages and associated workflow metadata.
type PlanResult struct {
	Stages       []Stage
	WorkflowYAML map[string][]byte    // filename -> raw YAML
	Workflows    map[string]*Workflow  // filename -> parsed workflow
}

// Stage groups jobs that can run in parallel (same dependency depth).
type Stage struct {
	Jobs []PlannedJob
}

// PlannedJob is a single job selected for execution.
type PlannedJob struct {
	WorkflowFile string
	JobID        string
	Job          *Job
	Labels       []string // from runs-on
}

// PlanEvent determines which workflows trigger for the given event and
// returns jobs ordered by dependency (needs:) into stages.
func PlanEvent(workflows map[string]*Workflow, eventName string) (*PlanResult, error) {
	result := &PlanResult{
		WorkflowYAML: make(map[string][]byte),
		Workflows:    make(map[string]*Workflow),
	}

	// Collect all jobs from matching workflows
	var allJobs []PlannedJob
	for filename, w := range workflows {
		if !workflowTriggeredBy(w, eventName) {
			continue
		}
		result.Workflows[filename] = w
		for jobID, job := range w.Jobs {
			allJobs = append(allJobs, PlannedJob{
				WorkflowFile: filename,
				JobID:        jobID,
				Job:          job,
				Labels:       []string(job.RunsOn),
			})
		}
	}

	if len(allJobs) == 0 {
		return result, nil
	}

	// Topological sort by needs: dependencies
	stages, err := topoSort(allJobs)
	if err != nil {
		return nil, err
	}
	result.Stages = stages

	return result, nil
}

// PlanEventFromDir combines ParseWorkflowDir + PlanEvent.
func PlanEventFromDir(workflowDir, eventName string) (*PlanResult, error) {
	workflows, err := ParseWorkflowDir(workflowDir)
	if err != nil {
		return nil, err
	}

	result, err := PlanEvent(workflows, eventName)
	if err != nil {
		return nil, err
	}

	// Collect raw YAML for triggered workflows
	for filename := range result.Workflows {
		data, readErr := readFileBytes(filepath.Join(workflowDir, filename))
		if readErr != nil {
			return nil, readErr
		}
		result.WorkflowYAML[filename] = data
	}

	return result, nil
}

// PlanEventFromBareRepo combines ParseWorkflowsFromBareRepo + PlanEvent.
func PlanEventFromBareRepo(bareRepoPath, eventName string, workflowFilter []string) (*PlanResult, error) {
	workflows, err := ParseWorkflowsFromBareRepo(bareRepoPath)
	if err != nil {
		return nil, err
	}

	// Apply workflow filter if specified
	if len(workflowFilter) > 0 {
		filterSet := make(map[string]bool, len(workflowFilter))
		for _, f := range workflowFilter {
			filterSet[f] = true
		}
		for name := range workflows {
			if !filterSet[name] {
				delete(workflows, name)
			}
		}
	}

	result, err := PlanEvent(workflows, eventName)
	if err != nil {
		return nil, err
	}

	// Collect raw YAML from bare repo
	var fileNames []string
	for name := range result.Workflows {
		fileNames = append(fileNames, name)
	}
	if len(fileNames) > 0 {
		yamlData, err := CollectWorkflowYAMLFromBareRepo(bareRepoPath, fileNames)
		if err != nil {
			return nil, err
		}
		result.WorkflowYAML = yamlData
	}

	return result, nil
}

// PlanJob plans a specific job from the workflows.
func PlanJob(workflows map[string]*Workflow, jobID string) (*PlanResult, error) {
	result := &PlanResult{
		WorkflowYAML: make(map[string][]byte),
		Workflows:    make(map[string]*Workflow),
	}

	for filename, w := range workflows {
		if job, ok := w.Jobs[jobID]; ok {
			result.Workflows[filename] = w
			result.Stages = []Stage{{
				Jobs: []PlannedJob{{
					WorkflowFile: filename,
					JobID:        jobID,
					Job:          job,
					Labels:       []string(job.RunsOn),
				}},
			}}
			return result, nil
		}
	}

	return nil, fmt.Errorf("job %q not found in any workflow", jobID)
}

// workflowTriggeredBy checks if a workflow triggers on the given event name.
func workflowTriggeredBy(w *Workflow, eventName string) bool {
	switch eventName {
	case "push":
		return w.On.Push != nil
	case "pull_request":
		return w.On.PullRequest != nil
	case "workflow_dispatch":
		return w.On.WorkflowDispatch != nil
	case "schedule":
		return len(w.On.Schedule) > 0
	}

	// Check raw events for any other event types
	for _, e := range w.On.RawEvents {
		if e == eventName {
			return true
		}
	}

	return false
}

// MatchesPushFilter checks if a push event matches the trigger's branch/tag filters.
func MatchesPushFilter(trigger *PushTrigger, ref string) bool {
	if trigger == nil {
		return false
	}

	// No filters means match everything
	if len(trigger.Branches) == 0 && len(trigger.Tags) == 0 &&
		len(trigger.BranchesIgnore) == 0 && len(trigger.TagsIgnore) == 0 {
		return true
	}

	branch := ""
	tag := ""
	if strings.HasPrefix(ref, "refs/heads/") {
		branch = strings.TrimPrefix(ref, "refs/heads/")
	} else if strings.HasPrefix(ref, "refs/tags/") {
		tag = strings.TrimPrefix(ref, "refs/tags/")
	}

	if branch != "" {
		if len(trigger.BranchesIgnore) > 0 && matchesAny(branch, trigger.BranchesIgnore) {
			return false
		}
		if len(trigger.Branches) > 0 {
			return matchesAny(branch, trigger.Branches)
		}
		return true
	}

	if tag != "" {
		if len(trigger.TagsIgnore) > 0 && matchesAny(tag, trigger.TagsIgnore) {
			return false
		}
		if len(trigger.Tags) > 0 {
			return matchesAny(tag, trigger.Tags)
		}
		return true
	}

	return true
}

// matchesAny checks if a value matches any of the patterns (supports * glob).
func matchesAny(value string, patterns []string) bool {
	for _, pattern := range patterns {
		if matchGlob(pattern, value) {
			return true
		}
	}
	return false
}

// matchGlob implements simple glob matching (* matches any sequence).
func matchGlob(pattern, value string) bool {
	if pattern == "*" || pattern == "**" {
		return true
	}
	// Simple prefix/suffix glob
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(value, pattern[:len(pattern)-1])
	}
	if strings.HasPrefix(pattern, "*") {
		return strings.HasSuffix(value, pattern[1:])
	}
	return pattern == value
}

// topoSort performs topological sort on jobs by their needs: dependencies.
func topoSort(jobs []PlannedJob) ([]Stage, error) {
	// Build job lookup and dependency graph
	jobMap := make(map[string]PlannedJob)
	for _, j := range jobs {
		jobMap[j.JobID] = j
	}

	// Calculate in-degree for each job
	inDegree := make(map[string]int)
	dependents := make(map[string][]string) // jobID -> jobs that depend on it

	for _, j := range jobs {
		if _, ok := inDegree[j.JobID]; !ok {
			inDegree[j.JobID] = 0
		}
		for _, dep := range j.Job.Needs {
			inDegree[j.JobID]++
			dependents[dep] = append(dependents[dep], j.JobID)
		}
	}

	// BFS by layers (stages)
	var stages []Stage
	processed := make(map[string]bool)

	for len(processed) < len(jobs) {
		// Find all jobs with in-degree 0 that haven't been processed
		var ready []PlannedJob
		for _, j := range jobs {
			if !processed[j.JobID] && inDegree[j.JobID] == 0 {
				ready = append(ready, j)
			}
		}

		if len(ready) == 0 {
			// Cycle detected
			var remaining []string
			for _, j := range jobs {
				if !processed[j.JobID] {
					remaining = append(remaining, j.JobID)
				}
			}
			return nil, fmt.Errorf("circular dependency detected among jobs: %v", remaining)
		}

		stage := Stage{Jobs: ready}
		stages = append(stages, stage)

		for _, j := range ready {
			processed[j.JobID] = true
			for _, dep := range dependents[j.JobID] {
				inDegree[dep]--
			}
		}
	}

	return stages, nil
}

func readFileBytes(path string) ([]byte, error) {
	return os.ReadFile(path)
}
