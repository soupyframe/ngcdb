// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// rawSMBIOS builds a GetSystemFirmwareTable('RSMB') buffer for SMBIOS
// major.minor holding the given structures.
func rawSMBIOS(major, minor byte, structs ...[]byte) []byte {
	var table []byte
	for _, s := range structs {
		table = append(table, s...)
	}
	table = append(table, 127, 4, 0xff, 0xff, 0, 0) // end of table
	head := []byte{0, major, minor, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(head[4:], uint32(len(table)))
	return append(head, table...)
}

// smbiosStruct is a structure: header, formatted area, strings.
func smbiosStruct(typ byte, formatted []byte, strs ...string) []byte {
	b := append([]byte{typ, byte(4 + len(formatted)), 0, 0}, formatted...)
	for _, s := range strs {
		b = append(append(b, s...), 0)
	}
	if len(strs) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}

func TestParseRawSMBIOS(t *testing.T) {
	bios := smbiosStruct(0, []byte{1, 2, 0, 0}, "SeaBIOS", "rel-1.16")
	uuid := []byte{0x78, 0x56, 0x34, 0x12, 0xbc, 0x9a, 0xf0, 0xde, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	system := func(uuid []byte) []byte {
		f := append([]byte{1, 2, 0, 3}, uuid...) // vendor, product, version none, serial
		return smbiosStruct(1, append(f, 6), "QEMU", "Standard PC (Q35 + ICH9, 2009)", "SN-0001")
	}

	s, err := parseRawSMBIOS(rawSMBIOS(3, 0, bios, system(uuid)))
	require.NoError(t, err)
	assert.Equal(t, smbiosSystem{Vendor: "QEMU", Product: "Standard PC (Q35 + ICH9, 2009)", Serial: "SN-0001",
		UUID: "12345678-9abc-def0-0123-456789abcdef"}, s, "2.6 and later: first three fields little-endian, as Linux shows it")

	s, err = parseRawSMBIOS(rawSMBIOS(2, 4, system(uuid)))
	require.NoError(t, err)
	assert.Equal(t, "78563412-bc9a-f0de-0123-456789abcdef", s.UUID, "before 2.6: bytes in order")

	s, err = parseRawSMBIOS(rawSMBIOS(3, 0, system(make([]byte, 16))))
	require.NoError(t, err)
	assert.Empty(t, s.UUID, "all zeros: not set")

	_, err = parseRawSMBIOS(rawSMBIOS(3, 0, bios))
	assert.Error(t, err)
	_, err = parseRawSMBIOS([]byte{1, 2})
	assert.Error(t, err)
}

func tcpRow(state uint32, local string, lport int, remote string, rport int, pid uint32) []byte {
	row := make([]byte, tcpRowSize)
	binary.LittleEndian.PutUint32(row[0:], state)
	a := netip.MustParseAddr(local).As4()
	copy(row[4:], a[:])
	binary.BigEndian.PutUint16(row[8:], uint16(lport))
	r := netip.MustParseAddr(remote).As4()
	copy(row[12:], r[:])
	binary.BigEndian.PutUint16(row[16:], uint16(rport))
	binary.LittleEndian.PutUint32(row[20:], pid)
	return row
}

func tcp6Row(state uint32, local string, lport int, remote string, rport int, pid uint32) []byte {
	row := make([]byte, tcp6RowSize)
	a := netip.MustParseAddr(local).As16()
	copy(row[0:], a[:])
	binary.BigEndian.PutUint16(row[20:], uint16(lport))
	r := netip.MustParseAddr(remote).As16()
	copy(row[24:], r[:])
	binary.BigEndian.PutUint16(row[44:], uint16(rport))
	binary.LittleEndian.PutUint32(row[48:], state)
	binary.LittleEndian.PutUint32(row[52:], pid)
	return row
}

func table(rows ...[]byte) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(len(rows)))
	for _, r := range rows {
		b = append(b, r...)
	}
	return b
}

