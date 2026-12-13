// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// Recorded shapes of ipmitool's output, with made-up values (RFC 5737
// addresses, the documentation MAC range 00:00:5e:00:53:xx).
const lanPrint = `Set in Progress         : Set Complete
Auth Type Support       : NONE MD2 MD5 PASSWORD
Auth Type Enable        : Callback : MD2 MD5
                        : User     : MD2 MD5
IP Address Source       : Static Address
IP Address              : 192.0.2.21
Subnet Mask             : 255.255.255.0
MAC Address             : 00:00:5E:00:53:21
SNMP Community String   : public
IP Header               : TTL=0x40 Flags=0x40 Precedence=0x00 TOS=0x10
BMC ARP Control         : ARP Responses Enabled, Gratuitous ARP Disabled
Default Gateway IP      : 192.0.2.1
Default Gateway MAC     : 00:00:00:00:00:00
802.1q VLAN ID          : Disabled
Cipher Suite Priv Max   : Xaaaaaaaaaaaaaa
`

const mcInfo = `Device ID                 : 32
Device Revision           : 1
Firmware Revision         : 7.10
IPMI Version              : 2.0
Manufacturer ID           : 674
Manufacturer Name         : DELL Inc
Product ID                : 256 (0x0100)
Product Name              : Unknown (0x100)
Device Available          : yes
Provides Device SDRs      : yes
Additional Device Support :
    Sensor Device
    SDR Repository Device
Aux Firmware Rev Info     :
    0x00
`

func TestParseLanPrint(t *testing.T) {
	b := parseLanPrint(lanPrint)
	assert.Equal(t, hostBMC{Address: "192.0.2.21", Source: "static", MAC: "00:00:5e:00:53:21"}, b)

	b = parseLanPrint("IP Address Source       : DHCP Address\nIP Address              : 0.0.0.0\nMAC Address             : 00:00:00:00:00:00\n")
	assert.Equal(t, hostBMC{Source: "dhcp"}, b, "an unset address and MAC are not values")

	b = parseLanPrint("IP Address Source       : BIOS Assigned Address\nIP Address              : 198.51.100.7\n")
	assert.Equal(t, hostBMC{Address: "198.51.100.7"}, b)
}

func TestParseMCInfo(t *testing.T) {
	var b hostBMC
	parseMCInfo(mcInfo, &b)
	assert.Equal(t, hostBMC{Product: "idrac", Firmware: "7.10", Manufacturer: "DELL Inc"}, b)

	for id, want := range map[string]string{"11": "ilo", "47196": "ilo", "19046": "xcc", "10876": ""} {
		b = hostBMC{}
		parseMCInfo("Firmware Revision         : 2.80\nManufacturer ID           : "+id+"\nManufacturer Name         : Unknown\n", &b)
		assert.Equal(t, want, b.Product, id)
		assert.Empty(t, b.Manufacturer, "Unknown is no name")
	}
}

// fakeIPMI is a host with an IPMI device whose ipmitool prints the
// recorded output.
func fakeIPMI(t *testing.T, device bool) (linuxHost, *[]string) {
	root := t.TempDir()
	if device {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "dev"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "dev", "ipmi0"), nil, 0o600))
	}
	var calls []string
	run := func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch strings.Join(args, " ") {
		case "lan print":
			return lanPrint, nil
		case "mc info":
			return mcInfo, nil
		}
		return "", errors.New("unexpected")
	}
	return linuxHost{Root: root, Run: run}, &calls
}

func TestReadBMC(t *testing.T) {
	h, calls := fakeIPMI(t, true)
	b := h.bmc(context.Background())
	require.NotNil(t, b)
	assert.Equal(t, hostBMC{Product: "idrac", Manufacturer: "DELL Inc", Firmware: "7.10", Address: "192.0.2.21", Source: "static", MAC: "00:00:5e:00:53:21"}, *b)
	assert.Equal(t, []string{"ipmitool lan print", "ipmitool mc info"}, *calls)

	h, calls = fakeIPMI(t, false)
	assert.Nil(t, h.bmc(context.Background()), "no IPMI device: ipmitool is not run")
	assert.Empty(t, *calls)

	h, _ = fakeIPMI(t, true)
	h.Run = func(context.Context, string, ...string) (string, error) { return "", errNotFound }
	assert.Nil(t, h.bmc(context.Background()), "no ipmitool")

	// mc info failing still sends the address, as a plain BMC.
	h, _ = fakeIPMI(t, true)
	h.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "lan" {
			return lanPrint, nil
		}
		return "", errors.New("timeout")
	}
	b = h.bmc(context.Background())
	require.NotNil(t, b)
	assert.Equal(t, "ipmi", b.Product)
}

func TestControllerItem(t *testing.T) {
	bmc := &hostBMC{Product: "idrac", Manufacturer: "DELL Inc", Firmware: "7.10", Address: "192.0.2.21", Source: "static", MAC: "00:00:5e:00:53:21"}
	f := hostFacts{Hostname: "hv-01", FQDN: "hv-01.example.local", Virt: "none", BMC: bmc}
	host := buildItem(f, "")
	require.Equal(t, "server", host.Type)

	items := controllerItem(host, f)
	require.Len(t, items, 1)
	it := items[0]
	assert.Equal(t, controllerType, it.Type)
	assert.Equal(t, "hv-01-idrac", it.Name)
	assert.Equal(t, map[string]json.RawMessage{"mac_address": json.RawMessage(`"00:00:5e:00:53:21"`)}, it.Identity)
	obs := map[string]string{}
	for k, v := range it.Observed {
		var s string
		require.NoError(t, json.Unmarshal(v, &s))
		obs[k] = s
	}
	assert.Equal(t, map[string]string{"product": "idrac", "address": "192.0.2.21", "address_source": "static",
		"firmware_version": "7.10", "manufacturer": "DELL Inc"}, obs)
	require.Len(t, it.Relationships, 1)
	assert.Equal(t, ingest.Edge{Type: "manages", To: ingest.Ref{Type: "server", Identity: host.Identity}}, it.Relationships[0])

	// No MAC: known by its name.
	f.BMC = &hostBMC{Product: "ipmi", Address: "192.0.2.22"}
	it = controllerItem(host, f)[0]
	assert.Equal(t, "hv-01-bmc", it.Name)
	assert.Equal(t, map[string]json.RawMessage{"name": json.RawMessage(`"hv-01-bmc"`)}, it.Identity)

	// Only bare metal has a controller of its own.
	f.BMC = bmc
	for _, g := range []hostFacts{
		{Hostname: "vm1", Virt: "kvm", BMC: bmc},
		{Hostname: "ct1", Container: "lxc", BMC: bmc},
		{Hostname: "esx-guest", Virt: "vmware", BMC: bmc},
		{Hostname: "hv-02", Virt: "none"},
	} {
		assert.Nil(t, controllerItem(buildItem(g, ""), g), g.Hostname)
	}
	assert.Nil(t, controllerItem(buildItem(f, "vm"), f), "a host sent as a vm")
}
