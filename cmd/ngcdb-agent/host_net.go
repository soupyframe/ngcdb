// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"net"
	"net/netip"
	"strings"
)

// interfaceAddrs lists the addresses of the host's own interfaces, leaving
// out container and virtual bridges (see skipInterface).
func interfaceAddrs() ([]netip.Prefix, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, ifc := range ifaces {
		if skipInterface(ifc.Name) {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// lookupFQDN asks the resolver for a name with a domain for host's
// addresses, like Python's socket.getfqdn (which Ansible's fqdn fact uses).
func lookupFQDN(host string) string {
	addrs, err := net.LookupHost(host)
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		names, _ := net.LookupAddr(a)
		for _, n := range names {
			// Docker Desktop's hosts file names the host
			// host.docker.internal on every machine.
			if n = strings.TrimSuffix(n, "."); strings.Contains(n, ".") && !strings.HasPrefix(n, "localhost") &&
				!strings.HasSuffix(strings.ToLower(n), ".docker.internal") {
				return n
			}
		}
	}
	return ""
}