func TestParseTCPTable(t *testing.T) {
	names := map[uint32]string{100: "postgres.exe", 200: "java.EXE", 4: "System"}
	v4 := parseTCPTable(table(
		tcpRow(mibTCPListen, "0.0.0.0", 5432, "0.0.0.0", 0, 100),
		tcpRow(mibTCPEstablished, "192.0.2.11", 49700, "192.0.2.21", 5432, 200),
		tcpRow(11, "192.0.2.11", 49701, "192.0.2.21", 5432, 200), // TIME_WAIT: skipped
		tcpRow(mibTCPListen, "0.0.0.0", 445, "0.0.0.0", 0, 4),
	), false, names)
	assert.Equal(t, []socket{
		{Listen: true, LocalAddr: netip.MustParseAddr("0.0.0.0"), LocalPort: 5432, Process: "postgres", PID: 100},
		{LocalAddr: netip.MustParseAddr("192.0.2.11"), LocalPort: 49700, RemoteAddr: netip.MustParseAddr("192.0.2.21"), RemotePort: 5432, Process: "java", PID: 200},
		{Listen: true, LocalAddr: netip.MustParseAddr("0.0.0.0"), LocalPort: 445, Process: "System", PID: 4},
	}, v4)

	v6 := parseTCPTable(append(table(
		tcp6Row(mibTCPListen, "::", 5432, "::", 0, 100),
		tcp6Row(mibTCPEstablished, "2001:db8::11", 49800, "2001:db8::21", 443, 999),
	), 1, 2, 3), true, names) // trailing bytes of a torn row are ignored
	assert.Equal(t, []socket{
		{Listen: true, LocalAddr: netip.MustParseAddr("::"), LocalPort: 5432, Process: "postgres", PID: 100},
		{LocalAddr: netip.MustParseAddr("2001:db8::11"), LocalPort: 49800, RemoteAddr: netip.MustParseAddr("2001:db8::21"), RemotePort: 443, PID: 999},
	}, v6, "a PID with no name has no process")

	short := table(tcpRow(mibTCPListen, "0.0.0.0", 22, "0.0.0.0", 0, 1))
	binary.LittleEndian.PutUint32(short, 5) // claims more rows than it holds
	assert.Len(t, parseTCPTable(short, false, nil), 1)
	assert.Nil(t, parseTCPTable(nil, false, nil))
}

func TestParseProcessorInfo(t *testing.T) {
	rec := func(rel uint32, size int, mask uint64) []byte {
		b := make([]byte, size)
		binary.LittleEndian.PutUint32(b[0:], rel)
		binary.LittleEndian.PutUint32(b[4:], uint32(size))
		if rel == relationProcessorCore {
			binary.LittleEndian.PutUint64(b[32:], mask)
		}
		return b
	}
	var buf []byte
	buf = append(buf, rec(relationProcessorPackage, 80, 0)...)
	for i := 0; i < 4; i++ { // four hyperthreaded cores
		buf = append(buf, rec(relationProcessorCore, 48, 0b11<<(2*i))...)
	}
	buf = append(buf, rec(2, 56, 0)...) // a cache record
	buf = append(buf, rec(relationProcessorPackage, 80, 0)...)
	buf = append(buf, rec(relationProcessorCore, 48, 0b1<<8)...)
	sockets, cores, threads := parseProcessorInfo(buf, 8)
	assert.Equal(t, []int{2, 5, 9}, []int{sockets, cores, threads})

	s, c, th := parseProcessorInfo(append(buf, 0, 0, 0, 0, 0xff, 0, 0, 0), 8) // a record running past the end
	assert.Equal(t, []int{2, 5, 9}, []int{s, c, th})
}

