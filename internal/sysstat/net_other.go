//go:build !windows

// Package sysstat reads computer-wide numbers (internet use from all apps) for the window's graphs.
package sysstat

import "errors"

// NetBytes is Windows-only for now; the window hides the internet graph when it errors.
// shortcut: read /proc/net/dev (Linux) or sysctl (macOS) when those builds exist.
func NetBytes() (rx, tx uint64, err error) { return 0, 0, errors.New("only on Windows") }
