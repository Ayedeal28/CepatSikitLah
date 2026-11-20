//go:build !windows

package manager

import (
	"context"
	"errors"
)

var ErrThreat = errors.New("a virus scanner found a threat in this download")

// scan is Windows-only (Microsoft Defender); elsewhere downloads aren't scanned by us.
func scan(context.Context, string) error { return nil }
