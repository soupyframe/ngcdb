// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// GPUs on a node come from its PCI list (GET /nodes/{node}/hardware/pci):
// the display-class devices, as the infra pack's gpus items. A VM's
// passthrough comes from its hostpciN settings, naming a node's device by
// address or through a resource mapping (GET /cluster/mapping/pci), and is
// matched to that list for the card's name. ngcdb-agent, where it runs on
// the node, reports the same cards with drivers and memory, and is the
// more trusted source for gpus.

// notGPUVendors are vendors whose display adapters are a BMC's VGA, not
// GPUs (the same list as ngcdb-agent's, less the emulated ones a node
// doesn't have).
var notGPUVendors = map[string]bool{"1a03": true, "102b": true, "19a2": true}

var gpuVendorNames = map[string]string{"10de": "NVIDIA", "1002": "AMD", "8086": "Intel"}

// nodeGPU is one gpus item from the node's PCI list.
type nodeGPU struct {
	Vendor     string `json:"vendor,omitempty"`
	Model      string `json:"model,omitempty"`
	PCIAddress string `json:"pci_address"`
	PCIID      string `json:"pci_id,omitempty"`
	Mdev       bool   `json:"mdev,omitempty"`
}

// vmPassthrough is one gpu_passthrough item of a VM.
type vmPassthrough struct {
	Slot           string `json:"slot"`
	HostPCIAddress string `json:"host_pci_address,omitempty"`
	Mapping        string `json:"mapping,omitempty"`
	Mdev           string `json:"mdev,omitempty"`
	Vendor         string `json:"vendor,omitempty"`
	Model          string `json:"model,omitempty"`
	PCIID          string `json:"pci_id,omitempty"`
	PCIE           bool   `json:"pcie,omitempty"`
	PrimaryGPU     bool   `json:"primary_gpu,omitempty"`
}

func hex4(s string) string {
	s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x")
	if len(s) != 4 {
		return ""
	}
	return s
}

func isGPU(d pciDevice) bool {
	class := strings.TrimPrefix(strings.ToLower(d.Class), "0x")
	return strings.HasPrefix(class, "03") && !notGPUVendors[hex4(d.Vendor)]
}

func (d pciDevice) gpuVendor() string {
	if n := gpuVendorNames[hex4(d.Vendor)]; n != "" {
		return n
	}
	if d.VendorName != "" {
		return d.VendorName
	}
	return hex4(d.Vendor)
}

func (d pciDevice) pciID() string {
	v, dev := hex4(d.Vendor), hex4(d.Device)
	if v == "" || dev == "" {
		return ""
	}
	return v + ":" + dev
}

// nodeGPUs picks the GPUs from a node's PCI list, in address order.
func nodeGPUs(devs []pciDevice) []nodeGPU {
	var out []nodeGPU
	for _, d := range devs {
		addr := pciAddress(d.ID)
		if !isGPU(d) || addr == "" {
			continue
		}
		g := nodeGPU{Vendor: d.gpuVendor(), Model: d.DeviceName, PCIAddress: addr, PCIID: d.pciID(), Mdev: d.Mdev != 0}
		if g.Model == "" {
			g.Model = g.PCIID
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PCIAddress < out[j].PCIAddress })
	return out
}

// pciAddress normalises a Proxmox PCI ID: domain added when missing
// ("01:00.0" → "0000:01:00.0"), lower case. A device without a function
// ("01:00", every function of the card) keeps none. "" if it doesn't
// parse.
func pciAddress(s string) string {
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
	bus, err := strconv.ParseUint(parts[1], 16, 8)
	if err != nil {
		return ""
	}
	devPart, fnPart, hasFn := strings.Cut(parts[2], ".")
	dev, err := strconv.ParseUint(devPart, 16, 8)
	if err != nil || dev > 0x1f {
		return ""
	}
	out := fmt.Sprintf("%04x:%02x:%02x", dom, bus, dev)
	if hasFn {
		fn, err := strconv.ParseUint(fnPart, 16, 8)
		if err != nil || fn > 7 {
			return ""
		}
		out += fmt.Sprintf(".%x", fn)
	}
	return out
}

// pciIndex finds a node's device by address; an address without a
// function finds function 0.
type pciIndex map[string]pciDevice

func newPCIIndex(devs []pciDevice) pciIndex {
	idx := pciIndex{}
	for _, d := range devs {
		if a := pciAddress(d.ID); a != "" {
			idx[a] = d
		}
	}
	return idx
}

func (idx pciIndex) find(addr string) (pciDevice, bool) {
	if d, ok := idx[addr]; ok {
		return d, true
	}
	d, ok := idx[addr+".0"]
	return d, ok
}

// mappingPaths returns the device addresses a resource mapping gives on a
// node, and the vendor:device ID it records.
func mappingPaths(m pciMapping, node string) (paths []string, pciID string) {
	for _, e := range m.Map {
		_, props := propertyString(e)
		if props["node"] != node {
			continue
		}
		for _, p := range strings.Split(props["path"], ";") {
			if a := pciAddress(p); a != "" {
				paths = append(paths, a)
			}
		}
		if pciID == "" {
			pciID = strings.ToLower(props["id"])
		}
	}
	return paths, pciID
}

// gpuContext is what VM passthrough is resolved against: each node's PCI
// list (nil for a node whose list couldn't be read) and the cluster's
// resource mappings (mapErr set if they couldn't be read).
type gpuContext struct {
	pci      map[string]pciIndex
	mappings map[string]pciMapping
	mapErr   error
}

// vmPassthroughs reads a VM's hostpci0…hostpci15 settings and returns
// those that pass a GPU from node through: a display-class device, or a
// mediated device (a vGPU). ok is false when a setting couldn't be
// resolved (its node's PCI list or the mappings unreadable), so the VM's
// last gpu_passthrough should be kept.
func vmPassthroughs(cfg vmConfig, node string, gc gpuContext) (out []vmPassthrough, ok bool, warn string) {
	ok = true
	idx := gc.pci[node]
	for i := range 16 {
		slot := fmt.Sprintf("hostpci%d", i)
		s, found := cfg.str(slot)
		if !found || s == "" {
			continue
		}
		first, props := propertyString(s)
		host := props["host"]
		if host == "" {
			host = first
		}
		p := vmPassthrough{Slot: slot, Mapping: props["mapping"], Mdev: props["mdev"],
			PCIE: props["pcie"] == "1", PrimaryGPU: props["x-vga"] == "1"}
		var addrs []string
		for _, h := range strings.Split(host, ";") {
			if a := pciAddress(h); a != "" {
				addrs = append(addrs, a)
			}
		}
		if p.Mapping != "" {
			if gc.mapErr != nil {
				ok, warn = false, fmt.Sprintf("resource mappings not readable (%v); gpu_passthrough kept", gc.mapErr)
				continue
			}
			// A mapping the token can't see (no Mapping.Audit) or that was
			// removed gives no address: listed only if it is a vGPU.
			addrs = nil
			if m, known := gc.mappings[p.Mapping]; known {
				addrs, p.PCIID = mappingPaths(m, node)
			}
		}
		p.HostPCIAddress = strings.Join(addrs, ";")
		if idx == nil {
			ok = false
			continue
		}
		gpu := p.Mdev != ""
		for _, a := range addrs {
			if d, found := idx.find(a); found {
				if isGPU(d) {
					gpu = true
					p.Vendor, p.Model = d.gpuVendor(), d.DeviceName
					if id := d.pciID(); id != "" {
						p.PCIID = id
					}
				}
				break
			}
		}
		if gpu {
			out = append(out, p)
		}
	}
	return out, ok, warn
}
