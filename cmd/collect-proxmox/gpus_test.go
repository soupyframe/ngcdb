// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// hv-01 has the BMC's VGA, two NVIDIA cards (one vGPU-capable) and a NIC;
// hv-02 an AMD card, also in a resource mapping.
const pciHV01 = `[
 {"id":"0000:03:00.0","class":"0x030000","vendor":"0x1a03","device":"0x2000","vendor_name":"ASPEED Technology, Inc.","device_name":"ASPEED Graphics Family","iommugroup":20},
 {"id":"0000:41:00.0","class":"0x030000","vendor":"0x10de","device":"0x24b0","vendor_name":"NVIDIA Corporation","device_name":"GA104GL [RTX A4000]","iommugroup":30},
 {"id":"0000:41:00.1","class":"0x040300","vendor":"0x10de","device":"0x228b","vendor_name":"NVIDIA Corporation","device_name":"GA104 High Definition Audio Controller","iommugroup":30},
 {"id":"0000:c1:00.0","class":"0x030200","vendor":"0x10de","device":"0x1eb8","vendor_name":"NVIDIA Corporation","device_name":"TU104GL [Tesla T4]","iommugroup":40,"mdev":1},
 {"id":"0000:01:00.0","class":"0x020000","vendor":"0x8086","device":"0x1572","vendor_name":"Intel Corporation","device_name":"Ethernet Controller X710","iommugroup":10}
]`

const pciHV02 = `[
 {"id":"0000:81:00.0","class":"0x030000","vendor":"0x1002","device":"0x744c","vendor_name":"Advanced Micro Devices, Inc. [AMD/ATI]","device_name":"Navi 31 [Radeon RX 7900 XT/7900 XTX]","iommugroup":50}
]`

const mappings = `[
 {"id":"amd-gpu","description":"","map":["node=hv-02,path=0000:81:00.0,id=1002:744c,iommugroup=50","node=hv-01,path=0000:41:00.0,id=10de:24b0"]},
 {"id":"nic","map":["node=hv-01,path=0000:01:00.0,id=8086:1572"]}
]`

func setConfig(t *testing.T, f *fakePVE, vmid string, kv map[string]string) {
	t.Helper()
	var cfg map[string]any
	require.NoError(t, json.Unmarshal(f.data.Configs[vmid], &cfg))
	for k, v := range kv {
		cfg[k] = v
	}
	b, err := json.Marshal(cfg)
	require.NoError(t, err)
	f.data.Configs[vmid] = b
}

func gpuFake(t *testing.T) *fakePVE {
	f := newFakePVE(t, "pve-a.json")
	f.data.PCI = map[string]json.RawMessage{"hv-01": json.RawMessage(pciHV01), "hv-02": json.RawMessage(pciHV02)}
	f.data.Mappings = json.RawMessage(mappings)
	// app01 on hv-01: the A4000 whole (all functions, no domain), as its
	// primary display, a vGPU of the T4, and the NIC (not a GPU).
	setConfig(t, f, "101", map[string]string{
		"hostpci0": "41:00,pcie=1,x-vga=1",
		"hostpci1": "host=0000:c1:00.0,mdev=nvidia-222",
		"hostpci2": "0000:01:00.0",
	})
	// db01 on hv-02: the AMD card through a mapping; the NIC mapping is not a GPU.
	setConfig(t, f, "102", map[string]string{"hostpci0": "mapping=amd-gpu,pcie=1", "hostpci1": "mapping=nic"})
	return f
}

