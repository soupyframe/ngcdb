// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/binary"
	"math/bits"
	"net/netip"
	"runtime"
	"strconv"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// This file holds the Windows collector's parsing and rules, kept free of
// system calls so they are tested on every platform; host_windows.go does
// the reading.

// MIB_TCP_STATE values (tcpmib.h) kept; others are skipped.
const (
	mibTCPListen      = 2
	mibTCPEstablished = 5
)

// Row sizes of MIB_TCPROW_OWNER_PID and MIB_TCP6ROW_OWNER_PID.
const (
	tcpRowSize  = 24
	tcp6RowSize = 56
)

// parseTCPTable parses a MIB_TCPTABLE_OWNER_PID (IPv4) or, with v6, a
// MIB_TCP6TABLE_OWNER_PID buffer from GetExtendedTcpTable, keeping LISTEN
// and ESTABLISHED rows; names maps owning PIDs to process names. The
// layout comes from trajectory's Windows collector.
func parseTCPTable(buf []byte, v6 bool, names map[uint32]string) []socket {
	if len(buf) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(buf[0:4]))
	size := tcpRowSize
	if v6 {
		size = tcp6RowSize
	}
	var out []socket
	for i := 0; i < n; i++ {
		off := 4 + i*size
		if off+size > len(buf) {
			break
		}
		row := buf[off : off+size]
		var state, pid uint32
		var s socket
		if v6 {
			state, pid = le32(row[48:52]), le32(row[52:56])
			s.LocalAddr, s.LocalPort = addr16(row[0:16]), decodePort(row[20:24])
			s.RemoteAddr, s.RemotePort = addr16(row[24:40]), decodePort(row[44:48])
		} else {
			state, pid = le32(row[0:4]), le32(row[20:24])
			s.LocalAddr, s.LocalPort = netip.AddrFrom4([4]byte(row[4:8])), decodePort(row[8:12])
			s.RemoteAddr, s.RemotePort = netip.AddrFrom4([4]byte(row[12:16])), decodePort(row[16:20])
		}
		switch state {
		case mibTCPListen:
			s.Listen = true
			s.RemoteAddr, s.RemotePort = netip.Addr{}, 0
		case mibTCPEstablished:
		default:
			continue
		}
		s.Process = processName(names[pid])
		s.PID = pid
		out = append(out, s)
	}
	return out
}

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func addr16(b []byte) netip.Addr { return netip.AddrFrom16([16]byte(b)).Unmap() }

// decodePort reads a DWORD port field: the port is in network byte order
// in its first two bytes.
func decodePort(b []byte) int { return int(binary.BigEndian.Uint16(b[0:2])) }

// processName drops ".exe", so a Windows process is named as on Linux
// ("postgres", not "postgres.exe") and endpoints find the same-name
// application.
func processName(exe string) string {
	if len(exe) > 4 && strings.EqualFold(exe[len(exe)-4:], ".exe") {
		return exe[:len(exe)-4]
	}
	return exe
}

// Relationship types in SYSTEM_LOGICAL_PROCESSOR_INFORMATION_EX records.
const (
	relationProcessorCore    = 0
	relationProcessorPackage = 3
)

// parseProcessorInfo counts sockets, physical cores and logical CPUs in a
// GetLogicalProcessorInformationEx(RelationAll) buffer. Each record starts
// with its relationship and size; a core record's PROCESSOR_RELATIONSHIP
// has its first GROUP_AFFINITY mask (ptrSize bytes) at offset 32, whose
// bits are the core's logical CPUs.
func parseProcessorInfo(buf []byte, ptrSize int) (sockets, cores, threads int) {
	for off := 0; off+8 <= len(buf); {
		rel, size := le32(buf[off:off+4]), int(le32(buf[off+4:off+8]))
		if size < 8 || off+size > len(buf) {
			break
		}
		switch rel {
		case relationProcessorPackage:
			sockets++
		case relationProcessorCore:
			cores++
			if m := off + 32; m+ptrSize <= off+size {
				if ptrSize == 8 {
					threads += bits.OnesCount64(binary.LittleEndian.Uint64(buf[m : m+8]))
				} else {
					threads += bits.OnesCount32(le32(buf[m : m+4]))
				}
			}
		}
		off += size
	}
	return sockets, cores, threads
}

