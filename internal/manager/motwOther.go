//go:build !windows

package manager

// markFromInternet is Windows-only (Mark of the Web); other systems have no equivalent we need.
func markFromInternet(path, source string) {}
