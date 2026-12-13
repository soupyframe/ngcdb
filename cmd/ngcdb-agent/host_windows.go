// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemFirmwareTable  = kernel32.NewProc("GetSystemFirmwareTable")
	procGetLogicalProcessorInfo = kernel32.NewProc("GetLogicalProcessorInformationEx")
	procGlobalMemoryStatusEx    = kernel32.NewProc("GlobalMemoryStatusEx")
	iphlpapi                    = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTCPTable     = iphlpapi.NewProc("GetExtendedTcpTable")
)

// gatherHost reads this Windows host: identity and model from SMBIOS
// (the same values Linux reads from /sys/class/dmi/id), the OS and CPU
// from the registry, installed programs from the Uninstall keys, services
// from the service manager and the TCP table from the IP helper API. It fails only if the host name or the
// TCP table can't be read.
func gatherHost(ctx context.Context) (hostFacts, error) {
	var f hostFacts
	var err error
	if f.Hostname, err = computerName(windows.ComputerNameDnsHostname); err != nil || f.Hostname == "" {
		if f.Hostname, err = os.Hostname(); err != nil {
			return f, err
		}
	}
	// The FQDN is the computer's own DNS name (host name plus primary DNS
	// suffix). A workgroup machine has none, and the resolver is no help:
	// Docker Desktop's hosts file entries would make it host.docker.internal.
	if fq, _ := computerName(windows.ComputerNameDnsFullyQualified); strings.Contains(fq, ".") {
		f.FQDN = fq
	}

	if sys, err := readSMBIOS(); err == nil {
		f.ProductUUID, f.ProductSerial, f.Vendor, f.Model = sys.UUID, sys.Serial, sys.Vendor, sys.Product
		f.Virt = windowsVirt(sys.Vendor, sys.Product)
	} else {
		f.Unreadable = append(f.Unreadable, "product_uuid", "product_serial")
	}

	f.OS, f.Kernel = osVersion()
	f.CPUModel = regString(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString")
	f.Sockets, f.Cores, f.Threads = processors()
	f.MemoryMB = memoryMB()
	if prefixes, err := adapterAddrs(); err == nil {
		f.IPs = hostIPs(prefixes)
	}
	progs, read := installedPrograms()
	if f.TCP, err = tcpSockets(); err != nil {
		return f, fmt.Errorf("read sockets: %w", err)
	}
	f.TCPRead = true
	used := map[int]bool{}
	if svcs, err := installedServices(listenPortsByPID(f.TCP), progs, msiFileOwners(), used); err == nil {
		f.Services = svcs
	} else {
		f.Unreadable = append(f.Unreadable, "services")
	}
	if read {
		f.Packages = programPackages(progs, used)
	}
	if f.GPUs = windowsGPUs(ctx); f.GPUs == nil {
		f.Unreadable = append(f.Unreadable, "gpus")
	}
	return f, ctx.Err()
}

func computerName(kind uint32) (string, error) {
	n := uint32(256)
	buf := make([]uint16, n)
	if err := windows.GetComputerNameEx(kind, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// readSMBIOS reads the raw SMBIOS table ('RSMB' provider).
func readSMBIOS() (smbiosSystem, error) {
	const rsmb = 'R'<<24 | 'S'<<16 | 'M'<<8 | 'B'
	n, _, err := procGetSystemFirmwareTable.Call(rsmb, 0, 0, 0)
	if n == 0 {
		return smbiosSystem{}, fmt.Errorf("GetSystemFirmwareTable: %w", err)
	}
	buf := make([]byte, n)
	got, _, err := procGetSystemFirmwareTable.Call(rsmb, 0, uintptr(unsafe.Pointer(&buf[0])), n)
	if got == 0 || got > n {
		return smbiosSystem{}, fmt.Errorf("GetSystemFirmwareTable: %w", err)
	}
	return parseRawSMBIOS(buf[:got])
}

func regString(root registry.Key, path, name string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue(name)
	return strings.TrimSpace(v)
}

// osVersion reads the product name, release and build from the registry.
func osVersion() (name, kernel string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return "", ""
	}
	defer k.Close()
	product, _, _ := k.GetStringValue("ProductName")
	display, _, err := k.GetStringValue("DisplayVersion")
	if err != nil {
		display, _, _ = k.GetStringValue("ReleaseId") // before 20H2
	}
	build := 0
	if b, _, err := k.GetStringValue("CurrentBuildNumber"); err == nil {
		fmt.Sscan(b, &build)
	}
	ubr, _, _ := k.GetIntegerValue("UBR")
	v := windows.RtlGetVersion()
	return windowsOSName(product, display, build), windowsKernel(int(v.MajorVersion), int(v.MinorVersion), int(v.BuildNumber), int(ubr))
}

// processors counts sockets, cores and logical CPUs across all processor
// groups.
func processors() (sockets, cores, threads int) {
	const relationAll = 0xffff
	var n uint32
	procGetLogicalProcessorInfo.Call(relationAll, 0, uintptr(unsafe.Pointer(&n)))
	if n == 0 {
		return 0, 0, 0
	}
	buf := make([]byte, n)
	if r, _, _ := procGetLogicalProcessorInfo.Call(relationAll, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return 0, 0, 0
	}
	return parseProcessorInfo(buf[:n], int(unsafe.Sizeof(uintptr(0))))
}

// memoryMB is the physical memory Windows can use, like Linux's MemTotal.
func memoryMB() int {
	var m struct {
		Length, MemoryLoad                                               uint32
		TotalPhys, AvailPhys, TotalPageFile, AvailPageFile, TotalVirtual uint64
		AvailVirtual, AvailExtendedVirtual                               uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0
	}
	return int(m.TotalPhys / (1024 * 1024))
}

// installedPrograms reads the machine-wide Uninstall keys, 64-bit and
// 32-bit (WOW6432Node); read is false if neither can be read, which leaves
// the CI's package list alone. Per-user installs are not seen: the agent
// runs as LocalSystem.
func installedPrograms() (progs []program, read bool) {
	views := 0
	for _, view := range []struct {
		path, arch string
	}{
		{`SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, nativeArch()},
		{`SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`, "x86"},
	} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, view.path, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		k.Close()
		if err != nil {
			continue
		}
		views++
		for _, n := range names {
			sk, err := registry.OpenKey(registry.LOCAL_MACHINE, view.path+`\`+n, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			p := program{Arch: view.arch}
			p.Name, _, _ = sk.GetStringValue("DisplayName")
			p.Version, _, _ = sk.GetStringValue("DisplayVersion")
			p.Parent, _, _ = sk.GetStringValue("ParentKeyName")
			p.ReleaseType, _, _ = sk.GetStringValue("ReleaseType")
			p.Code = n
			loc, _, _ := sk.GetStringValue("InstallLocation")
			icon, _, _ := sk.GetStringValue("DisplayIcon")
			p.Location = programDir(loc, icon)
			if v, _, err := sk.GetIntegerValue("SystemComponent"); err == nil && v != 0 {
				p.SystemComponent = true
			}
			sk.Close()
			progs = append(progs, p)
		}
	}
	return progs, views > 0
}

// installedServices lists the services that are not part of Windows (see
// builtinService) from the service manager, with the access the agent
// needs and no more: enumerate, then each service's configuration for its
// executable and start type.
func installedServices(ports map[uint32][]int, progs []program, owners map[string]string, used map[int]bool) ([]hostService, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, fmt.Errorf("open service manager: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	var buf []byte
	var needed, n uint32
	for {
		var p *byte
		if len(buf) > 0 {
			p = &buf[0]
		}
		err = windows.EnumServicesStatusEx(m, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_STATE_ALL,
			p, uint32(len(buf)), &needed, &n, nil, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_MORE_DATA) || needed <= uint32(len(buf)) {
			return nil, fmt.Errorf("list services: %w", err)
		}
		buf = make([]byte, needed)
	}
	out := []hostService{}
	if n == 0 {
		return out, nil
	}
	root := os.Getenv("SystemRoot")
	for _, e := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), int(n)) {
		name := windows.UTF16PtrToString(e.ServiceName)
		path, start, ok := serviceConfig(m, e.ServiceName)
		if !ok || builtinService(path, root) {
			continue
		}
		product, version, fileVer := fileVersion(path)
		display := windows.UTF16PtrToString(e.DisplayName)
		pkg := ""
		if i := servicePackage(path, display, owners[strings.ToLower(path)], progs, root); i >= 0 {
			pkg, used[i] = strings.TrimSpace(progs[i].Name), true
		}
		out = append(out, hostService{
			Name:        name,
			DisplayName: display,
			Process:     processName(baseName(path)),
			ListenPorts: ports[e.ServiceStatusProcess.ProcessId],
			Package:     pkg,
			Product:     product,
			Version:     version,
			FileVersion: fileVer,
			State:       serviceState(e.ServiceStatusProcess.CurrentState),
			Start:       startType(start),
		})
	}
	return sortServices(out), nil
}

// fileVersion reads an executable's product name and version from its
// version resource: the ProductName and ProductVersion strings in the
// file's own language (else US English), the version falling back to
// the fixed ProductVersion numbers. Both "" if the file has none.
func fileVersion(path string) (product, version, fileVer string) {
	if p, err := registry.ExpandString(path); err == nil {
		path = p
	}
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 {
		return "", "", ""
	}
	buf := make([]byte, size)
	block := unsafe.Pointer(&buf[0])
	if windows.GetFileVersionInfo(path, 0, size, block) != nil {
		return "", "", ""
	}
	var fixed *windows.VS_FIXEDFILEINFO
	var n uint32
	if windows.VerQueryValue(block, `\`, unsafe.Pointer(&fixed), &n) == nil && fixed != nil && n >= uint32(unsafe.Sizeof(*fixed)) {
		version = fixedVersion(fixed.ProductVersionMS, fixed.ProductVersionLS)
		fileVer = fixedVersion(fixed.FileVersionMS, fixed.FileVersionLS)
	}
	langs := []string{}
	var tr *[2]uint16
	if windows.VerQueryValue(block, `\VarFileInfo\Translation`, unsafe.Pointer(&tr), &n) == nil && tr != nil && n >= 4 {
		langs = append(langs, fmt.Sprintf("%04x%04x", tr[0], tr[1]))
	}
	langs = append(langs, "040904b0", "040904e4")
	str := func(lang, key string) string {
		var p *uint16
		var n uint32
		if windows.VerQueryValue(block, `\StringFileInfo\`+lang+`\`+key, unsafe.Pointer(&p), &n) != nil || p == nil || n == 0 {
			return ""
		}
		return strings.TrimSpace(windows.UTF16PtrToString(p))
	}
	for _, l := range langs {
		if p := str(l, "ProductName"); p != "" {
			product = p
			if v := cleanVersion(str(l, "ProductVersion")); v != "" {
				version = v
			}
			break
		}
	}
	return product, version, fileVer
}

// msiComponents is where Windows Installer records, per component, the
// path each machine-wide product installed it to (value name: the packed
// product code).
const msiComponents = `SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData\S-1-5-18\Components`

// msiCache keeps the last scan: the key's last-write time changes when
// components are added or removed (an install or uninstall), and a day
// bounds what that misses (a product sharing an existing component).
var msiCache struct {
	mod, scanned time.Time
	owners       map[string]string
}

// msiFileOwners maps each executable Windows Installer installed (lower-
// cased path) to the product code that installed it, the first product
// recorded for a shared file. nil if the records can't be read. Tens of
// thousands of keys, so it is rescanned only when they change.
func msiFileOwners() map[string]string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, msiComponents, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	info, err := k.Stat()
	if err != nil {
		return nil
	}
	if msiCache.owners != nil && info.ModTime().Equal(msiCache.mod) && time.Since(msiCache.scanned) < 24*time.Hour {
		return msiCache.owners
	}
	names, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}
	owners := map[string]string{}
	for _, n := range names {
		sk, err := registry.OpenKey(k, n, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		vals, _ := sk.ReadValueNames(-1)
		for _, v := range vals {
			code, ok := productCode(v)
			if !ok {
				continue
			}
			path, _, err := sk.GetStringValue(v)
			if err != nil {
				continue
			}
			path = strings.ToLower(path)
			if _, seen := owners[path]; !seen && strings.HasSuffix(path, ".exe") {
				owners[path] = code
			}
		}
		sk.Close()
	}
	msiCache.mod, msiCache.scanned, msiCache.owners = info.ModTime(), time.Now(), owners
	return owners
}

// serviceConfig reads one service's executable path and start type; ok is
// false if it can't be read (the service was removed in between, say).
func serviceConfig(m windows.Handle, name *uint16) (path string, start uint32, ok bool) {
	h, err := windows.OpenService(m, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return "", 0, false
	}
	defer windows.CloseServiceHandle(h)
	var needed uint32
	buf := make([]byte, 1024)
	for range 4 {
		cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
		err = windows.QueryServiceConfig(h, cfg, uint32(len(buf)), &needed)
		if err == nil {
			return imagePath(windows.UTF16PtrToString(cfg.BinaryPathName)), cfg.StartType, true
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || needed <= uint32(len(buf)) {
			return "", 0, false
		}
		buf = make([]byte, needed)
	}
	return "", 0, false
}

// tcpSockets reads the IPv4 and IPv6 TCP tables with their owning
// processes, named from a process snapshot (best effort: a process that
// exited in between has no name).
func tcpSockets() ([]socket, error) {
	names, _ := processNames()
	var out []socket
	for _, af := range []struct {
		family uint32
		v6     bool
	}{{windows.AF_INET, false}, {windows.AF_INET6, true}} {
		buf, err := extendedTCPTable(af.family)
		if err != nil {
			return nil, err
		}
		out = append(out, parseTCPTable(buf, af.v6, names)...)
	}
	return out, nil
}

// extendedTCPTable calls GetExtendedTcpTable(TCP_TABLE_OWNER_PID_ALL),
// growing the buffer while the table grows under it.
func extendedTCPTable(family uint32) ([]byte, error) {
	const ownerPIDAll = 5
	size := uint32(16 * 1024)
	for range 8 {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTCPTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0,
			uintptr(family), ownerPIDAll, 0)
		switch windows.Errno(r) {
		case 0:
			return buf[:size], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += 4096
			continue
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable: %w", windows.Errno(r))
		}
	}
	return nil, errors.New("GetExtendedTcpTable: the table kept growing")
}

// processNames maps running PIDs to executable names.
func processNames() (map[uint32]string, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	names := map[uint32]string{}
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		names[e.ProcessID] = windows.UTF16ToString(e.ExeFile[:])
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return names, err
	}
	return names, nil
}

// Values of IP_ADAPTER_UNICAST_ADDRESS.SuffixOrigin and OperStatus used.
const (
	suffixOriginRandom = 5 // a temporary IPv6 address (privacy extensions)
	ifOperStatusUp     = 1
)

// adapterAddrs lists the addresses of adapters that are up, leaving out
// local virtual networks (skipInterface), temporary IPv6 addresses (they
// change daily, which would rewrite ip_addresses every day) and deprecated
// ones.
func adapterAddrs() ([]netip.Prefix, error) {
	size := uint32(16 * 1024)
	var buf []byte
	for range 8 {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC,
			windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			return nil, fmt.Errorf("GetAdaptersAddresses: %w", err)
		}
		buf = nil
	}
	if buf == nil {
		return nil, errors.New("GetAdaptersAddresses: the list kept growing")
	}
	var out []netip.Prefix
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		if a.OperStatus != ifOperStatusUp || skipInterface(windows.UTF16PtrToString(a.FriendlyName)) {
			continue
		}
		for u := a.FirstUnicastAddress; u != nil; u = u.Next {
			if u.SuffixOrigin == suffixOriginRandom || u.PreferredLifetime == 0 {
				continue
			}
			if p, ok := adapterPrefix(u.Address.IP(), u.OnLinkPrefixLength); ok {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// guidDisplayClass is the display adapters' device setup class.
var guidDisplayClass = windows.GUID{Data1: 0x4d36e968, Data2: 0xe325, Data3: 0x11ce,
	Data4: [8]byte{0xbf, 0xc1, 0x08, 0x00, 0x2b, 0xe1, 0x03, 0x18}}

// displayAdapters lists the present display adapters (SetupAPI, so a card
// removed from the machine, whose keys stay in the registry, is not
// listed), with their driver key's name, version and memory.
func displayAdapters() ([]winDisplayAdapter, error) {
	set, err := windows.SetupDiGetClassDevsEx(&guidDisplayClass, "", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return nil, err
	}
	defer set.Close()
	var out []winDisplayAdapter
	for i := 0; ; i++ {
		data, err := set.EnumDeviceInfo(i)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			break
		}
		if err != nil {
			continue
		}
		var a winDisplayAdapter
		if a.InstanceID, err = set.DeviceInstanceID(data); err != nil {
			continue
		}
		if v, err := set.DeviceRegistryProperty(data, windows.SPDRP_LOCATION_INFORMATION); err == nil {
			a.Location, _ = v.(string)
		}
		if h, err := set.OpenDevRegKey(data, windows.DICS_FLAG_GLOBAL, 0, windows.DIREG_DRV, windows.KEY_READ); err == nil {
			k := registry.Key(h)
			a.DriverDesc, _, _ = k.GetStringValue("DriverDesc")
			a.Provider, _, _ = k.GetStringValue("ProviderName")
			a.DriverVersion, _, _ = k.GetStringValue("DriverVersion")
			a.MemoryBytes = adapterMemory(k)
			k.Close()
		}
		out = append(out, a)
	}
	return out, nil
}

// adapterMemory reads the dedicated memory the driver records: the 64-bit
// value first (the 32-bit one stops at 4 GB), stored as a QWORD, DWORD or
// binary depending on the driver.
func adapterMemory(k registry.Key) uint64 {
	for _, name := range []string{"HardwareInformation.qwMemorySize", "HardwareInformation.MemorySize"} {
		if n, _, err := k.GetIntegerValue(name); err == nil && n > 0 {
			return n
		}
		if b, _, err := k.GetBinaryValue(name); err == nil && len(b) > 0 {
			var n uint64
			for i := len(b) - 1; i >= 0 && i < 8; i-- {
				n = n<<8 | uint64(b[i])
			}
			if n > 0 {
				return n
			}
		}
	}
	return 0
}

// windowsGPUs lists the GPUs among the display adapters, with nvidia-smi's
// details laid over; nil if the adapters can't be listed.
func windowsGPUs(ctx context.Context) []hostGPU {
	adapters, err := displayAdapters()
	if err != nil {
		return nil
	}
	gpus := []hostGPU{}
	for _, a := range adapters {
		if g, ok := windowsGPU(a); ok {
			gpus = append(gpus, g)
		}
	}
	return addNvidiaSMI(gpus, nvidiaSMI(ctx, execRun))
}