// windowsOSName is the product name and release, for example
// "Windows Server 2022 Standard 21H2". Windows 11 still calls itself
// "Windows 10" in the registry; build 22000 and later is 11.
func windowsOSName(product, displayVersion string, build int) string {
	if rest, ok := strings.CutPrefix(product, "Windows 10"); ok && build >= 22000 {
		product = "Windows 11" + rest
	}
	return strings.TrimSpace(product + " " + displayVersion)
}

// windowsKernel is the NT version with build and revision, for example
// "10.0.20348.2700".
func windowsKernel(major, minor, build, ubr int) string {
	if major == 0 && build == 0 {
		return ""
	}
	v := strconv.Itoa(major) + "." + strconv.Itoa(minor) + "." + strconv.Itoa(build)
	if ubr > 0 {
		v += "." + strconv.Itoa(ubr)
	}
	return v
}

// windowsVirt names the hypervisor from the SMBIOS vendor and model, with
// systemd-detect-virt's names so vm-or-server is decided as on Linux
// (any hypervisor guest, such as a Proxmox or Azure VM, is a vm).
func windowsVirt(vendor, model string) string {
	v, m := strings.ToLower(vendor), strings.ToLower(model)
	switch {
	case v == "qemu" || strings.Contains(m, "kvm"):
		return "kvm"
	case strings.Contains(v, "vmware"):
		return "vmware"
	case v == "microsoft corporation" && strings.Contains(m, "virtual machine"):
		return "microsoft"
	case strings.Contains(v, "xen") || strings.Contains(m, "hvm domu"):
		return "xen"
	case strings.Contains(v, "innotek") || strings.Contains(m, "virtualbox"):
		return "oracle"
	case strings.Contains(v, "amazon"):
		return "amazon"
	case v == "" && m == "":
		return ""
	}
	return "none"
}

// program is one entry under an Uninstall registry key: what "Installed
// apps" (Programs and Features) lists.
type program struct {
	Name, Version   string
	SystemComponent bool   // hidden from the list
	Parent          string // ParentKeyName: an update of another entry
	ReleaseType     string // "Update", "Hotfix", "Security Update", ...
	Arch            string // from the registry view it was found in
	// Code is the uninstall key's name: an MSI product's code
	// ("{7F4C…}"), which Windows Installer's file records name.
	Code string
	// Location is the folder it is installed in: InstallLocation, else
	// the folder of DisplayIcon (MSI installs often leave the first
	// empty); see programDir. Services are linked to programs by it.
	Location string
}

// listed reports whether the installed-apps list shows p, and so whether
// it is one of the host's packages.
func (p program) listed() bool {
	return p.product() && !p.SystemComponent
}

// product reports whether p is installed software with a name and version
// of its own, shown or hidden: not an update of another entry. A hidden
// one (SystemComponent, as MSI parts of a suite often are) is a package
// only when a service runs from it.
func (p program) product() bool {
	if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Version) == "" || p.Parent != "" {
		return false
	}
	switch strings.ToLower(p.ReleaseType) {
	case "update", "hotfix", "security update", "service pack":
		return false
	}
	return true
}

// transposeGUID converts between a GUID's hex digits in order and the
// "packed" form Windows Installer keeps in the registry: the first three
// groups reversed, the last eight bytes with each byte's two digits
// swapped. The transform is its own inverse. ok is false unless s is 32
// hex digits.
func transposeGUID(s string) (string, bool) {
	if len(s) != 32 || strings.Trim(strings.ToLower(s), "0123456789abcdef") != "" {
		return "", false
	}
	rev := func(x string) string {
		b := []byte(x)
		for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
			b[i], b[j] = b[j], b[i]
		}
		return string(b)
	}
	out := rev(s[0:8]) + rev(s[8:12]) + rev(s[12:16])
	for i := 16; i < 32; i += 2 {
		out += string([]byte{s[i+1], s[i]})
	}
	return strings.ToUpper(out), true
}

// productCode turns a packed product code (a value name under a Windows
// Installer component key) into the "{XXXXXXXX-…}" form uninstall keys
// are named by. ok is false for anything else, and for the all-zero code
// that marks a shared or permanent component.
func productCode(packed string) (string, bool) {
	g, ok := transposeGUID(packed)
	if !ok || strings.Trim(g, "0") == "" {
		return "", false
	}
	return "{" + g[0:8] + "-" + g[8:12] + "-" + g[12:16] + "-" + g[16:20] + "-" + g[20:32] + "}", true
}

