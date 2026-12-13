// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// fakeRoot writes files under a temp dir, as a Linux host's / would hold them.
func fakeRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	return root
}

// fakeRun answers commands from a table, by name and arguments
// ("systemd-detect-virt --vm") or by name alone; others are not installed.
func fakeRun(outputs map[string]string) runFunc {
	return func(_ context.Context, name string, args ...string) (string, error) {
		out, ok := outputs[strings.Join(append([]string{name}, args...), " ")]
		if !ok {
			out, ok = outputs[name]
		}
		if !ok {
			return "", errNotFound
		}
		return out, nil
	}
}

const cpuinfo = `processor	: 0
model name	: Example CPU 3000
physical id	: 0
cpu cores	: 2

processor	: 1
model name	: Example CPU 3000
physical id	: 0
cpu cores	: 2

processor	: 2
model name	: Example CPU 3000
physical id	: 1
cpu cores	: 2

processor	: 3
model name	: Example CPU 3000
physical id	: 1
cpu cores	: 2
`

func TestGatherKVMGuest(t *testing.T) {
	root := fakeRoot(t, map[string]string{
		"proc/sys/kernel/hostname":      "app01\n",
		"proc/sys/kernel/osrelease":     "5.14.0-427.el9.x86_64\n",
		"proc/cpuinfo":                  cpuinfo,
		"proc/meminfo":                  "MemTotal:        8030712 kB\nMemFree: 1 kB\n",
		"etc/os-release":                "NAME=\"Rocky Linux\"\nVERSION_ID=\"9.4\"\nID=rocky\n",
		"sys/class/dmi/id/product_uuid": "6F1A2B3C-0000-4000-8000-000000000101\n",
		"sys/class/dmi/id/sys_vendor":   "QEMU\n",
		"sys/class/dmi/id/product_name": "Standard PC (Q35 + ICH9, 2009)\n",
		"var/lib/dpkg/.keep":            "", // no status file: not dpkg
		"proc/net/tcp": procNet(
			procLine("0.0.0.0:22", "0.0.0.0:0", stateListen, "100"),
			procLine("192.0.2.11:41000", "192.0.2.21:5432", stateEstablished, "101"),
			procLine("192.0.2.11:22", "198.51.100.5:50000", stateEstablished, "102"), // inbound ssh
			procLine("192.0.2.11:41001", "192.0.2.21:5432", "06", "103"),             // TIME_WAIT: skipped
		),
		"proc/net/tcp6": procNet(procLine("[::]:22", "[::]:0", stateListen, "104")),
	})
	// product_serial exists but can't be read (root-only on a real host).
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sys", "class", "dmi", "id", "product_serial"), 0o755))
	h := linuxHost{Root: root,
		Run: fakeRun(map[string]string{
			"hostname":                        "app01.example.local\n",
			"systemd-detect-virt --vm":        "kvm\n",
			"systemd-detect-virt --container": "none\n",
			"rpm":                             "openssl\t1\t3.0.7\t27.el9\tx86_64\nbash\t(none)\t5.1.8\t9.el9\tx86_64\ngpg-pubkey\t(none)\tabc\t123\t(none)\n",
		}),
		Addrs: func() ([]netip.Prefix, error) {
			return []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("192.0.2.11/24"),
				netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("2001:db8::11/64"), netip.MustParsePrefix("192.0.2.11/32")}, nil
		},
		SocketOwners: func() map[string]sockOwner {
			return map[string]sockOwner{"100": {Name: "sshd"}, "101": {Name: "java"}, "104": {Name: "sshd"}}
		},
	}
	f, err := h.gather(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "app01", f.Hostname)
	assert.Equal(t, "app01.example.local", f.FQDN)
	assert.Equal(t, "kvm", f.Virt)
	assert.Equal(t, "Rocky Linux 9.4", f.OS)
	assert.Equal(t, "Example CPU 3000", f.CPUModel)
	assert.Equal(t, [3]int{2, 4, 4}, [3]int{f.Sockets, f.Cores, f.Threads})
	assert.Equal(t, 7842, f.MemoryMB)
	assert.Equal(t, []string{"192.0.2.11", "2001:db8::11"}, f.IPs)
	assert.Equal(t, []string{"product_serial"}, f.Unreadable)
	assert.Equal(t, []ingest.Package{
		{Name: "bash", Version: "5.1.8-9.el9", Arch: "x86_64"},
		{Name: "gpg-pubkey", Version: "abc-123"},
		{Name: "openssl", Version: "1:3.0.7-27.el9", Arch: "x86_64"},
	}, f.Packages)
	require.True(t, f.TCPRead)
	require.Len(t, f.TCP, 4)
	assert.Equal(t, socket{Listen: false, LocalAddr: netip.MustParseAddr("192.0.2.11"), LocalPort: 41000,
		RemoteAddr: netip.MustParseAddr("192.0.2.21"), RemotePort: 5432, Inode: "101", Process: "java"}, f.TCP[1])
	assert.Equal(t, netip.MustParseAddr("::"), f.TCP[3].LocalAddr)

	item := buildItem(f, "")
	assert.Equal(t, "vm", item.Type)
	assert.Equal(t, "app01", item.Name)
	assert.Equal(t, map[string]json.RawMessage{
		"smbios_uuid": json.RawMessage(`"6f1a2b3c-0000-4000-8000-000000000101"`),
		"fqdn":        json.RawMessage(`"app01.example.local"`),
	}, item.Identity)
	assert.Equal(t, map[string]json.RawMessage{
		"os":           json.RawMessage(`"Rocky Linux 9.4"`),
		"memory_mb":    json.RawMessage(`7842`),
		"vcpus":        json.RawMessage(`4`),
		"ip_addresses": json.RawMessage(`["192.0.2.11","2001:db8::11"]`),
		"gpus":         json.RawMessage(`[]`),
	}, item.Observed)
	assert.Empty(t, item.Keep, "a vm has no serial key to keep")
}

