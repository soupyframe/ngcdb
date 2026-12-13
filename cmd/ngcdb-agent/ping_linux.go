// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
)

// icmpConn opens an ICMP socket: an unprivileged datagram one (Linux
// allows it to groups in net.ipv4.ping_group_range), else a raw one (root
// or CAP_NET_RAW, as the agent's service runs). raw says which, since raw
// sockets see every echo reply on the host.
func icmpConn() (c net.PacketConn, raw bool, err error) {
	if fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP); err == nil {
		f := os.NewFile(uintptr(fd), "icmp")
		c, err := net.FilePacketConn(f)
		f.Close()
		if err == nil {
			return c, false, nil
		}
	}
	c, err = net.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return nil, false, fmt.Errorf("no ICMP socket (run as root, give CAP_NET_RAW, or allow the agent's group in net.ipv4.ping_group_range): %w", err)
	}
	return c, true, nil
}

// pingAll sends one echo request to each address and returns those that
// replied.
func pingAll(ctx context.Context, targets []netip.Addr) (map[netip.Addr]bool, error) {
	c, raw, err := icmpConn()
	if err != nil {
		return nil, err
	}
	to := func(a netip.Addr) net.Addr {
		if raw {
			return &net.IPAddr{IP: a.AsSlice()}
		}
		return &net.UDPAddr{IP: a.AsSlice()}
	}
	return pingOver(ctx, c, raw, to, targets)
}

// readARP lists the complete entries of the kernel's IPv4 neighbour table.
func readARP() ([]netip.Addr, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseProcARP(bufio.NewScanner(f)), nil
}
