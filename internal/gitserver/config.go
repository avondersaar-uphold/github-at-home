package gitserver

import (
	"fmt"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"gopkg.in/yaml.v3"
)

// ProjectConfig is the per-repo configuration from .github-at-home.yml.
type ProjectConfig struct {
	Trigger   string          `yaml:"trigger"`   // "auto" (default) or "manual"
	Workflows []string        `yaml:"workflows"` // which workflow files to run (empty = all)
	Approval  []string        `yaml:"approval"`  // workflows requiring manual approval
	OnSuccess *OnSuccessConfig `yaml:"on_success"`
}

// OnSuccessConfig defines post-success actions.
type OnSuccessConfig struct {
	PushToRemote *PushToRemoteConfig `yaml:"push_to_remote"`
	OpenPR       *OpenPRConfig       `yaml:"open_pr"`
}

// PushToRemoteConfig configures pushing to a remote after success.
type PushToRemoteConfig struct {
	Enabled bool   `yaml:"enabled"`
	URL     string `yaml:"url"`
	Branch  string `yaml:"branch"` // "same" = push to same branch
}

// OpenPRConfig configures auto-opening PRs (stubbed).
type OpenPRConfig struct {
	Enabled       bool   `yaml:"enabled"`
	Base          string `yaml:"base"`
	TitleTemplate string `yaml:"title_template"`
	Draft         bool   `yaml:"draft"`
}

// DefaultProjectConfig returns the default configuration when no .github-at-home.yml exists.
func DefaultProjectConfig() *ProjectConfig {
	return &ProjectConfig{
		Trigger: "auto",
	}
}

// ReadProjectConfig reads .github-at-home.yml from the HEAD of a bare repo.
func ReadProjectConfig(bareRepoPath string) (*ProjectConfig, error) {
	repo, err := git.PlainOpen(bareRepoPath)
	if err != nil {
		return DefaultProjectConfig(), nil
	}

	head, err := repo.Head()
	if err != nil {
		return DefaultProjectConfig(), nil
	}

	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return DefaultProjectConfig(), nil
	}

	tree, err := commit.Tree()
	if err != nil {
		return DefaultProjectConfig(), nil
	}

	file, err := tree.File(".github-at-home.yml")
	if err != nil {
		// Try .yaml extension
		file, err = tree.File(".github-at-home.yaml")
		if err != nil {
			return DefaultProjectConfig(), nil
		}
	}

	return parseProjectConfig(file)
}

func parseProjectConfig(file *object.File) (*ProjectConfig, error) {
	contents, err := file.Contents()
	if err != nil {
		return nil, fmt.Errorf("read .github-at-home.yml: %w", err)
	}

	cfg := DefaultProjectConfig()
	if err := yaml.Unmarshal([]byte(contents), cfg); err != nil {
		return nil, fmt.Errorf("parse .github-at-home.yml: %w", err)
	}

	return cfg, nil
}
