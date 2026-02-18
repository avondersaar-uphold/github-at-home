package workflow

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	log "github.com/sirupsen/logrus"
)

// LogFunc is called to report step output.
type LogFunc func(stepID, message string)

// Executor runs the steps of a single job.
type Executor struct {
	ctx      context.Context
	job      *Job
	defaults *Defaults // workflow-level defaults
	workDir  string
	context  *Context
	cacheDir string
	logFunc  LogFunc
}

// NewExecutor creates a new step executor for a job.
func NewExecutor(ctx context.Context, job *Job, workDir string, exprCtx *Context, logFunc LogFunc) *Executor {
	cacheDir := filepath.Join(workDir, ".actions-cache")
	return &Executor{
		ctx:      ctx,
		job:      job,
		workDir:  workDir,
		context:  exprCtx,
		cacheDir: cacheDir,
		logFunc:  logFunc,
	}
}

// SetDefaults sets workflow-level defaults on the executor.
func (e *Executor) SetDefaults(d *Defaults) {
	e.defaults = d
}

// Run executes all steps in order, respecting if: conditions.
func (e *Executor) Run() error {
	if e.context.Steps == nil {
		e.context.Steps = make(map[string]StepResult)
	}

	for i, step := range e.job.Steps {
		stepID := step.ID
		if stepID == "" {
			stepID = fmt.Sprintf("step_%d", i)
		}

		stepName := step.Name
		if stepName == "" {
			if step.Run != "" {
				lines := strings.SplitN(step.Run, "\n", 2)
				stepName = lines[0]
				if len(stepName) > 60 {
					stepName = stepName[:60] + "..."
				}
			} else if step.Uses != "" {
				stepName = step.Uses
			} else {
				stepName = stepID
			}
		}

		// Evaluate step name
		if evaluated, err := e.context.Evaluate(stepName); err == nil {
			stepName = evaluated
		}

		e.log(stepID, fmt.Sprintf("=== Step: %s ===", stepName))

		// Check if: condition
		if step.If != "" {
			shouldRun, err := e.context.EvaluateCondition(step.If)
			if err != nil {
				e.log(stepID, fmt.Sprintf("Warning: failed to evaluate if condition %q: %v", step.If, err))
			} else if !shouldRun {
				e.log(stepID, "Skipped (condition not met)")
				e.context.Steps[stepID] = StepResult{
					Outcome:    "skipped",
					Conclusion: "skipped",
					Outputs:    make(map[string]string),
				}
				continue
			}
		}

		var err error
		var outputs map[string]string

		if step.Run != "" {
			outputs, err = e.runShellStep(stepID, step)
		} else if step.Uses != "" {
			outputs, err = e.runUsesStep(stepID, step)
		} else {
			e.log(stepID, "Warning: step has neither run nor uses")
			continue
		}

		outcome := "success"
		conclusion := "success"
		if err != nil {
			outcome = "failure"
			conclusion = "failure"
			e.log(stepID, fmt.Sprintf("Error: %v", err))

			if step.ContinueOnErr {
				conclusion = "success"
				e.log(stepID, "Continuing despite error (continue-on-error: true)")
			}
		}

		if outputs == nil {
			outputs = make(map[string]string)
		}

		e.context.Steps[stepID] = StepResult{
			Outcome:    outcome,
			Conclusion: conclusion,
			Outputs:    outputs,
		}

		if err != nil && !step.ContinueOnErr {
			return fmt.Errorf("step %q failed: %w", stepName, err)
		}
	}

	return nil
}