func TestGatherBareMetal(t *testing.T) {
	root := fakeRoot(t, map[string]string{
		"proc/sys/kernel/hostname":        "hv-01\n",
		"proc/net/tcp":                    procNet(), // no tcp6: IPv6 disabled
		"proc/sys/kernel/osrelease":       "6.8.12-1-pve\n",
		"proc/cpuinfo":                    cpuinfo,
		"etc/os-release":                  "NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\n",
		"sys/class/dmi/id/product_uuid":   "00000000-0000-0000-0000-000000000000\n", // placeholder
		"sys/class/dmi/id/product_serial": "SN-EXAMPLE-0001\n",
		"sys/class/dmi/id/sys_vendor":     "Example Vendor\n",
		"sys/class/dmi/id/product_name":   "Example Server 1U\n",
		"var/lib/dpkg/status":             "",
	})
	h := linuxHost{Root: root, Run: fakeRun(map[string]string{
		// no hostname -f domain, no systemd-detect-virt
		"hostname":   "hv-01\n",
		"dpkg-query": "bash\t5.2.15-2+b2\tamd64\tii \nold\t1.0\tamd64\trc \nlibc6\t2.36-9\tamd64\thi \n",
	}), LookupFQDN: func(string) string { return "hv-01.example.local" }}
	f, err := h.gather(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "", f.Virt)
	assert.Equal(t, "hv-01.example.local", f.FQDN)
	assert.Equal(t, []ingest.Package{
		{Name: "bash", Version: "5.2.15-2+b2", Arch: "amd64"},
		{Name: "libc6", Version: "2.36-9", Arch: "amd64"},
	}, f.Packages, "removed-but-configured packages (rc) are not installed")

	item := buildItem(f, "")
	assert.Equal(t, "server", item.Type)
	assert.Equal(t, map[string]json.RawMessage{
		"serial": json.RawMessage(`"SN-EXAMPLE-0001"`),
		"fqdn":   json.RawMessage(`"hv-01.example.local"`),
	}, item.Identity, "the placeholder UUID is left out")
	assert.JSONEq(t, `{"os":"Debian GNU/Linux 12","kernel_version":"6.8.12-1-pve","cpu_model":"Example CPU 3000",
		"cpu_sockets":2,"cpu_cores":4,"cpu_threads":4,"vendor":"Example Vendor","model":"Example Server 1U","gpus":[]}`,
		mustJSON(t, item.Observed))
	assert.Equal(t, "vm", buildItem(f, "vm").Type, "the config can override the type")
}

