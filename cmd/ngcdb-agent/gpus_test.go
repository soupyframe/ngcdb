// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pciIDs = `# fake pci.ids
1002  Advanced Micro Devices, Inc. [AMD/ATI]
	744c  Navi 31 [Radeon RX 7900 XT/7900 XTX]
10de  NVIDIA Corporation
	20b5  GA100 [A100 PCIe 80GB]
	24b0  GA104GL [RTX A4000]
		10de 14ad  RTX A4000
1a03  ASPEED Technology, Inc.
	2000  ASPEED Graphics Family
C 03  Display controller
`

// A host with two NVIDIA cards (one bound to vfio-pci for passthrough, so
// nvidia-smi doesn't see it), an AMD card and the BMC's ASPEED VGA.
func TestLinuxGPUs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sysfs PCI addresses hold colons, which Windows file names can't")
	}
	dev := func(addr, class, vendor, device string, extra map[string]string) map[string]string {
		m := map[string]string{
			"sys/bus/pci/devices/" + addr + "/class":  class + "\n",
			"sys/bus/pci/devices/" + addr + "/vendor": vendor + "\n",
			"sys/bus/pci/devices/" + addr + "/device": device + "\n",
		}
		for k, v := range extra {
			m["sys/bus/pci/devices/"+addr+"/"+k] = v
		}
		return m
	}
	files := map[string]string{
		"usr/share/hwdata/pci.ids":  pciIDs,
		"sys/module/nvidia/version": "550.54.15\n",
	}
	for _, m := range []map[string]string{
		dev("0000:03:00.0", "0x030000", "0x1a03", "0x2000", nil),
		dev("0000:41:00.0", "0x030000", "0x10de", "0x24b0", nil),
		dev("0000:41:00.1", "0x040300", "0x10de", "0x228b", nil), // the card's audio function
		dev("0000:c1:00.0", "0x030200", "0x10de", "0x20b5", nil),
		dev("0000:81:00.0", "0x030000", "0x1002", "0x744c", map[string]string{"mem_info_vram_total": "25753026560\n"}),
		dev("0000:00:1f.0", "0x060100", "0x8086", "0x7a06", nil),
	} {
		for k, v := range m {
			files[k] = v
		}
	}
	drivers := map[string]string{"0000:41:00.0": "nvidia", "0000:c1:00.0": "vfio-pci", "0000:81:00.0": "amdgpu"}
	h := linuxHost{Root: fakeRoot(t, files),
		Run: fakeRun(map[string]string{
			"nvidia-smi": "00000000:41:00.0, NVIDIA RTX A4000, 16376, 550.54.15, 1324021012345, GPU-6b1e2c3d-0000-4000-8000-000000000001\n",
		}),
		ReadLink: func(p string) (string, error) {
			if filepath.Base(p) == "driver" {
				if d, ok := drivers[filepath.Base(filepath.Dir(p))]; ok {
					return "../../../../bus/pci/drivers/" + d, nil
				}
			}
			return "", errors.New("not a link")
		},
	}
	got := h.gpus(context.Background())
	require.Len(t, got, 3, "the BMC VGA and non-display functions are left out")
	assert.Equal(t, []hostGPU{
		{Vendor: "NVIDIA", Model: "NVIDIA RTX A4000", PCIAddress: "0000:41:00.0", PCIID: "10de:24b0", MemoryMB: 16376,
			Driver: "nvidia", DriverVersion: "550.54.15", Serial: "1324021012345", UUID: "GPU-6b1e2c3d-0000-4000-8000-000000000001"},
		{Vendor: "AMD", Model: "Navi 31 [Radeon RX 7900 XT/7900 XTX]", PCIAddress: "0000:81:00.0", PCIID: "1002:744c",
			MemoryMB: 24560, Driver: "amdgpu"},
		{Vendor: "NVIDIA", Model: "GA100 [A100 PCIe 80GB]", PCIAddress: "0000:c1:00.0", PCIID: "10de:20b5", Driver: "vfio-pci"},
	}, got)

	b, err := json.Marshal(got[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"vendor":"NVIDIA","model":"GA100 [A100 PCIe 80GB]","pci_address":"0000:c1:00.0","pci_id":"10de:20b5","driver":"vfio-pci"}`,
		string(b), "unknown fields are left out")
}