// programDir is where an uninstall entry's program lives: InstallLocation,
// else the folder of DisplayIcon (`"C:\…\app.exe",0` or a bare path).
func programDir(installLocation, displayIcon string) string {
	if d := strings.Trim(strings.TrimSpace(installLocation), `"`); d != "" {
		return d
	}
	icon := strings.TrimSpace(displayIcon)
	if i := strings.LastIndexByte(icon, ','); i > 0 && strings.Trim(icon[i+1:], " -0123456789") == "" {
		icon = icon[:i]
	}
	icon = strings.Trim(strings.TrimSpace(icon), `"`)
	if i := strings.LastIndexAny(icon, `\/`); i > 0 {
		return icon[:i]
	}
	return ""
}

// dirKey normalises a Windows folder for prefix tests: lower case,
// backslashes, one trailing backslash.
func dirKey(d string) string {
	return strings.TrimRight(strings.ToLower(strings.ReplaceAll(d, "/", `\`)), `\`) + `\`
}

// specificDir reports whether a folder names one product rather than a
// place many share: at least two levels below the drive
// (C:\Program Files\Vendor), and not under the Windows folder.
func specificDir(key, systemRoot string) bool {
	if systemRoot != "" && strings.HasPrefix(key, dirKey(systemRoot)) {
		return false
	}
	rest := key
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		rest = rest[i+1:]
	}
	return strings.Count(strings.Trim(rest, `\`), `\`) >= 1
}

// servicePackage is the index in progs of the installed program a
// service's executable belongs to, or -1. In order:
//  1. owner, the MSI product Windows Installer records as installing the
//     file (msiOwners), even if hidden from the installed-apps list:
//     that is how a suite installs its server parts;
//  2. the listed program whose folder holds the path, the most specific
//     folder winning (InstallLocation or DisplayIcon, see programDir);
//  3. the one program, shown or hidden, named exactly like the service
//     (ignoring case), for installers that record neither.
func servicePackage(exePath, displayName, owner string, progs []program, systemRoot string) int {
	if owner != "" {
		for i, p := range progs {
			if p.product() && strings.EqualFold(p.Code, owner) {
				return i
			}
		}
	}
	path := strings.ToLower(strings.ReplaceAll(exePath, "/", `\`))
	best, bestLen := -1, 0
	for i, p := range progs {
		if p.Location == "" || !p.listed() {
			continue
		}
		key := dirKey(p.Location)
		if !specificDir(key, systemRoot) || !strings.HasPrefix(path, key) || len(key) <= bestLen {
			continue
		}
		best, bestLen = i, len(key)
	}
	if best >= 0 {
		return best
	}
	name := strings.TrimSpace(displayName)
	match := -1
	for i, p := range progs {
		if name == "" || !p.product() || !strings.EqualFold(strings.TrimSpace(p.Name), name) {
			continue
		}
		if match >= 0 {
			return -1 // two programs with the name: don't guess
		}
		match = i
	}
	return match
}

// programPackages turns uninstall entries into packages: the ones the
// installed-apps list shows (not system components, updates or entries
// without a version), plus the hidden ones a service runs from (used, by
// index), deduplicated and sorted. The Uninstall keys are the source, not
// WMI's Win32_Product, which lists MSI installs only and makes Windows
// Installer check (and sometimes repair) every one of them.
func programPackages(progs []program, used map[int]bool) []ingest.Package {
	pkgs := []ingest.Package{}
	for i, p := range progs {
		if !p.listed() && !(used[i] && p.product()) {
			continue
		}
		pkgs = appendPackage(pkgs, ingest.Package{Name: strings.TrimSpace(p.Name), Version: strings.TrimSpace(p.Version), Arch: p.Arch})
	}
	return sortPackages(pkgs)
}

// nativeArch is the Windows name for the architecture of 64-bit programs.
func nativeArch() string {
	if runtime.GOARCH == "amd64" {
		return "x64"
	}
	return runtime.GOARCH
}

// adapterPrefix is an adapter's address with its on-link prefix length,
// keeping the host's own address: netip.Addr.Prefix would zero the host
// bits and report the subnet's network address instead.
func adapterPrefix(ip []byte, bits uint8) (netip.Prefix, bool) {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Prefix{}, false
	}
	p := netip.PrefixFrom(a.Unmap(), int(bits))
	return p, p.IsValid()
}
