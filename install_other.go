//go:build !windows

package main

import "errors"

// shortcut: self-install is Windows-only; package the app per OS when macOS/Linux builds exist.
func installed() bool          { return true }
func install() (string, error) { return "", errors.New("only on Windows") }
func relaunch(string) error    { return nil }
func waitForPID(int)           {}
func uninstall(string)         {}
func currentExe() string       { return "" }
