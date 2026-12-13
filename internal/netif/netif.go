// SPDX-License-Identifier: AGPL-3.0-only

// Package netif says which network interfaces of a host are local virtual
// networks, whose addresses are left out of a host's ip_addresses. Both
// ngcdb-agent (the host's own interfaces) and collect-proxmox (a guest's,
// through the QEMU guest agent) use it, so a VM reports the same addresses
// whichever source wins.
package netif

import "strings"

// bridgePrefixes name the interfaces of container runtimes and local
// virtual networks. Their addresses (172.17.0.1 on every Docker host, for
// one) are the same on many hosts, so reporting them would make an address
// resolve to several CIs. Found running beside trajectory on a Docker host.
var bridgePrefixes = []string{"docker", "br-", "veth", "virbr", "vnet", "cni", "flannel", "cali", "vxlan", "kube-", "podman", "lxcbr", "lxdbr", "tunl", "weave", "cilium_"}

// windowsVirtualPrefixes name Windows adapters of local virtual networks,
// lower case: WSL, Hyper-V's Default Switch, container NAT and tunnels.
// Not every "vEthernet" adapter: on a Hyper-V host with an external switch
// the host's own address is on one.
var windowsVirtualPrefixes = []string{"vethernet (wsl", "vethernet (default switch)", "vethernet (nat)",
	"vethernet (dockernat)", "loopback pseudo-interface", "isatap.", "teredo"}

// Virtual reports whether an interface's addresses are left out of
// ip_addresses.
func Virtual(name string) bool {
	for _, p := range bridgePrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	for _, p := range windowsVirtualPrefixes {
		if strings.HasPrefix(strings.ToLower(name), p) {
			return true
		}
	}
	return false
}
