package hooks

import (
	"context"

	"github.com/go-git/go-git/v5/plumbing/transport"
)

// AuthProvider resolves credentials for remote git operations.
// Stubbed for now — implementations will come in a future auth phase.
type AuthProvider interface {
	GitAuth(ctx context.Context, remoteURL string) (transport.AuthMethod, error)
}

// NoAuth is the default stub that provides no authentication.
type NoAuth struct{}

func (n *NoAuth) GitAuth(_ context.Context, _ string) (transport.AuthMethod, error) {
	return nil, nil
}
