package bus

import "errors"

// Config selects and configures a Bus.
//
// In production we set URL (NATS cluster). In Tier-0 dev we leave URL empty
// and set LocalDev=true to fall back to the in-memory bus. Default builds
// without either fail fast — silently using a no-op bus would mask the fact
// that log fanout doesn't survive a replica restart.
type Config struct {
	URL      string
	LocalDev bool
}

// Open returns the Bus selected by cfg.
//
// Selection rules mirror store.Open:
//   - URL set                          -> NATS.
//   - URL empty + LocalDev=true        -> in-memory bus.
//   - URL empty + LocalDev=false       -> error.
func Open(cfg Config) (Bus, error) {
	if cfg.URL != "" {
		return NewNATS(cfg.URL)
	}
	if cfg.LocalDev {
		return NewMem(), nil
	}
	return nil, errors.New("bus.Open: empty URL and LocalDev=false; nothing to open")
}
