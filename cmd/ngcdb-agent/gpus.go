// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// hostGPU is one GPU as the agent reports it (the infra pack's gpus
// items). Empty fields are left out.
type hostGPU struct {
	Vendor        string `json:"vendor,omitempty"`
	Model         string `json:"model,omitempty"`
	PCIAddress    string `json:"pci_address,omitempty"`
	PCIID         string `json:"pci_id,omitempty"`
	MemoryMB      int    `json:"memory_mb,omitempty"`
	Driver        string `json:"driver,omitempty"`
	DriverVersion string `json:"driver_version,omitempty"`
	Serial        string `json:"serial,omitempty"`
	UUID          string `json:"uuid,omitempty"`
}

// notGPUVendors are PCI vendors whose display adapters are not GPUs: a
// server's management controller (BMC) VGA and the adapters hypervisors
// emulate for a VM. A passed-through card in a VM keeps its own vendor.
var notGPUVendors = map[string]bool{
	"1a03": true, // ASPEED (BMC)
	"102b": true, // Matrox (G200 on many servers' BMCs)
	"19a2": true, // Emulex (Pilot BMC VGA)
	"1234": true, // QEMU standard VGA (Bochs)
	"1b36": true, // Red Hat (QXL)
	"1af4": true, // virtio-gpu
	"1013": true, // Cirrus Logic (emulated)
	"15ad": true, // VMware SVGA
	"80ee": true, // VirtualBox
	"1414": true, // Microsoft Hyper-V
	"5853": true, // Xen
}

// vendorNames are the short names of the common GPU vendors; others take
// the PCI ID database's name.
var vendorNames = map[string]string{"10de": "NVIDIA", "1002": "AMD", "8086": "Intel"}

// gpuClass reports whether a PCI class code (sysfs "0x030000") is a
// display controller: VGA, XGA, 3D (data-centre cards) or other.
func gpuClass(class string) bool {
	class = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(class)), "0x")
	return strings.HasPrefix(class, "03")
}

// normPCIAddress turns a PCI address as tools print it ("00000000:01:00.0"
// from nvidia-smi, "0000:01:00.0" from sysfs) into domain:bus:device.function
// with a four-digit domain, lower case; "" if it doesn't parse.
func normPCIAddress(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	parts := strings.Split(s, ":")
	if len(parts) == 2 {
		parts = append([]string{"0000"}, parts...)
	}
	if len(parts) != 3 {
		return ""
	}
	dom, err := strconv.ParseUint(parts[0], 16, 32)
	if err != nil {
		return ""
	}
	bus, err1 := strconv.ParseUint(parts[1], 16, 8)
	dev, fn, ok := strings.Cut(parts[2], ".")
	d, err2 := strconv.ParseUint(dev, 16, 8)
	f, err3 := strconv.ParseUint(fn, 16, 8)
	if !ok || err1 != nil || err2 != nil || err3 != nil || d > 0x1f || f > 7 {
		return ""
	}
	return fmt.Sprintf("%04x:%02x:%02x.%x", dom, bus, d, f)
}

// pciNames is the PCI ID database (pci.ids): vendor names, and device
// names keyed "vendor:device".
type pciNames struct {
	vendors map[string]string
	devices map[string]string
}

func (n pciNames) vendor(v string) string {
	if s := vendorNames[v]; s != "" {
		return s
	}
	return n.vendors[v]
}

// parsePCIIDs reads the vendor and device lines of pci.ids, for the
// vendors in want only (the file is large); subsystems and classes are
// skipped.
func parsePCIIDs(sc *bufio.Scanner, want map[string]bool) pciNames {
	n := pciNames{vendors: map[string]string{}, devices: map[string]string{}}
	vendor := ""
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "C ") {
			break // device classes follow the vendors
		}
		switch {
		case line[0] != '\t':
			id, name, ok := strings.Cut(line, "  ")
			vendor = ""
			if ok && want[strings.ToLower(id)] {
				vendor = strings.ToLower(id)
				n.vendors[vendor] = strings.TrimSpace(name)
			}
		case vendor != "" && len(line) > 1 && line[1] != '\t':
			id, name, ok := strings.Cut(line[1:], "  ")
			if ok {
				n.devices[vendor+":"+strings.ToLower(id)] = strings.TrimSpace(name)
			}
		}
	}
	return n
}

