// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procIcmpCreateFile  = iphlpapi.NewProc("IcmpCreateFile")
	procIcmpCloseHandle = iphlpapi.NewProc("IcmpCloseHandle")
	procIcmpSendEcho    = iphlpapi.NewProc("IcmpSendEcho")
	procGetIpNetTable   = iphlpapi.NewProc("GetIpNetTable")
)

// pingWorkers is how many echo requests are in flight at once; each
// IcmpSendEcho call waits for its reply or pingTimeout, so a /24 of
// silent addresses takes about a second and a /16 about five minutes.
const (
	pingWorkers = 256
	pingTimeout = time.Second
)

// pingAll sends one echo request to each address with IcmpSendEcho (no
// raw socket or administrator rights needed) and returns those that
// replied. Requests start at most pingRate a second.
func pingAll(ctx context.Context, targets []netip.Addr) (map[netip.Addr]bool, error) {
	if err := procIcmpSendEcho.Find(); err != nil {
		return nil, err
	}
	probe, _, err := procIcmpCreateFile.Call()
	if windows.Handle(probe) == windows.InvalidHandle {
		return nil, fmt.Errorf("IcmpCreateFile: %w", err)
	}
	procIcmpCloseHandle.Call(probe)

	up := map[netip.Addr]bool{}
	var mu sync.Mutex
	work := make(chan netip.Addr)
	var wg sync.WaitGroup
	for range pingWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, _, _ := procIcmpCreateFile.Call()
			if windows.Handle(h) == windows.InvalidHandle {
				for range work {
				}
				return
			}
			defer procIcmpCloseHandle.Call(h)
			for a := range work {
				if echo(h, a, uint32(pingTimeout/time.Millisecond)) {
					mu.Lock()
					up[a] = true
					mu.Unlock()
				}
			}
		}()
	}
	tick := time.NewTicker(time.Second / pingRate)
	defer tick.Stop()
	var cancelled error
send:
	for _, a := range targets {
		select {
		case <-ctx.Done():
			cancelled = ctx.Err()
			break send
		case work <- a:
		}
		<-tick.C
	}
	close(work)
	wg.Wait()
	return up, cancelled
}

// echo sends one echo request to a on handle h and reports whether a
// replied within timeout milliseconds.
func echo(h uintptr, a netip.Addr, timeout uint32) bool {
	b := a.As4()
	dest := binary.LittleEndian.Uint32(b[:]) // IPAddr: network byte order in memory
	payload := []byte("ngcdbswp")
	// ICMP_ECHO_REPLY (40 bytes on 64-bit, 28 on 32-bit) + payload + an
	// ICMP error's worth of room.
	reply := make([]byte, 128)
	n, _, _ := procIcmpSendEcho.Call(h, uintptr(dest),
		uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)), 0,
		uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), uintptr(timeout))
	if n == 0 {
		return false
	}
	// ICMP_ECHO_REPLY: Address (4 bytes), Status (4 bytes; 0 is IP_SUCCESS).
	from := binary.LittleEndian.Uint32(reply[0:])
	status := binary.LittleEndian.Uint32(reply[4:])
	return status == 0 && from == dest
}

// readARP lists the valid entries (dynamic or static, with a hardware
// address) of Windows' IPv4 neighbour table (GetIpNetTable).
func readARP() ([]netip.Addr, error) {
	var size uint32
	r, _, _ := procGetIpNetTable.Call(0, uintptr(unsafe.Pointer(&size)), 0)
	if r != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) && r != 0 {
		return nil, fmt.Errorf("GetIpNetTable: %w", windows.Errno(r))
	}
	if size == 0 {
		return nil, nil
	}
	buf := make([]byte, size)
	if r, _, _ := procGetIpNetTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0); r != 0 {
		if windows.Errno(r) == windows.ERROR_NO_DATA {
			return nil, nil
		}
		return nil, fmt.Errorf("GetIpNetTable: %w", windows.Errno(r))
	}
	return parseIPNetTable(buf)
}

// parseIPNetTable reads a MIB_IPNETTABLE: a count, then rows of
// MIB_IPNETROW (index, physical address length, 8-byte physical address,
// IPv4 address, type), 24 bytes each. Types 3 (dynamic) and 4 (static)
// are valid entries.
func parseIPNetTable(buf []byte) ([]netip.Addr, error) {
	if len(buf) < 4 {
		return nil, errors.New("GetIpNetTable: short table")
	}
	n := int(binary.LittleEndian.Uint32(buf))
	if 4+n*24 > len(buf) {
		return nil, errors.New("GetIpNetTable: short table")
	}
	var out []netip.Addr
	for i := range n {
		row := buf[4+i*24 : 4+(i+1)*24]
		physLen := binary.LittleEndian.Uint32(row[4:])
		phys := row[8:16]
		typ := binary.LittleEndian.Uint32(row[20:])
		if typ != 3 && typ != 4 || physLen == 0 || physLen > 8 {
			continue
		}
		allZero, allOnes := true, true
		for _, b := range phys[:physLen] {
			allZero = allZero && b == 0
			allOnes = allOnes && b == 0xff
		}
		if allZero || allOnes {
			continue // incomplete, or broadcast
		}
		var ip [4]byte
		copy(ip[:], row[16:20])
		a := netip.AddrFrom4(ip)
		if a.IsMulticast() {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}