// An LXC container on a Proxmox host can read the host's DMI (when
// privileged): its UUID would make every container on the host one CI,
// so a container reads none of it and is a vm known by its FQDN.
func TestGatherLXCContainer(t *testing.T) {
	root := fakeRoot(t, map[string]string{
		"proc/sys/kernel/hostname":        "db01\n",
		"proc/sys/kernel/osrelease":       "6.8.12-1-pve\n",
		"proc/cpuinfo":                    cpuinfo,
		"proc/meminfo":                    "MemTotal:        2097152 kB\n",
		"etc/os-release":                  "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\n",
		"sys/class/dmi/id/product_uuid":   "6F1A2B3C-0000-4000-8000-000000000999\n", // the host's
		"sys/class/dmi/id/product_serial": "SN-EXAMPLE-HOST\n",
		"sys/class/dmi/id/sys_vendor":     "Example Vendor\n",
		"sys/class/dmi/id/product_name":   "Example Desktop\n",
		"proc/net/tcp":                    procNet(),
	})
	h := linuxHost{Root: root, Run: fakeRun(map[string]string{
		"hostname":                        "db01.example.local\n",
		"systemd-detect-virt --vm":        "none\n",
		"systemd-detect-virt --container": "lxc\n",
	})}
	f, err := h.gather(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "lxc", f.Container)
	assert.Empty(t, f.ProductUUID+f.ProductSerial+f.Vendor+f.Model+f.Virt, "no host DMI")
	assert.Empty(t, f.Unreadable)

	item := buildItem(f, "")
	assert.Equal(t, "vm", item.Type)
	assert.Equal(t, map[string]json.RawMessage{"fqdn": json.RawMessage(`"db01.example.local"`)}, item.Identity)
	assert.JSONEq(t, `{"os":"Ubuntu 24.04","memory_mb":2048,"vcpus":4,"gpus":[]}`, mustJSON(t, item.Observed))
	assert.Empty(t, item.Keep)
	assert.Equal(t, "server", buildItem(f, "server").Type, "the config still overrides the type")
}

// Without systemd-detect-virt, a container is known by what its runtime
// leaves behind.
func TestContainerWithoutSystemd(t *testing.T) {
	none := fakeRun(nil)
	for name, files := range map[string]map[string]string{
		"lxc":    {"run/systemd/container": "lxc\n"},
		"podman": {"proc/1/environ": "PATH=/usr/bin\x00container=podman\x00HOME=/"},
		"docker": {".dockerenv": ""},
		"":       {"proc/1/environ": "PATH=/usr/bin\x00HOME=/"},
	} {
		h := linuxHost{Root: fakeRoot(t, files), Run: none}
		assert.Equal(t, name, h.container(context.Background()), name)
	}
	vm := linuxHost{Root: t.TempDir(), Run: fakeRun(map[string]string{"systemd-detect-virt --container": "none\n"})}
	assert.Empty(t, vm.container(context.Background()))
}

func TestBuildItemFallsBackToName(t *testing.T) {
	item := buildItem(hostFacts{Hostname: "box", FQDN: "localhost.localdomain", Unreadable: []string{"product_uuid", "product_serial"}}, "")
	assert.Equal(t, map[string]json.RawMessage{"name": json.RawMessage(`"box"`)}, item.Identity)
	assert.Equal(t, []string{"dmi_uuid", "serial"}, item.Keep, "unreadable identity values keep their last value")
	assert.Nil(t, item.Packages, "no package list leaves the CI's list alone")
}

func TestParsePackages(t *testing.T) {
	long := strings.Repeat("x", maxField+1)
	assert.Equal(t, []ingest.Package{{Name: "a", Version: "1-1"}},
		parseRPM("a\t0\t1\t1\t(none)\nbad line\n"+long+"\t(none)\t1\t1\tx\na\t0\t1\t1\t(none)\n"), "dedupe, skip bad and oversized")
	assert.Equal(t, []ingest.Package{}, parseDpkg(""), "empty means none installed")
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "agent.json")
	_, err := loadConfig(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, saveConfig(path, config{URL: "http://x", Host: "h", Token: "t", Source: "agent", Interval: "30s"}))
	_, err = loadConfig(path)
	assert.ErrorContains(t, err, "at least 1m")
	require.NoError(t, saveConfig(path, config{URL: "http://x", Host: "h", Token: "t", Source: "agent"}))
	c, err := loadConfig(path)
	require.NoError(t, err)
	d, _ := c.interval()
	assert.Equal(t, defaultInterval, d)
	require.NoError(t, saveConfig(path, config{URL: "http://x", Host: "h", Token: "t", Source: "agent", ServicesExclude: []string{"[bad"}}))
	_, err = loadConfig(path)
	assert.ErrorContains(t, err, `service glob "[bad"`)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestHostTypeGuests(t *testing.T) {
	for virt, want := range map[string]string{
		"kvm": "vm", "qemu": "vm", "microsoft": "vm", "vmware": "vm", "xen": "vm",
		"none": "server", "": "server",
	} {
		assert.Equal(t, want, hostType(hostFacts{Virt: virt}, ""), "virt %q", virt)
	}
	// An Azure guest (Hyper-V) is the same vm identity collect-azure reports.
	item := buildItem(hostFacts{Hostname: "app01", Virt: "microsoft", ProductUUID: "6F1A2B3C-0000-4000-8000-000000000201"}, "")
	assert.Equal(t, "vm", item.Type)
	assert.Contains(t, item.Identity, "smbios_uuid")
}
