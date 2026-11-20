//go:build !windows

package manager

import "errors"

// shortcut: no OS keyring here yet, so cookies stay in memory only (a logged-in download
// can't resume after restart); use the Keychain / Secret Service with macOS and Linux builds.
func protect([]byte) ([]byte, error)   { return nil, errors.New("not supported") }
func unprotect([]byte) ([]byte, error) { return nil, errors.New("not supported") }
