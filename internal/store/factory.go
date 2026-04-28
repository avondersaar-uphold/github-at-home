package store

import (
	"errors"
	"fmt"
)

// Config selects and configures a backend.
//
// In production we always set DSN (Aurora). In Tier 0 dev we leave DSN empty
// and provide LocalDevPath; the binary must be built with `-tags localdev` to
// honor it. Default builds reject the localdev path.
type Config struct {
	DSN          string // Postgres / Aurora DSN. Empty -> try localdev fallback.
	LocalDevPath string // bbolt file path; only honored when -tags localdev.
}

// Open returns the backend selected by cfg.
//
// Selection rules:
//   - DSN set                       -> Aurora.
//   - DSN empty + localdev build    -> bbolt at LocalDevPath.
//   - DSN empty + production build  -> error. We refuse to silently start
//     against an embedded store in a binary that will be deployed.
func Open(cfg Config) (Backend, error) {
	if cfg.DSN != "" {
		return NewAurora(cfg.DSN)
	}
	if cfg.LocalDevPath == "" {
		return nil, errors.New("store.Open: empty DSN and empty LocalDevPath; nothing to open")
	}
	b, err := openLocalDev(cfg.LocalDevPath)
	if err != nil {
		return nil, fmt.Errorf("store.Open: localdev: %w", err)
	}
	return b, nil
}
