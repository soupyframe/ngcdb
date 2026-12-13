// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/soupyframe/ngcdb/internal/graph"
)

func TestLeaveOutDetails(t *testing.T) {
	// hv (start) → vm → port:22 (a leaf) and vm → port:443 → lb (a CI
	// reached through a port keeps that port, so its via names a CI in
	// the answer).
	affected := []graph.Affected{
		{CI: "vm", Via: graph.Via{CI: "hv"}},
		{CI: "port:22", Via: graph.Via{CI: "vm"}},
		{CI: "port:443", Via: graph.Via{CI: "vm"}},
		{CI: "port:8443", Via: graph.Via{CI: "port:443"}},
		{CI: "lb", Via: graph.Via{CI: "port:8443"}},
	}
	isPort := func(id string) bool { return len(id) > 5 && id[:5] == "port:" }
	var got []string
	for _, a := range leaveOutDetails(affected, isPort) {
		got = append(got, a.CI)
	}
	assert.Equal(t, []string{"vm", "port:443", "port:8443", "lb"}, got)
	assert.Len(t, affected, 5, "the input is left alone")

	assert.Empty(t, leaveOutDetails(affected[1:2], isPort))
}