func TestLinuxGPUsNone(t *testing.T) {
	// No PCI bus at all (an ARM board): none, not unreadable.
	h := linuxHost{Root: t.TempDir(), Run: fakeRun(nil)}
	got := h.gpus(context.Background())
	assert.NotNil(t, got)
	assert.Empty(t, got)
}

func TestParseNvidiaSMI(t *testing.T) {
	out := "00000000:01:00.0, Tesla T4, 15360, 535.104.05, [N/A], GPU-0000\n" +
		"00000000:02:00.0, Tesla T4, [N/A], 535.104.05, 0420000000001, GPU-0001\n" +
		"garbage\n"
	got := parseNvidiaSMI(out)
	require.Len(t, got, 2)
	assert.Equal(t, hostGPU{Vendor: "NVIDIA", Model: "Tesla T4", PCIAddress: "0000:01:00.0", MemoryMB: 15360,
		DriverVersion: "535.104.05", UUID: "GPU-0000"}, got["0000:01:00.0"])
	assert.Equal(t, 0, got["0000:02:00.0"].MemoryMB)
	assert.Equal(t, "0420000000001", got["0000:02:00.0"].Serial)

	// A card nvidia-smi sees that the bus scan didn't (a container) is added.
	all := addNvidiaSMI([]hostGPU{}, got)
	assert.Equal(t, []string{"0000:01:00.0", "0000:02:00.0"}, []string{all[0].PCIAddress, all[1].PCIAddress})
}

func TestNormPCIAddress(t *testing.T) {
	for in, want := range map[string]string{
		"0000:01:00.0":     "0000:01:00.0",
		"00000000:41:00.0": "0000:41:00.0",
		"01:00.0":          "0000:01:00.0",
		"0000:C1:00.1":     "0000:c1:00.1",
		"0001:01:00.0":     "0001:01:00.0",
		"0000:01:20.0":     "",
		"0000:01:00":       "",
		"junk":             "",
	} {
		assert.Equal(t, want, normPCIAddress(in), in)
	}
}

func TestWindowsGPU(t *testing.T) {
	g, ok := windowsGPU(winDisplayAdapter{
		InstanceID: `PCI\VEN_10DE&DEV_2204&SUBSYS_38801028&REV_A1\4&2C3A1B2&0&0008`,
		Location:   "PCI bus 1, device 0, function 0", DriverDesc: "NVIDIA GeForce RTX 3090",
		Provider: "NVIDIA", DriverVersion: "32.0.15.6094", MemoryBytes: 25769803776,
	})
	require.True(t, ok)
	assert.Equal(t, hostGPU{Vendor: "NVIDIA", Model: "NVIDIA GeForce RTX 3090", PCIAddress: "0000:01:00.0",
		PCIID: "10de:2204", MemoryMB: 24576, DriverVersion: "32.0.15.6094"}, g)

	for _, id := range []string{
		`ROOT\BasicDisplay\0000`, // Microsoft Basic Display Adapter
		`SWD\REMOTEDISPLAYENUM\RDPIDD_INDIRECTDISPLAY&SESSIONID_0002`,
		`VMBUS\{DA0A7802-E377-4AAC-8E77-0558EB1073F8}\5620E0C7`,
		`PCI\VEN_1A03&DEV_2000&SUBSYS_20001A03&REV_52\4&1`, // BMC
		`PCI\VEN_1234&DEV_1111&SUBSYS_11001AF4&REV_02\3&1`, // QEMU VGA
	} {
		_, ok := windowsGPU(winDisplayAdapter{InstanceID: id, DriverDesc: "x"})
		assert.False(t, ok, id)
	}

	g, ok = windowsGPU(winDisplayAdapter{InstanceID: `PCI\VEN_1AB8&DEV_0010\3&1`, Provider: "Example Provider"})
	require.True(t, ok)
	assert.Equal(t, "Example Provider", g.Vendor, "an unknown vendor takes the driver's provider")
	assert.Equal(t, "1ab8:0010", g.Model)
	assert.Equal(t, "", g.PCIAddress)
	assert.False(t, strings.Contains(g.PCIID, "&"))
}
