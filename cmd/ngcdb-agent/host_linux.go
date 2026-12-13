// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package main

import "context"

// gatherHost reads this Linux host.
func gatherHost(ctx context.Context) (hostFacts, error) {
	return linuxHost{Root: "/", Run: execRun, Addrs: interfaceAddrs, LookupFQDN: lookupFQDN}.gather(ctx)
}
