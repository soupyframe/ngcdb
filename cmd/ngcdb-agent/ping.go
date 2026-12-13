// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// echoRequest is an ICMP echo request with id and seq and an 8-byte
// payload, its checksum filled in.
func echoRequest(id, seq uint16) []byte {
	b := make([]byte, 16)
	b[0] = 8 // echo request
	binary.BigEndian.PutUint16(b[4:], id)
	binary.BigEndian.PutUint16(b[6:], seq)
	copy(b[8:], "ngcdbswp")
	binary.BigEndian.PutUint16(b[2:], icmpChecksum(b))
	return b
}

func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// isEchoReply reports whether b (an ICMP message, without the IP header)
// is an echo reply; with checkID, one carrying id (a raw socket sees other
// programs' replies too; a datagram socket gets only its own, with an id
// the kernel chose).
func isEchoReply(b []byte, id uint16, checkID bool) bool {
	if len(b) < 8 || b[0] != 0 || b[1] != 0 {
		return false
	}
	return !checkID || binary.BigEndian.Uint16(b[4:]) == id
}

// pingOver sends an echo request to each target over c, at most pingRate
// a second, and collects the replies until pingWait after the last one.
func pingOver(ctx context.Context, c net.PacketConn, checkID bool, to func(netip.Addr) net.Addr, targets []netip.Addr) (map[netip.Addr]bool, error) {
	id := uint16(os.Getpid())
	want := make(map[netip.Addr]bool, len(targets))
	for _, a := range targets {
		want[a] = true
	}
	up := map[netip.Addr]bool{}
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return // closed after the wait
			}
			var a netip.Addr
			switch f := from.(type) {
			case *net.IPAddr:
				a, _ = netip.AddrFromSlice(f.IP)
			case *net.UDPAddr:
				a, _ = netip.AddrFromSlice(f.IP)
			}
			a = a.Unmap()
			if want[a] && isEchoReply(buf[:n], id, checkID) {
				mu.Lock()
				up[a] = true
				mu.Unlock()
			}
		}
	}()
	tick := time.NewTicker(time.Second / pingRate)
	defer tick.Stop()
	var sendErr error
	for i, a := range targets {
		if _, err := c.WriteTo(echoRequest(id, uint16(i)), to(a)); err != nil && sendErr == nil {
			sendErr = err // an unreachable network fails every send; keep going
		}
		select {
		case <-ctx.Done():
			c.Close()
			<-done
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(pingWait):
	}
	c.Close()
	<-done
	if len(up) == 0 && sendErr != nil {
		return nil, sendErr
	}
	return up, ctx.Err()
}

// parseProcARP reads /proc/net/arp: "IP address, HW type, Flags, HW
// address, Mask, Device"; flag 0x2 marks a complete entry.
func parseProcARP(sc *bufio.Scanner) []netip.Addr {
	var out []netip.Addr
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[2] == "0x0" || f[3] == "00:00:00:00:00:00" {
			continue
		}
		if a, err := netip.ParseAddr(f[0]); err == nil {
			out = append(out, a)
		}
	}
	return out
}
