package workflow

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ActionMeta describes an action's metadata from action.yml.
type ActionMeta struct {
	Name        string                    `yaml:"name"`
	Description string                    `yaml:"description"`
	Inputs      map[string]ActionInput    `yaml:"inputs"`
	Outputs     map[string]ActionOutput   `yaml:"outputs"`
	Runs        ActionRuns                `yaml:"runs"`
}

// ActionInput defines an input parameter for an action.
type ActionInput struct {
	Description string `yaml:"description"`
	Required    bool   `yaml:"required"`
	Default     string `yaml:"default"`
}

// ActionOutput defines an output parameter for an action.
type ActionOutput struct {
	Description string `yaml:"description"`
	Value       string `yaml:"value"`
}

// ActionRuns describes how the action is executed.
type ActionRuns struct {
	Using      string `yaml:"using"`           // "composite", "node20", "node16", "docker"
	Main       string `yaml:"main"`            // entry point for JS actions
	Pre        string `yaml:"pre"`             // pre-execution script
	Post       string `yaml:"post"`            // post-execution script
	Image      string `yaml:"image"`           // for Docker actions
	Entrypoint string `yaml:"entrypoint"`      // for Docker actions
	Steps      []Step `yaml:"steps"`           // for composite actions
}

// ResolveAction clones/caches an action repo and returns its metadata and local path.
// The uses string is in the format "owner/repo@ref" or "owner/repo/path@ref".
func ResolveAction(uses string, cacheDir string) (*ActionMeta, string, error) {
	if uses == "" {
		return nil, "", fmt.Errorf("empty uses field")
	}

	// Local action reference (starts with ./)
	if strings.HasPrefix(uses, "./") {
		return resolveLocalAction(uses)
	}

	// Docker action reference
	if strings.HasPrefix(uses, "docker://") {
		return &ActionMeta{
			Runs: ActionRuns{
				Using: "docker",
				Image: strings.TrimPrefix(uses, "docker://"),
			},
		}, "", nil
	}

	// Parse owner/repo@ref or owner/repo/path@ref
	owner, repo, subpath, ref, err := parseUsesRef(uses)
	if err != nil {
		return nil, "", err
	}

	// Check cache
	actionDir := filepath.Join(cacheDir, owner, repo, ref)
	if subpath != "" {
		// Check the base dir first for the clone
		baseDir := filepath.Join(cacheDir, owner, repo, ref)
		if _, err := os.Stat(baseDir); os.IsNotExist(err) {
			if err := cloneAction(owner, repo, ref, baseDir); err != nil {
				return nil, "", err
			}
		}
		actionDir = filepath.Join(baseDir, subpath)
	} else {
		if _, err := os.Stat(actionDir); os.IsNotExist(err) {
			if err := cloneAction(owner, repo, ref, actionDir); err != nil {
				return nil, "", err
			}
		}
	}

	// Read action.yml or action.yaml
	meta, err := readActionMeta(actionDir)
	if err != nil {
		return nil, "", err
	}

	return meta, actionDir, nil
}

// resolveLocalAction reads action metadata from a local path.
func resolveLocalAction(path string) (*ActionMeta, string, error) {
	meta, err := readActionMeta(path)
	if err != nil {
		return nil, "", err
	}
	return meta, path, nil
}

// parseUsesRef parses "owner/repo@ref" or "owner/repo/path@ref".
func parseUsesRef(uses string) (owner, repo, subpath, ref string, err error) {
	atIdx := strings.LastIndex(uses, "@")
	if atIdx < 0 {
		return "", "", "", "", fmt.Errorf("invalid uses reference %q: missing @ref", uses)
	}
	ref = uses[atIdx+1:]
	repoPath := uses[:atIdx]

	parts := strings.SplitN(repoPath, "/", 3)
	if len(parts) < 2 {
		return "", "", "", "", fmt.Errorf("invalid uses reference %q: need owner/repo", uses)
	}
	owner = parts[0]
	repo = parts[1]
	if len(parts) == 3 {
		subpath = parts[2]
	}
	return owner, repo, subpath, ref, nil
}

// cloneAction clones an action repository at the given ref.
func cloneAction(owner, repo, ref, destDir string) error {
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}

	url := fmt.Sprintf("https://github.com/%s/%s.git", owner, repo)
	cmd := exec.Command("git", "clone", "--depth=1", "--branch", ref, "--single-branch", url, destDir)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		// Try without --branch (ref might be a commit SHA)
		os.RemoveAll(destDir)
		cmd = exec.Command("git", "clone", url, destDir)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("clone action %s/%s@%s: %w", owner, repo, ref, err)
		}
		// Checkout the specific ref
		cmd = exec.Command("git", "-C", destDir, "checkout", ref)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("checkout ref %s: %w", ref, err)
		}
	}

	return nil
}

// readActionMeta reads action.yml or action.yaml from the given directory.
func readActionMeta(dir string) (*ActionMeta, error) {
	for _, name := range []string{"action.yml", "action.yaml"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		var meta ActionMeta
		if err := yaml.Unmarshal(data, &meta); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		return &meta, nil
	}
	return nil, fmt.Errorf("no action.yml or action.yaml found in %s", dir)
}