// nvidiaSMIArgs asks nvidia-smi for one CSV line per GPU.
var nvidiaSMIArgs = []string{"--query-gpu=pci.bus_id,name,memory.total,driver_version,serial,uuid", "--format=csv,noheader,nounits"}

// parseNvidiaSMI reads nvidia-smi's CSV, keyed by normalised PCI address.
// "[N/A]" and "[Not Supported]" fields are left empty.
func parseNvidiaSMI(out string) map[string]hostGPU {
	gpus := map[string]hostGPU{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Split(line, ",")
		if len(f) < 6 {
			continue
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
			if strings.HasPrefix(f[i], "[") || junk[strings.ToLower(f[i])] {
				f[i] = ""
			}
		}
		addr := normPCIAddress(f[0])
		if addr == "" {
			continue
		}
		g := hostGPU{Vendor: "NVIDIA", Model: f[1], PCIAddress: addr, DriverVersion: f[3], Serial: f[4], UUID: f[5]}
		g.MemoryMB, _ = strconv.Atoi(f[2])
		gpus[addr] = g
	}
	return gpus
}

// addNvidiaSMI lays nvidia-smi's answers over the GPUs found on the bus:
// its marketing name, memory, driver version, serial and UUID. A card it
// lists that the bus scan missed is added.
func addNvidiaSMI(gpus []hostGPU, smi map[string]hostGPU) []hostGPU {
	seen := map[string]bool{}
	for i, g := range gpus {
		s, ok := smi[g.PCIAddress]
		if !ok {
			continue
		}
		seen[g.PCIAddress] = true
		if s.Model != "" {
			gpus[i].Model = s.Model
		}
		if s.MemoryMB > 0 {
			gpus[i].MemoryMB = s.MemoryMB
		}
		if s.DriverVersion != "" {
			gpus[i].DriverVersion = s.DriverVersion
		}
		gpus[i].Serial, gpus[i].UUID = s.Serial, s.UUID
	}
	for addr, s := range smi {
		if !seen[addr] {
			gpus = append(gpus, s)
		}
	}
	sort.Slice(gpus, func(i, j int) bool { return gpus[i].PCIAddress < gpus[j].PCIAddress })
	return gpus
}

// nvidiaSMI runs nvidia-smi if it is installed; nil if not, or if it fails
// (no NVIDIA driver loaded).
func nvidiaSMI(ctx context.Context, run runFunc) map[string]hostGPU {
	if run == nil {
		return nil
	}
	out, err := run(ctx, "nvidia-smi", nvidiaSMIArgs...)
	if err != nil {
		return nil
	}
	return parseNvidiaSMI(out)
}

// pciIDPaths are where distributions keep pci.ids.
var pciIDPaths = []string{"usr/share/hwdata/pci.ids", "usr/share/misc/pci.ids", "usr/share/pci.ids"}

