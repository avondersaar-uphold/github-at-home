package leader

import (
	"context"
	"fmt"
	"os"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	log "github.com/sirupsen/logrus"
)

// LeaseConfig configures the production elector. Only Clientset and
// Namespace are required; everything else has sane defaults appropriate
// for the github-at-home deployment shape (3 replicas in one EKS cluster).
type LeaseConfig struct {
	// Clientset is the K8s clientset used for Lease ops. Must have RBAC
	// for coordination.k8s.io/v1 leases get/list/watch/create/update/patch
	// in Namespace.
	Clientset kubernetes.Interface
	// Namespace is where the Lease object lives. Use the same namespace as
	// the service deployment.
	Namespace string
	// LeaseName is the Lease object name. Default: "github-at-home-leader".
	LeaseName string
	// Identity uniquely names this elector among contenders. Default:
	// $POD_NAME, then os.Hostname().
	Identity string

	// LeaseDuration is how long a non-leader treats the lease as held
	// before attempting acquisition. Default: 15s.
	LeaseDuration time.Duration
	// RenewDeadline is the leader's max time to refresh before giving up.
	// Default: 10s. Must be < LeaseDuration.
	RenewDeadline time.Duration
	// RetryPeriod is how often non-leaders re-check and how long to back
	// off after losing leadership before retrying. Default: 2s.
	RetryPeriod time.Duration
}

// LeaseElector elects leadership via a coordination.k8s.io/v1 Lease.
//
// On loss, Run loops and re-attempts acquisition rather than returning,
// so a transient failover (e.g., the leader's renewal stalls) doesn't
// permanently take this replica out of the running.
type LeaseElector struct {
	cfg LeaseConfig
}

// NewLease constructs a LeaseElector and applies defaults.
func NewLease(cfg LeaseConfig) (*LeaseElector, error) {
	if cfg.Clientset == nil {
		return nil, fmt.Errorf("leader: nil clientset")
	}
	if cfg.Namespace == "" {
		return nil, fmt.Errorf("leader: empty namespace")
	}
	if cfg.LeaseName == "" {
		cfg.LeaseName = "github-at-home-leader"
	}
	if cfg.Identity == "" {
		if v := os.Getenv("POD_NAME"); v != "" {
			cfg.Identity = v
		} else {
			host, err := os.Hostname()
			if err != nil {
				return nil, fmt.Errorf("leader: resolve identity: %w", err)
			}
			cfg.Identity = host
		}
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = 15 * time.Second
	}
	if cfg.RenewDeadline == 0 {
		cfg.RenewDeadline = 10 * time.Second
	}
	if cfg.RetryPeriod == 0 {
		cfg.RetryPeriod = 2 * time.Second
	}
	if cfg.RenewDeadline >= cfg.LeaseDuration {
		return nil, fmt.Errorf("leader: RenewDeadline (%s) must be < LeaseDuration (%s)",
			cfg.RenewDeadline, cfg.LeaseDuration)
	}
	return &LeaseElector{cfg: cfg}, nil
}

// Run satisfies Elector.
func (l *LeaseElector) Run(ctx context.Context, OnLead func(context.Context)) error {
	lock := &resourcelock.LeaseLock{
		LeaseMeta: metav1.ObjectMeta{
			Name:      l.cfg.LeaseName,
			Namespace: l.cfg.Namespace,
		},
		Client: l.cfg.Clientset.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{
			Identity: l.cfg.Identity,
		},
	}

	// client-go's LeaderElector.Run() returns once leadership is lost (or
	// never acquired). We loop so the replica keeps competing for as long
	// as the parent ctx is alive.
	for ctx.Err() == nil {
		elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
			Lock:            lock,
			ReleaseOnCancel: true,
			LeaseDuration:   l.cfg.LeaseDuration,
			RenewDeadline:   l.cfg.RenewDeadline,
			RetryPeriod:     l.cfg.RetryPeriod,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(leadCtx context.Context) {
					log.WithField("identity", l.cfg.Identity).Info("acquired leadership")
					OnLead(leadCtx)
				},
				OnStoppedLeading: func() {
					log.WithField("identity", l.cfg.Identity).Info("lost leadership")
				},
			},
		})
		if err != nil {
			return fmt.Errorf("leader: build elector: %w", err)
		}
		elector.Run(ctx)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.cfg.RetryPeriod):
		}
	}
	return ctx.Err()
}

var _ Elector = (*LeaseElector)(nil)
