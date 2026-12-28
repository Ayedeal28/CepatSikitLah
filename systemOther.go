//go:build !windows

package main

import "errors"

// shortcut: start-with-system and sleep/shutdown are Windows-only for now; add per-OS code with macOS/Linux builds.
func autostart() bool           { return false }
func setAutostart(bool) error   { return errors.New("only on Windows") }
func refreshAutostart()         {}
func guardFocus()               {}
func power(action string) error { return errors.New("only on Windows") }