// gpus lists the host's GPUs from /sys/bus/pci/devices (display-class
// devices, without BMC and emulated adapters), named from pci.ids, with
// nvidia-smi's details laid over. A host with none returns an empty list,
// so a removed card is removed; nil means the bus couldn't be read. A
// machine with no PCI bus at all (some ARM boards) has none.
func (h linuxHost) gpus(ctx context.Context) []hostGPU {
	dir := filepath.Join(h.Root, "sys", "bus", "pci", "devices")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return addNvidiaSMI([]hostGPU{}, nvidiaSMI(ctx, h.Run))
	}
	if err != nil {
		return nil
	}
	gpus := []hostGPU{}
	want := map[string]bool{}
	for _, e := range entries {
		dev := "sys/bus/pci/devices/" + e.Name() + "/"
		class, _ := h.read(dev + "class")
		if !gpuClass(class) {
			continue
		}
		vendor, _ := h.read(dev + "vendor")
		device, _ := h.read(dev + "device")
		vendor = strings.TrimPrefix(strings.ToLower(vendor), "0x")
		device = strings.TrimPrefix(strings.ToLower(device), "0x")
		addr := normPCIAddress(e.Name())
		if notGPUVendors[vendor] || addr == "" || vendor == "" {
			continue
		}
		g := hostGPU{PCIAddress: addr, PCIID: vendor + ":" + device}
		if link, err := h.readLink(filepath.Join(dir, e.Name(), "driver")); err == nil {
			g.Driver = filepath.Base(link)
			if v, err := h.read("sys/module/" + g.Driver + "/version"); err == nil {
				g.DriverVersion = v
			}
		}
		// amdgpu reports its memory; nvidia-smi gives NVIDIA's.
		if b, err := h.read(dev + "mem_info_vram_total"); err == nil {
			if n, err := strconv.ParseInt(b, 10, 64); err == nil && n > 0 {
				g.MemoryMB = int(n >> 20)
			}
		}
		want[vendor] = true
		gpus = append(gpus, g)
	}
	if len(want) > 0 {
		names := h.pciNames(want)
		for i, g := range gpus {
			v, _, _ := strings.Cut(g.PCIID, ":")
			g.Vendor = names.vendor(v)
			if g.Vendor == "" {
				g.Vendor = v
			}
			g.Model = names.devices[g.PCIID]
			if g.Model == "" {
				g.Model = g.PCIID
			}
			gpus[i] = g
		}
	}
	return addNvidiaSMI(gpus, nvidiaSMI(ctx, h.Run))
}

func (h linuxHost) pciNames(want map[string]bool) pciNames {
	for _, p := range pciIDPaths {
		f, err := os.Open(filepath.Join(h.Root, filepath.FromSlash(p)))
		if err != nil {
			continue
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		return parsePCIIDs(sc, want)
	}
	return pciNames{vendors: map[string]string{}, devices: map[string]string{}}
}

// winDisplayAdapter is what Windows records about a present display
// adapter (SetupAPI and its driver key).
type winDisplayAdapter struct {
	InstanceID    string // PCI\VEN_10DE&DEV_2204&SUBSYS_…\4&…
	Location      string // "PCI bus 1, device 0, function 0"
	DriverDesc    string // the adapter's name
	Provider      string // the driver's provider
	DriverVersion string
	MemoryBytes   uint64
}

// windowsGPU turns a display adapter into a GPU. Only PCI devices count:
// the Basic Display and remote or virtual display adapters (ROOT\, SWD\),
// and a Hyper-V guest's (VMBUS\) are not cards; nor are BMC and emulated
// ones.
func windowsGPU(a winDisplayAdapter) (hostGPU, bool) {
	id := strings.ToUpper(a.InstanceID)
	if !strings.HasPrefix(id, `PCI\`) {
		return hostGPU{}, false
	}
	var vendor, device string
	hw, _, _ := strings.Cut(id[4:], `\`)
	for part := range strings.SplitSeq(hw, "&") {
		k, v, _ := strings.Cut(part, "_")
		switch k {
		case "VEN":
			vendor = strings.ToLower(v)
		case "DEV":
			device = strings.ToLower(v)
		}
	}
	if len(vendor) != 4 || len(device) != 4 || notGPUVendors[vendor] {
		return hostGPU{}, false
	}
	g := hostGPU{Vendor: vendorNames[vendor], Model: strings.TrimSpace(a.DriverDesc), PCIID: vendor + ":" + device,
		PCIAddress: windowsPCIAddress(a.Location), DriverVersion: strings.TrimSpace(a.DriverVersion)}
	if g.Vendor == "" {
		g.Vendor = strings.TrimSpace(a.Provider)
	}
	if g.Model == "" {
		g.Model = g.PCIID
	}
	g.MemoryMB = int(a.MemoryBytes >> 20)
	return g, true
}

// windowsPCIAddress reads SetupAPI's location ("PCI bus 1, device 0,
// function 0") as 0000:01:00.0 (Windows doesn't say the domain; nearly
// every machine has only domain 0, as nvidia-smi then agrees).
func windowsPCIAddress(loc string) string {
	var bus, dev, fn int
	if _, err := fmt.Sscanf(strings.TrimSpace(loc), "PCI bus %d, device %d, function %d", &bus, &dev, &fn); err != nil {
		return ""
	}
	return normPCIAddress(fmt.Sprintf("0000:%02x:%02x.%x", bus, dev, fn))
}
