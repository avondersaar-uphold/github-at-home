// Package leader hosts the leader-election seam used by
// cmd/github-at-home/main.go to gate goroutines that must run on exactly
// one replica (scheduler dispatch loop, K8s Job completion watcher).
//
// Two implementations:
//
//   - LocalElector — always leader. For Tier-0 single-replica dev/tests.
//   - LeaseElector — client-go leaderelection against a
//     coordination.k8s.io/v1 Lease. Production.
//
// The interface is deliberately tiny so the production wrapping is one
// thing and one thing only: deciding when to start and stop the leader-only
// goroutines. Anything beyond that is the caller's job.
package leader

import "context"

// Elector hosts leader-only work.
//
// Run blocks until ctx is canceled. While this instance holds leadership,
// OnLead is invoked with a leadCtx that is canceled if leadership is lost
// or the outer ctx is canceled. OnLead may be invoked more than once
// across the life of Run if leadership is lost and reacquired —
// implementations of OnLead must be idempotent and must return promptly
// once leadCtx is canceled.
type Elector interface {
	Run(ctx context.Context, OnLead func(leadCtx context.Context)) error
}

// LocalElector is the always-leader implementation. It calls OnLead
// exactly once with the supplied ctx and blocks until OnLead returns
// (typically when ctx is canceled). Suitable for single-replica
// deployments and tests where coordination is moot.
type LocalElector struct{}

// NewLocal returns a LocalElector.
func NewLocal() *LocalElector { return &LocalElector{} }

// Run satisfies Elector.
func (l *LocalElector) Run(ctx context.Context, OnLead func(context.Context)) error {
	OnLead(ctx)
	return ctx.Err()
}

var _ Elector = (*LocalElector)(nil)
