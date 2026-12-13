// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !windows

package main

import (
	"context"
	"fmt"
	"runtime"
)

// gatherHost reads Linux and Windows hosts only.
func gatherHost(context.Context) (hostFacts, error) {
	return hostFacts{}, fmt.Errorf("ngcdb-agent can't read %s hosts yet (Linux and Windows only)", runtime.GOOS)
}
