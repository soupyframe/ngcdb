// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/ingest"
)

// controllerType is the infra pack's type for a server's out-of-band
// management controller (iDRAC, iLO, XClarity, BMC), and controllerEdge
// the relationship from it to its server.
const (
	controllerType = "management_controller"
	controllerEdge = "manages"
)

// hostBMC is what the host reads of its own management controller in-band
// (ipmitool over the local IPMI driver), without logging in to it.
// Nothing about the controller's accounts is read.
type hostBMC struct {
	Product      string // idrac, ilo, xcc or ipmi (the type's enum)
	Manufacturer string
	Firmware     string // "7.10": IPMI gives major.minor only
	Address      string // "" when none is set (0.0.0.0)
	Source       string // static or dhcp, "" otherwise
	MAC          string // lower case, "" when unset
}

var macRE = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// ipmiDevices are the device nodes of the kernel's IPMI driver
// (ipmi_devintf); without one there is no controller to read.
var ipmiDevices = []string{"dev/ipmi0", "dev/ipmi/0", "dev/ipmidev/0"}

// bmc reads the host's controller with ipmitool. It returns nil when the
// host has no IPMI device, ipmitool is missing or fails, or the controller
// has neither an address nor a MAC address; the controller then goes
// stale after the usual missed snapshots, like anything not reported.
func (h linuxHost) bmc(ctx context.Context) *hostBMC {
	if !slices.ContainsFunc(ipmiDevices, func(d string) bool {
		_, err := os.Stat(filepath.Join(h.Root, filepath.FromSlash(d)))
		return err == nil
	}) {
		return nil
	}
	// A controller that is busy (resetting, say) can keep ipmitool waiting.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lan, err := h.Run(ctx, "ipmitool", "lan", "print")
	if err != nil {
		return nil
	}
	b := parseLanPrint(lan)
	if b.Address == "" && b.MAC == "" {
		return nil
	}
	if mc, err := h.Run(ctx, "ipmitool", "mc", "info"); err == nil {
		parseMCInfo(mc, &b)
	}
	if b.Product == "" {
		b.Product = "ipmi"
	}
	return &b
}

// ipmiFields splits ipmitool's "Name   : value" lines. Continuation lines
// (indented, no colon) are skipped.
func ipmiFields(out string) map[string]string {
	m := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.HasPrefix(sc.Text(), " ") {
			continue
		}
		if _, dup := m[k]; !dup {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

// parseLanPrint reads the address, how it was set and the MAC address
// from "ipmitool lan print". Only those: the output also holds the SNMP
// community string, which is never read.
func parseLanPrint(out string) hostBMC {
	var b hostBMC
	m := ipmiFields(out)
	if a, err := netip.ParseAddr(m["IP Address"]); err == nil && !a.IsUnspecified() {
		b.Address = a.String()
	}
	switch src := strings.ToLower(m["IP Address Source"]); {
	case strings.HasPrefix(src, "static"):
		b.Source = "static"
	case strings.HasPrefix(src, "dhcp"):
		b.Source = "dhcp"
	}
	if mac := strings.ToLower(m["MAC Address"]); macRE.MatchString(mac) && mac != "00:00:00:00:00:00" {
		b.MAC = mac
	}
	return b
}

// controllerProducts maps an IPMI manufacturer ID (the IANA enterprise
// number) to the product enum; any other is a plain IPMI BMC.
var controllerProducts = map[int]string{
	674:   "idrac", // Dell
	11:    "ilo",   // Hewlett-Packard
	47196: "ilo",   // Hewlett Packard Enterprise
	19046: "xcc",   // Lenovo
}

// parseMCInfo adds the firmware version, manufacturer and product from
// "ipmitool mc info".
func parseMCInfo(out string, b *hostBMC) {
	m := ipmiFields(out)
	b.Firmware = meaningful(m["Firmware Revision"])
	b.Manufacturer = meaningful(m["Manufacturer Name"])
	if b.Manufacturer == "Unknown" {
		b.Manufacturer = ""
	}
	if id, err := strconv.Atoi(m["Manufacturer ID"]); err == nil {
		b.Product = controllerProducts[id]
	}
}

// controllerSuffix names a controller after its server: hv-01-idrac.
var controllerSuffix = map[string]string{"idrac": "idrac", "ilo": "ilo", "xcc": "xcc", "ipmi": "bmc"}

// controllerItem is the host's controller as an ingest item that manages
// the host, or nil if it has none. Only a bare-metal server has one; a VM
// or container that can read IPMI sees its host's.
func controllerItem(host ingest.Item, f hostFacts) []ingest.Item {
	b := f.BMC
	if b == nil || host.Type != "server" || f.Container != "" || (f.Virt != "none" && f.Virt != "") {
		return nil
	}
	obs := map[string]json.RawMessage{}
	set := func(k, v string) {
		if v != "" {
			obs[k], _ = json.Marshal(v)
		}
	}
	set("product", b.Product)
	set("address", b.Address)
	set("address_source", b.Source)
	set("firmware_version", b.Firmware)
	set("manufacturer", b.Manufacturer)
	item := ingest.Item{
		Type:          controllerType,
		Name:          f.Hostname + "-" + controllerSuffix[b.Product],
		Identity:      map[string]json.RawMessage{},
		Observed:      obs,
		Relationships: []ingest.Edge{{Type: controllerEdge, To: ingest.Ref{Type: host.Type, Identity: host.Identity}}},
	}
	if b.MAC != "" {
		item.Identity["mac_address"], _ = json.Marshal(b.MAC)
	} else {
		item.Identity["name"], _ = json.Marshal(item.Name)
	}
	return []ingest.Item{item}
}