func TestCollectGPUs(t *testing.T) {
	res := collectFake(t, gpuFake(t))
	assert.Empty(t, res.Warnings)
	items := itemsByName(res.Request)

	assert.JSONEq(t, `[
		{"vendor":"NVIDIA","model":"GA104GL [RTX A4000]","pci_address":"0000:41:00.0","pci_id":"10de:24b0"},
		{"vendor":"NVIDIA","model":"TU104GL [Tesla T4]","pci_address":"0000:c1:00.0","pci_id":"10de:1eb8","mdev":true}
	]`, string(items["server/hv-01"].Observed["gpus"]), "the BMC VGA, the audio function and the NIC are not GPUs")
	assert.JSONEq(t, `[{"vendor":"AMD","model":"Navi 31 [Radeon RX 7900 XT/7900 XTX]","pci_address":"0000:81:00.0","pci_id":"1002:744c"}]`,
		string(items["server/hv-02"].Observed["gpus"]))
	assert.NotContains(t, items["server/hv-03"].Observed, "gpus")
	assert.Contains(t, items["server/hv-03"].Keep, "gpus", "an offline node keeps its GPUs")

	assert.JSONEq(t, `[
		{"slot":"hostpci0","host_pci_address":"0000:41:00","vendor":"NVIDIA","model":"GA104GL [RTX A4000]","pci_id":"10de:24b0","pcie":true,"primary_gpu":true},
		{"slot":"hostpci1","host_pci_address":"0000:c1:00.0","mdev":"nvidia-222","vendor":"NVIDIA","model":"TU104GL [Tesla T4]","pci_id":"10de:1eb8"}
	]`, string(items["vm/app01.example.local"].Observed["gpu_passthrough"]))
	assert.JSONEq(t, `[{"slot":"hostpci0","host_pci_address":"0000:81:00.0","mapping":"amd-gpu","vendor":"AMD",
		"model":"Navi 31 [Radeon RX 7900 XT/7900 XTX]","pci_id":"1002:744c","pcie":true}]`,
		string(items["vm/db01"].Observed["gpu_passthrough"]), "the mapping resolves on the VM's own node")
	assert.NotContains(t, items["vm/build01"].Observed, "gpu_passthrough", "no passthrough: no key")

	// Every value fits the infra pack's schema.
	pack, err := schema.LoadPaths(filepath.Join("..", "..", "schema-packs", "infra"))
	require.NoError(t, err)
	for _, ct := range pack.CITypes {
		if ct.Name != "server" && ct.Name != "vm" {
			continue
		}
		c, err := schema.Compile(ct.Name, ct.AttributeSchema)
		require.NoError(t, err)
		for _, it := range res.Request.Items {
			if it.Type != ct.Name {
				continue
			}
			for _, k := range []string{"gpus", "gpu_passthrough"} {
				if v, ok := it.Observed[k]; ok {
					assert.NoError(t, c.ValidateValue(k, schema.Observed, v), "%s %s", it.Name, k)
				}
			}
		}
	}
}

// A node whose PCI list can't be read keeps its GPUs, and its VMs with
// hostpci keep their passthrough; unreadable mappings keep the VMs that
// use one.
func TestCollectGPUsUnreadable(t *testing.T) {
	f := gpuFake(t)
	f.fail("/nodes/hv-01/hardware/pci", http.StatusForbidden)
	f.fail("/cluster/mapping/pci", http.StatusForbidden)
	res := collectFake(t, f)
	items := itemsByName(res.Request)

	assert.Contains(t, items["server/hv-01"].Keep, "gpus")
	assert.NotContains(t, items["server/hv-01"].Observed, "gpus")
	assert.Contains(t, items["server/hv-02"].Observed, "gpus")
	assert.Contains(t, items["vm/app01.example.local"].Keep, "gpu_passthrough")
	assert.Contains(t, items["vm/db01"].Keep, "gpu_passthrough")
	assert.NotContains(t, items["vm/build01"].Keep, "gpu_passthrough")
	assert.Len(t, res.Warnings, 2, "one for the node's PCI list, one for the VM using a mapping: %v", res.Warnings)
}

func TestPCIAddress(t *testing.T) {
	for in, want := range map[string]string{
		"0000:01:00.0": "0000:01:00.0",
		"01:00.0":      "0000:01:00.0",
		"01:00":        "0000:01:00",
		"0000:C1:00.1": "0000:c1:00.1",
		"01:20.0":      "",
		"x":            "",
	} {
		assert.Equal(t, want, pciAddress(in), in)
	}
}

// A server whose schema pack predates gpus rejects the items carrying it;
// the collector drops the key from those items only and sends again.
func TestWithoutKeys(t *testing.T) {
	shared := map[string]json.RawMessage{"cluster": json.RawMessage(`"a"`), "gpus": json.RawMessage(`[]`)}
	req := ingest.Request{Items: []ingest.Item{
		{Name: "hv-01", Observed: shared, Keep: []string{"gpus"}},
		{Name: "app01", Observed: map[string]json.RawMessage{"gpu_passthrough": json.RawMessage(`[]`)}},
	}}
	resp := ingest.Response{Errors: []ingest.ItemError{
		{Index: 0, Details: []string{"gpus: unknown attribute (not in the type's schema)"}},
		{Index: 1, Details: []string{"vcpus: wrong"}},
	}}
	assert.Equal(t, []string{"gpus"}, withoutKeys(&req, resp, "gpus", "gpu_passthrough"))
	assert.NotContains(t, req.Items[0].Observed, "gpus")
	assert.Empty(t, req.Items[0].Keep)
	assert.Contains(t, req.Items[1].Observed, "gpu_passthrough", "not rejected for it")
	assert.Contains(t, shared, "gpus", "the caller's map is not changed")
	assert.Empty(t, withoutKeys(&req, resp, "gpus"), "once only")
}
