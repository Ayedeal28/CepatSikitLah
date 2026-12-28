//go:build !windows

package manager

import "context"

// scan is Windows-only (Microsoft Defender); elsewhere downloads aren't scanned by us.
var scan = func(context.Context, string) (scanned bool, err error) { return false, nil }
