// SPDX-License-Identifier: AGPL-3.0-only

package netif

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVirtual(t *testing.T) {
	for _, name := range []string{"docker0", "br-0123456789ab", "veth1a2b3c", "virbr0", "cni0", "flannel.1", "cali123", "podman0", "lxdbr0",
		"vEthernet (WSL (Hyper-V firewall))", "vEthernet (Default Switch)", "Loopback Pseudo-Interface 1"} {
		assert.True(t, Virtual(name), name)
	}
	for _, name := range []string{"eth0", "ens18", "enp3s0", "bond0", "vmbr0", "wlan0", "lo", "eno1.20",
		"Ethernet", "Ethernet 2", "vEthernet (External)"} {
		assert.False(t, Virtual(name), name)
	}
}
