//go:build !windows

package manager

import "os"

// createSparse: on Linux and macOS a file sized with truncate is already sparse.
func createSparse(p string) error {
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}