// runShellStep executes a "run:" step.
func (e *Executor) runShellStep(stepID string, step Step) (map[string]string, error) {
	// Evaluate expressions in the run command
	runCmd, err := e.context.Evaluate(step.Run)
	if err != nil {
		return nil, fmt.Errorf("evaluate run command: %w", err)
	}

	// Determine working directory
	wd := e.workDir
	if step.WorkingDirectory != "" {
		evaluated, err := e.context.Evaluate(step.WorkingDirectory)
		if err == nil {
			wd = evaluated
		}
		if !filepath.IsAbs(wd) {
			wd = filepath.Join(e.workDir, wd)
		}
	}

	// Determine shell
	shell := step.Shell
	if shell == "" && e.defaults != nil && e.defaults.Run != nil {
		shell = e.defaults.Run.Shell
	}
	if shell == "" {
		shell = "bash"
	}

	// Build environment
	env := os.Environ()
	// Add job-level env
	for k, v := range e.job.Env {
		evaluated, evalErr := e.context.Evaluate(v)
		if evalErr == nil {
			v = evaluated
		}
		env = append(env, k+"="+v)
	}
	// Add step-level env
	for k, v := range step.Env {
		evaluated, evalErr := e.context.Evaluate(v)
		if evalErr == nil {
			v = evaluated
		}
		env = append(env, k+"="+v)
	}

	// Set up GitHub Actions output file for ::set-output and GITHUB_OUTPUT
	outputFile, err := os.CreateTemp("", "gah-output-*")
	if err != nil {
		return nil, fmt.Errorf("create output file: %w", err)
	}
	defer os.Remove(outputFile.Name())
	outputFile.Close()
	env = append(env, "GITHUB_OUTPUT="+outputFile.Name())

	// Set GITHUB_WORKSPACE
	env = append(env, "GITHUB_WORKSPACE="+e.workDir)

	// Create the command
	var cmd *exec.Cmd
	switch shell {
	case "bash":
		cmd = exec.CommandContext(e.ctx, "bash", "-e", "-o", "pipefail", "-c", runCmd)
	case "sh":
		cmd = exec.CommandContext(e.ctx, "sh", "-e", "-c", runCmd)
	case "python":
		cmd = exec.CommandContext(e.ctx, "python3", "-c", runCmd)
	default:
		cmd = exec.CommandContext(e.ctx, "bash", "-e", "-o", "pipefail", "-c", runCmd)
	}

	cmd.Dir = wd
	cmd.Env = env

	// Capture output
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := pr.Read(buf)
			if n > 0 {
				e.log(stepID, string(buf[:n]))
			}
			if readErr != nil {
				return
			}
		}
	}()

	err = cmd.Run()
	pw.Close()

	// Parse outputs from GITHUB_OUTPUT file
	outputs := parseOutputFile(outputFile.Name())

	return outputs, err
}

// runUsesStep executes a "uses:" step.
func (e *Executor) runUsesStep(stepID string, step Step) (map[string]string, error) {
	meta, actionDir, err := ResolveAction(step.Uses, e.cacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolve action %q: %w", step.Uses, err)
	}

	switch meta.Runs.Using {
	case "composite":
		return e.runCompositeAction(stepID, step, meta, actionDir)
	case "node12", "node16", "node20":
		return e.runJSAction(stepID, step, meta, actionDir)
	case "docker":
		return e.runDockerAction(stepID, step, meta, actionDir)
	default:
		return nil, fmt.Errorf("unsupported action type %q", meta.Runs.Using)
	}
}

// runCompositeAction executes a composite action's steps recursively.
func (e *Executor) runCompositeAction(stepID string, step Step, meta *ActionMeta, actionDir string) (map[string]string, error) {
	e.log(stepID, fmt.Sprintf("Running composite action: %s", meta.Name))

	// Build inputs for the action
	inputs := make(map[string]string)
	for k, input := range meta.Inputs {
		if v, ok := step.With[k]; ok {
			evaluated, err := e.context.Evaluate(v)
			if err == nil {
				inputs[k] = evaluated
			} else {
				inputs[k] = v
			}
		} else if input.Default != "" {
			inputs[k] = input.Default
		}
	}

	// Create a child context with the action's inputs
	childCtx := *e.context
	childCtx.Inputs = inputs
	childCtx.Steps = make(map[string]StepResult)

	// Create a temporary job to hold the composite steps
	compositeJob := &Job{
		Steps: meta.Runs.Steps,
	}

	childExec := NewExecutor(e.ctx, compositeJob, e.workDir, &childCtx, e.logFunc)
	if err := childExec.Run(); err != nil {
		return nil, err
	}

	// Collect outputs
	outputs := make(map[string]string)
	for k, output := range meta.Outputs {
		val, err := childCtx.Evaluate(output.Value)
		if err == nil {
			outputs[k] = val
		}
	}

	return outputs, nil
}

