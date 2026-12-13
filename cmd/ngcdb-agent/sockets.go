// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// socket is one TCP socket from /proc/net/tcp or tcp6: a listener, or an
// established connection with its far end. The parsing comes from
// trajectory's Linux collector.
type socket struct {
	Listen     bool
	LocalAddr  netip.Addr
	LocalPort  int
	RemoteAddr netip.Addr // established only
	RemotePort int
	Inode      string
	Process    string // the owning process's name, when it could be found
	PID        uint32 // the owning process, when it could be found
}

// Kernel socket states (include/net/tcp_states.h); others are skipped.
const (
	stateEstablished = "01"
	stateListen      = "0A"
)

// parseProcNet parses /proc/net/tcp or tcp6, keeping LISTEN and
// ESTABLISHED rows. Rows that don't parse are skipped: a torn read of a
// live /proc file is normal.
func parseProcNet(r io.Reader) ([]socket, error) {
	var out []socket
	sc := bufio.NewScanner(r)
	header := true
	for sc.Scan() {
		if header {
			header = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		state := strings.ToUpper(f[3])
		if state != stateListen && state != stateEstablished {
			continue
		}
		la, lp, err := decodeHexAddr(f[1])
		if err != nil {
			continue
		}
		s := socket{Listen: state == stateListen, LocalAddr: la, LocalPort: lp, Inode: f[9]}
		if !s.Listen {
			if s.RemoteAddr, s.RemotePort, err = decodeHexAddr(f[2]); err != nil {
				continue
			}
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("parse proc net: %w", err)
	}
	return out, nil
}

// decodeHexAddr decodes "<hex addr>:<hex port>" as /proc/net/tcp[6] writes
// it: "0100007F:1F90" is 127.0.0.1:8080. Each 4-byte word of the address
// is little-endian; IPv4-mapped IPv6 addresses come back as IPv4.
func decodeHexAddr(field string) (netip.Addr, int, error) {
	addrHex, portHex, ok := strings.Cut(field, ":")
	if !ok {
		return netip.Addr{}, 0, fmt.Errorf("malformed address %q", field)
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.Addr{}, 0, fmt.Errorf("malformed port in %q", field)
	}
	raw, err := hex.DecodeString(addrHex)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.Addr{}, 0, fmt.Errorf("malformed address in %q", field)
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	a, _ := netip.AddrFromSlice(raw)
	return a.Unmap(), int(port), nil
}

// sockets reads the host's TCP sockets and names their processes where it
// can (all of them when run as root).
func (h linuxHost) sockets() ([]socket, error) {
	var all []socket
	for _, name := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(h.Root, "proc", "net", name))
		if os.IsNotExist(err) && name == "tcp6" {
			continue // IPv6 disabled
		}
		if err != nil {
			return nil, err
		}
		s, err := parseProcNet(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		all = append(all, s...)
	}
	owners := h.SocketOwners
	if owners == nil {
		owners = h.procSocketOwners
	}
	names := owners()
	for i := range all {
		o := names[all[i].Inode]
		all[i].Process, all[i].PID = o.Name, o.PID
	}
	return all, nil
}

// sockOwner is a process that holds a socket.
type sockOwner struct {
	Name string
	PID  uint32
}

// procSocketOwners maps socket inodes to processes by reading the
// /proc/<pid>/fd links. Processes that exit mid-scan, or that this process
// may not read, are skipped: a partial map only leaves names out.
func (h linuxHost) procSocketOwners() map[string]sockOwner {
	proc := filepath.Join(h.Root, "proc")
	out := map[string]sockOwner{}
	dirs, err := os.ReadDir(proc)
	if err != nil {
		return out
	}
	for _, d := range dirs {
		pid, err := strconv.ParseUint(d.Name(), 10, 32)
		if err != nil {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(proc, d.Name(), "fd"))
		if err != nil {
			continue
		}
		comm := ""
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(proc, d.Name(), "fd", fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := strings.CutPrefix(link, "socket:[")
			if !ok {
				continue
			}
			if comm == "" {
				b, err := os.ReadFile(filepath.Join(proc, d.Name(), "comm"))
				if err != nil {
					break
				}
				comm = strings.TrimSpace(string(b))
			}
			out[strings.TrimSuffix(inode, "]")] = sockOwner{Name: comm, PID: uint32(pid)}
		}
	}
	return out
}