func TestWindowsFacts(t *testing.T) {
	assert.Equal(t, "Windows 11 Pro 23H2", windowsOSName("Windows 10 Pro", "23H2", 22631))
	assert.Equal(t, "Windows 10 Pro 22H2", windowsOSName("Windows 10 Pro", "22H2", 19045))
	assert.Equal(t, "Windows Server 2022 Standard 21H2", windowsOSName("Windows Server 2022 Standard", "21H2", 20348))
	assert.Equal(t, "Windows Server 2016 Standard", windowsOSName("Windows Server 2016 Standard", "", 14393))

	assert.Equal(t, "10.0.20348.2700", windowsKernel(10, 0, 20348, 2700))
	assert.Equal(t, "6.3.9600", windowsKernel(6, 3, 9600, 0))
	assert.Empty(t, windowsKernel(0, 0, 0, 0))

	for vendor, want := range map[[2]string]string{
		{"QEMU", "Standard PC (i440FX + PIIX, 1996)"}: "kvm",
		{"Red Hat", "KVM"}:                            "kvm",
		{"VMware, Inc.", "VMware7,1"}:                 "vmware",
		{"Microsoft Corporation", "Virtual Machine"}:  "microsoft",
		{"Microsoft Corporation", "Surface Laptop 5"}: "none",
		{"Xen", "HVM domU"}:                           "xen",
		{"innotek GmbH", "VirtualBox"}:                "oracle",
		{"Dell Inc.", "PowerEdge R650"}:               "none",
		{"", ""}:                                      "",
	} {
		assert.Equal(t, want, windowsVirt(vendor[0], vendor[1]), vendor)
	}
	assert.Equal(t, "vm", hostType(hostFacts{Virt: windowsVirt("QEMU", "Standard PC")}, ""), "a Proxmox guest is a vm, as on Linux")
	assert.Equal(t, "vm", hostType(hostFacts{Virt: windowsVirt("Microsoft Corporation", "Virtual Machine")}, ""), "a Hyper-V guest (every Azure VM) is a vm")
	assert.Equal(t, "server", hostType(hostFacts{Virt: windowsVirt("Dell Inc.", "PowerEdge R650")}, ""))

	assert.Equal(t, "postgres", processName("postgres.exe"))
	assert.Equal(t, "System", processName("System"))
	assert.Equal(t, ".exe", processName(".exe"))
}

func TestProgramPackages(t *testing.T) {
	pkgs := programPackages([]program{
		{Name: "PostgreSQL 16 ", Version: "16.4-1", Arch: "x64"},
		{Name: "7-Zip 23.01 (x64)", Version: "23.01", Arch: "x64"},
		{Name: "7-Zip 23.01 (x64)", Version: "23.01", Arch: "x64"}, // listed twice
		{Name: "Notepad++ (32-bit x86)", Version: "8.6.9", Arch: "x86"},
		{Name: "Microsoft Visual C++ 2022 X64 Minimum Runtime", Version: "14.40.33810", Arch: "x64", SystemComponent: true},
		{Name: "Security Update for Example (KB0000001)", Version: "1", Arch: "x64", Parent: "Example"},
		{Name: "Hotfix for Example", Version: "1", Arch: "x64", ReleaseType: "Hotfix"},
		{Name: "No version", Arch: "x64"},
		{Name: "", Version: "1.0", Arch: "x64"},
	}, map[int]bool{4: true, 5: true}) // a service runs from the hidden runtime; the update doesn't count
	assert.Equal(t, []ingest.Package{
		{Name: "7-Zip 23.01 (x64)", Version: "23.01", Arch: "x64"},
		{Name: "Microsoft Visual C++ 2022 X64 Minimum Runtime", Version: "14.40.33810", Arch: "x64"},
		{Name: "Notepad++ (32-bit x86)", Version: "8.6.9", Arch: "x86"},
		{Name: "PostgreSQL 16", Version: "16.4-1", Arch: "x64"},
	}, pkgs)
	assert.NotNil(t, programPackages(nil, nil), "none installed is an empty list, not unknown")
}

func TestAdapterPrefix(t *testing.T) {
	p, ok := adapterPrefix(netip.MustParseAddr("192.0.2.116").AsSlice(), 24)
	require.True(t, ok)
	assert.Equal(t, "192.0.2.116/24", p.String(), "the host's own address, not the network's")
	assert.Equal(t, []string{"192.0.2.116"}, hostIPs([]netip.Prefix{p}))

	mapped := netip.AddrFrom16(netip.MustParseAddr("::ffff:192.0.2.116").As16()).AsSlice()
	p, ok = adapterPrefix(mapped, 24)
	require.True(t, ok)
	assert.Equal(t, "192.0.2.116/24", p.String(), "IPv4 given in 16 bytes, as Windows' sockaddr can")

	p, ok = adapterPrefix(netip.MustParseAddr("2001:db8::4736:d38a").AsSlice(), 64)
	require.True(t, ok)
	assert.Equal(t, "2001:db8::4736:d38a/64", p.String())

	_, ok = adapterPrefix(netip.MustParseAddr("192.0.2.116").AsSlice(), 40)
	assert.False(t, ok, "a prefix longer than the address")
	_, ok = adapterPrefix([]byte{1, 2, 3}, 8)
	assert.False(t, ok)
}
