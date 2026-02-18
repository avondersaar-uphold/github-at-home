package hooks

import (
	"context"
	"fmt"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/nektos/github-at-home/internal/gitserver"
	log "github.com/sirupsen/logrus"
)

// PushToRemoteHook pushes the branch to a configured remote after all jobs succeed.
type PushToRemoteHook struct {
	config *gitserver.PushToRemoteConfig
	auth   AuthProvider
}

// NewPushToRemoteHook creates a new push-to-remote hook.
func NewPushToRemoteHook(cfg *gitserver.PushToRemoteConfig, auth AuthProvider) *PushToRemoteHook {
	if auth == nil {
		auth = &NoAuth{}
	}
	return &PushToRemoteHook{
		config: cfg,
		auth:   auth,
	}
}

func (h *PushToRemoteHook) Name() string { return "push_to_remote" }

func (h *PushToRemoteHook) Enabled() bool {
	return h.config != nil && h.config.Enabled
}

func (h *PushToRemoteHook) Run(ctx context.Context, params HookParams) error {
	if h.config.URL == "" {
		return fmt.Errorf("push_to_remote: no URL configured")
	}

	repo, err := git.PlainOpen(params.BareRepoPath)
	if err != nil {
		return fmt.Errorf("open repo: %w", err)
	}

	// Add or update the remote
	remoteName := "push-target"
	remote, err := repo.Remote(remoteName)
	if err != nil {
		_, err = repo.CreateRemote(&gitconfig.RemoteConfig{
			Name: remoteName,
			URLs: []string{h.config.URL},
		})
		if err != nil {
			return fmt.Errorf("create remote: %w", err)
		}
		remote, _ = repo.Remote(remoteName)
	}

	// Determine branch to push
	branch := params.Branch
	if h.config.Branch != "" && h.config.Branch != "same" {
		branch = h.config.Branch
	}

	// Get auth
	authMethod, err := h.auth.GitAuth(ctx, h.config.URL)
	if err != nil {
		return fmt.Errorf("get auth: %w", err)
	}

	// Push
	refSpec := fmt.Sprintf("refs/heads/%s:refs/heads/%s", branch, branch)
	pushOpts := &git.PushOptions{
		RemoteName: remoteName,
		RefSpecs:   []gitconfig.RefSpec{gitconfig.RefSpec(refSpec)},
		Auth:       authMethod,
	}

	if err := remote.PushContext(ctx, pushOpts); err != nil {
		if err == git.NoErrAlreadyUpToDate {
			log.Info("remote already up to date")
			return nil
		}
		return fmt.Errorf("push to remote: %w", err)
	}

	log.WithFields(log.Fields{
		"remote": h.config.URL,
		"branch": branch,
	}).Info("pushed to remote")

	return nil
}

// ExtractBranchName extracts the branch name from a full ref.
func ExtractBranchName(ref string) string {
	if ref == "" {
		return ""
	}
	r := plumbing.ReferenceName(ref)
	return r.Short()
}
