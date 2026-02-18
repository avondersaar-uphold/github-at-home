package hooks

import (
	"context"
	"fmt"

	"github.com/nektos/github-at-home/internal/gitserver"
)

// OpenPRHook will auto-open a PR on GitHub after pushing.
// Entirely stubbed — just the type and interface satisfaction.
type OpenPRHook struct {
	config *gitserver.OpenPRConfig
	auth   AuthProvider
}

// NewOpenPRHook creates a new open-PR hook (stubbed).
func NewOpenPRHook(cfg *gitserver.OpenPRConfig, auth AuthProvider) *OpenPRHook {
	if auth == nil {
		auth = &NoAuth{}
	}
	return &OpenPRHook{
		config: cfg,
		auth:   auth,
	}
}

func (h *OpenPRHook) Name() string    { return "open_pr" }
func (h *OpenPRHook) Enabled() bool   { return h.config != nil && h.config.Enabled }

func (h *OpenPRHook) Run(_ context.Context, _ HookParams) error {
	return fmt.Errorf("open_pr hook not yet implemented")
}
