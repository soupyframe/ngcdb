// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/soupyframe/ngcdb/ingest"
)

// hostFacts is what the agent read from the host. Empty strings and zero
// numbers mean "not known"; Unreadable lists the facts that exist on this
// host but could not be read this time (a permission error, say), so their
// last values are kept rather than removed.
type hostFacts struct {
	Hostname      string // short host name: the new CI's label
	FQDN          string
	ProductUUID   string
	ProductSerial string
	Vendor        string
	Model         string
	Virt          string // systemd-detect-virt --vm: "kvm", "qemu", "vmware", "none", ...
	OS            string
	Kernel        string
	CPUModel      string
	Sockets       int
	Cores         int // physical cores across all sockets
	Threads       int // logical CPUs
	MemoryMB      int
	IPs           []string
	// Container is the container runtime the agent runs in ("lxc",
	// "docker", ...; systemd-detect-virt --container), "" if none. A
	// container sees its host's DMI, so none of it is read.
	Container string
	// Packages is nil when the package database could not be read, which
	// leaves the CI's last package list alone; empty means none installed.
	Packages []ingest.Package
	// Services are the host's installed services: Windows services, or
	// systemd units on Linux (the operating system's marked builtin,
	// dropped by filterServices); nil sends none.
	Services []hostService
	// Containers are the containers of the host's Docker or Podman engine
	// (a host without one has none); see containerItems.
	Containers []hostContainer
	// EngineErr is why Containers could not be read; see errEngineDown.
	EngineErr error
	// GPUs are the host's GPUs (any number), empty when it has none; nil
	// with "gpus" in Unreadable when they could not be read, which keeps
	// the last list.
	GPUs []hostGPU
	// BMC is the server's management controller read in-band (bmc.go),
	// nil when it has none or it could not be read.
	BMC        *hostBMC
	Unreadable []string // "product_uuid", "product_serial", "services", "gpus"
	// TCP holds the listeners and established connections, if
	// TCPRead; a host whose sockets can't be read sends no snapshot,
	// since one without them would drop every endpoint and connection.
	TCP     []socket
	TCPRead bool
}

var (
	uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	fqdnRE = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
)

// junk holds placeholder values firmware puts where a serial or UUID should
// be (the same list as the ngcdb.cmdb.facts role's filter).
var junk = map[string]bool{
	"": true, "na": true, "n/a": true, "none": true, "null": true, "unknown": true, "not specified": true,
	"not available": true, "default string": true, "to be filled by o.e.m.": true, "system serial number": true,
	"0123456789": true, "00000000-0000-0000-0000-000000000000": true,
	"03000200-0400-0500-0006-000700080009": true, "ffffffff-ffff-ffff-ffff-ffffffffffff": true,
}

// meaningful returns s trimmed, or "" if it is a firmware placeholder.
func meaningful(s string) string {
	s = strings.TrimSpace(s)
	if junk[strings.ToLower(s)] {
		return ""
	}
	return s
}

// isGuest reports whether virt (systemd-detect-virt's name, or windowsVirt's)
// names a hypervisor: kvm, qemu, vmware, microsoft (Hyper-V, so every Azure
// VM), xen, oracle, amazon... "none" is bare metal and "" unknown, both
// servers. A guest is a vm CI whatever hypervisor runs it, so the agent on an
// Azure VM lands on the vm that collect-azure reports (same smbios_uuid)
// instead of making a second CI of type server.
func isGuest(virt string) bool {
	return virt != "" && virt != "none"
}

// hostType picks vm or server, unless override is set. A container (an
// LXC guest of a Proxmox host, say) is a vm: a guest, not the hardware.
func hostType(f hostFacts, override string) string {
	if override != "" {
		return override
	}
	if isGuest(f.Virt) || f.Container != "" {
		return "vm"
	}
	return "server"
}

// buildItem turns the facts into this host's ingest item, with the same
// identity and attribute keys as the ngcdb.cmdb.facts role (so the agent
// lands on the CI that Proxmox or Ansible reported): the SMBIOS/DMI UUID,
// the serial (servers) and the FQDN, whichever look real, else the name.
func buildItem(f hostFacts, typeOverride string) ingest.Item {
	t := hostType(f, typeOverride)
	item := ingest.Item{Type: t, Name: f.Hostname,
		Identity: map[string]json.RawMessage{}, Observed: map[string]json.RawMessage{}}
	set := func(m map[string]json.RawMessage, k string, v any) {
		b, _ := json.Marshal(v)
		m[k] = b
	}
	uuidKey := "dmi_uuid"
	if t == "vm" {
		uuidKey = "smbios_uuid"
	}
	if u := strings.ToLower(meaningful(f.ProductUUID)); uuidRE.MatchString(u) {
		set(item.Identity, uuidKey, u)
	}
	if slices.Contains(f.Unreadable, "product_uuid") {
		item.Keep = append(item.Keep, uuidKey)
	}
	if t != "vm" {
		if s := meaningful(f.ProductSerial); s != "" {
			set(item.Identity, "serial", s)
		}
		if slices.Contains(f.Unreadable, "product_serial") {
			item.Keep = append(item.Keep, "serial")
		}
	}
	if fq := strings.ToLower(meaningful(f.FQDN)); strings.Contains(fq, ".") && fqdnRE.MatchString(fq) && !strings.HasPrefix(fq, "localhost") {
		set(item.Identity, "fqdn", fq)
	}
	if len(item.Identity) == 0 {
		set(item.Identity, "name", f.Hostname)
	}

	if f.OS != "" {
		set(item.Observed, "os", f.OS)
	}
	if f.MemoryMB > 0 {
		set(item.Observed, "memory_mb", f.MemoryMB)
	}
	if len(f.IPs) > 0 {
		set(item.Observed, "ip_addresses", f.IPs)
	}
	if t == "vm" {
		if f.Threads > 0 {
			set(item.Observed, "vcpus", f.Threads)
		}
	} else {
		if f.Kernel != "" {
			set(item.Observed, "kernel_version", f.Kernel)
		}
		if f.CPUModel != "" {
			set(item.Observed, "cpu_model", f.CPUModel)
		}
		if f.Sockets > 0 {
			set(item.Observed, "cpu_sockets", f.Sockets)
		}
		if f.Cores > 0 {
			set(item.Observed, "cpu_cores", f.Cores)
		}
		if f.Threads > 0 {
			set(item.Observed, "cpu_threads", f.Threads)
		}
		if v := meaningful(f.Vendor); v != "" {
			set(item.Observed, "vendor", v)
		}
		if v := meaningful(f.Model); v != "" {
			set(item.Observed, "model", v)
		}
	}
	if f.Services != nil {
		set(item.Observed, "services", f.Services)
	}
	if slices.Contains(f.Unreadable, "services") {
		item.Keep = append(item.Keep, "services")
	}
	if f.GPUs != nil {
		set(item.Observed, "gpus", f.GPUs)
	}
	if slices.Contains(f.Unreadable, "gpus") {
		item.Keep = append(item.Keep, "gpus")
	}
	item.Packages = f.Packages
	return item
}
