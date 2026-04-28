//go:build !localdev

package store

import "errors"

// openLocalDev is a no-op stub in production builds. The bbolt path requires
// `-tags localdev`; without it, fail fast rather than silently degrade.
func openLocalDev(path string) (Backend, error) {
	return nil, errors.New("bbolt local-dev backend disabled (rebuild with -tags localdev)")
}
