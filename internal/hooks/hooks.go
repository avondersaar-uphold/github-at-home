package hooks

import (
	"context"

	log "github.com/sirupsen/logrus"
)

// RunHook is a post-success action that runs after all jobs in a run complete successfully.
type RunHook interface {
	Name() string
	Enabled() bool
	Run(ctx context.Context, params HookParams) error
}

// HookParams holds the context for a hook execution.
type HookParams struct {
	RepoName     string
	BareRepoPath string
	Branch       string
	SHA          string
	RunID        string
}

// RunPostSuccessHooks executes all enabled hooks for a completed run.
func RunPostSuccessHooks(ctx context.Context, hooks []RunHook, params HookParams) error {
	for _, h := range hooks {
		if !h.Enabled() {
			continue
		}
		log.WithFields(log.Fields{
			"hook":     h.Name(),
			"repo":     params.RepoName,
			"branch":   params.Branch,
		}).Info("running post-success hook")

		if err := h.Run(ctx, params); err != nil {
			log.WithError(err).WithField("hook", h.Name()).Error("hook failed")
			return err
		}

		log.WithField("hook", h.Name()).Info("hook completed")
	}
	return nil
}
