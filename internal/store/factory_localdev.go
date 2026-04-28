//go:build localdev

package store

func openLocalDev(path string) (Backend, error) {
	return New(path)
}

// Compile-time assertion that the bbolt *Store satisfies Backend. Lives here
// so default builds (which exclude bbolt) still compile.
var _ Backend = (*Store)(nil)
