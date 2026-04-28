package scheduler

import (
	"errors"

	"github.com/nektos/github-at-home/internal/store"
)

// LocalDockerDispatcher runs CI agents as plain Docker containers against the
// host daemon. Used in Tier 1 local dev (docker-compose.dev.yml) where there
// is no K8s cluster.
//
// Selected via GAH_DISPATCHER=docker. Stub: real implementation wires the
// Docker SDK (github.com/docker/docker/client) and mirrors the env-var setup
// from internal/k8s/dispatcher.go.

var ErrLocalDockerDispatcherNotImplemented = errors.New(
	"local docker dispatcher: not implemented",
)

type LocalDockerDispatcher struct {
	agentImage  string
	serviceAddr string
}

func NewLocalDockerDispatcher(agentImage, serviceAddr string) *LocalDockerDispatcher {
	return &LocalDockerDispatcher{
		agentImage:  agentImage,
		serviceAddr: serviceAddr,
	}
}

func (d *LocalDockerDispatcher) Dispatch(job *store.Job) (string, error) {
	return "", ErrLocalDockerDispatcherNotImplemented
}

var _ Dispatcher = (*LocalDockerDispatcher)(nil)