// runJSAction executes a JavaScript action using node.
func (e *Executor) runJSAction(stepID string, step Step, meta *ActionMeta, actionDir string) (map[string]string, error) {
	e.log(stepID, fmt.Sprintf("Running JS action: %s (%s)", meta.Name, meta.Runs.Using))

	entryPoint := meta.Runs.Main
	if entryPoint == "" {
		return nil, fmt.Errorf("JS action has no main entry point")
	}

	scriptPath := filepath.Join(actionDir, entryPoint)

	// Determine node binary
	nodeBin := "node"

	// Build environment with inputs as INPUT_* env vars
	env := os.Environ()
	for k, v := range step.With {
		evaluated, err := e.context.Evaluate(v)
		if err == nil {
			v = evaluated
		}
		envKey := "INPUT_" + strings.ToUpper(strings.ReplaceAll(k, "-", "_"))
		env = append(env, envKey+"="+v)
	}
	for k, input := range meta.Inputs {
		envKey := "INPUT_" + strings.ToUpper(strings.ReplaceAll(k, "-", "_"))
		if _, provided := step.With[k]; !provided && input.Default != "" {
			env = append(env, envKey+"="+input.Default)
		}
	}

	env = append(env, "GITHUB_WORKSPACE="+e.workDir)
	env = append(env, "GITHUB_ACTION_PATH="+actionDir)

	// Output file
	outputFile, err := os.CreateTemp("", "gah-output-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(outputFile.Name())
	outputFile.Close()
	env = append(env, "GITHUB_OUTPUT="+outputFile.Name())

	cmd := exec.CommandContext(e.ctx, nodeBin, scriptPath)
	cmd.Dir = e.workDir
	cmd.Env = env

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := pr.Read(buf)
			if n > 0 {
				e.log(stepID, string(buf[:n]))
			}
			if readErr != nil {
				return
			}
		}
	}()

	err = cmd.Run()
	pw.Close()

	outputs := parseOutputFile(outputFile.Name())

	return outputs, err
}

// runDockerAction executes a Docker action.
func (e *Executor) runDockerAction(stepID string, step Step, meta *ActionMeta, actionDir string) (map[string]string, error) {
	e.log(stepID, fmt.Sprintf("Running Docker action: %s", meta.Name))

	image := meta.Runs.Image
	if image == "" {
		return nil, fmt.Errorf("Docker action has no image")
	}

	// If image is "Dockerfile", build it
	if image == "Dockerfile" || strings.HasPrefix(image, "Dockerfile") {
		dockerfilePath := filepath.Join(actionDir, image)
		tag := fmt.Sprintf("gah-action-%s", stepID)
		buildCmd := exec.CommandContext(e.ctx, "docker", "build", "-t", tag, "-f", dockerfilePath, actionDir)
		buildCmd.Stderr = os.Stderr
		if err := buildCmd.Run(); err != nil {
			return nil, fmt.Errorf("build Docker action: %w", err)
		}
		image = tag
	}

	// Build docker run arguments
	args := []string{"run", "--rm"}
	args = append(args, "-v", e.workDir+":/github/workspace")
	args = append(args, "-w", "/github/workspace")

	// Add inputs as env vars
	for k, v := range step.With {
		evaluated, err := e.context.Evaluate(v)
		if err == nil {
			v = evaluated
		}
		envKey := "INPUT_" + strings.ToUpper(strings.ReplaceAll(k, "-", "_"))
		args = append(args, "-e", envKey+"="+v)
	}

	args = append(args, "-e", "GITHUB_WORKSPACE=/github/workspace")

	// Output file
	outputFile, err := os.CreateTemp("", "gah-output-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(outputFile.Name())
	outputFile.Close()
	args = append(args, "-v", outputFile.Name()+":/github/output")
	args = append(args, "-e", "GITHUB_OUTPUT=/github/output")

	if meta.Runs.Entrypoint != "" {
		args = append(args, "--entrypoint", meta.Runs.Entrypoint)
	}

	args = append(args, image)

	cmd := exec.CommandContext(e.ctx, "docker", args...)
	cmd.Dir = e.workDir

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := pr.Read(buf)
			if n > 0 {
				e.log(stepID, string(buf[:n]))
			}
			if readErr != nil {
				return
			}
		}
	}()

	err = cmd.Run()
	pw.Close()

	outputs := parseOutputFile(outputFile.Name())

	return outputs, err
}

// parseOutputFile reads GITHUB_OUTPUT format: key=value or key<<delimiter\nvalue\ndelimiter
func parseOutputFile(path string) map[string]string {
	outputs := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return outputs
	}

	lines := strings.Split(string(data), "\n")
	i := 0
	for i < len(lines) {
		line := lines[i]
		if idx := strings.Index(line, "="); idx >= 0 {
			key := line[:idx]
			value := line[idx+1:]

			// Check for multiline format: key<<DELIMITER
			if strings.HasPrefix(value, "<<") {
				delimiter := strings.TrimPrefix(value, "<<")
				var multilineValue strings.Builder
				i++
				for i < len(lines) && lines[i] != delimiter {
					if multilineValue.Len() > 0 {
						multilineValue.WriteString("\n")
					}
					multilineValue.WriteString(lines[i])
					i++
				}
				outputs[key] = multilineValue.String()
			} else {
				outputs[key] = value
			}
		}
		i++
	}

	return outputs
}

func (e *Executor) log(stepID, message string) {
	if e.logFunc != nil {
		e.logFunc(stepID, message)
	} else {
		log.WithField("step", stepID).Info(message)
	}
}

