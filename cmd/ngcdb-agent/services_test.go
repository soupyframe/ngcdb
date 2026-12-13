// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

func TestImagePath(t *testing.T) {
	for in, want := range map[string]string{
		`"C:\Program Files\Example\Order Server\Example.OrderServer.exe" -service`: `C:\Program Files\Example\Order Server\Example.OrderServer.exe`,
		`C:\Program Files\App\app.exe -k run`:                                      `C:\Program Files\App\app.exe`,
		`C:\Windows\system32\svchost.exe -k netsvcs`:                               `C:\Windows\system32\svchost.exe`,
		`D:\svc\daemon --flag`:                                                     `D:\svc\daemon`,
		`"C:\unterminated\x.exe`:                                                   `C:\unterminated\x.exe`,
		``:                                                                         ``,
	} {
		assert.Equal(t, want, imagePath(in), in)
	}
	assert.Equal(t, "Example.OrderServer", processName(baseName(imagePath(`"C:\Program Files\Example\Example.OrderServer.exe"`))))
}

func TestBuiltinService(t *testing.T) {
	root := `C:\WINDOWS`
	for _, p := range []string{`C:\Windows\system32\svchost.exe`, `\SystemRoot\System32\drivers\x.sys`, `%SystemRoot%\system32\lsass.exe`, `system32\DRIVERS\y.sys`, `c:/windows/x.exe`} {
		assert.True(t, builtinService(p, root), p)
	}
	for _, p := range []string{`C:\Program Files\App\app.exe`, `C:\WindowsApps\x.exe`, `D:\Windows\x.exe`} {
		assert.False(t, builtinService(p, root), p)
	}
	assert.False(t, builtinService(`C:\Program Files\App\app.exe`, ""), "no system root: only the prefixed forms")
}

func TestServiceCodes(t *testing.T) {
	assert.Equal(t, "running", serviceState(4))
	assert.Equal(t, "stopped", serviceState(1))
	assert.Equal(t, "", serviceState(99))
	assert.Equal(t, "auto", startType(2))
	assert.Equal(t, "disabled", startType(4))
}

func TestBuildItemServices(t *testing.T) {
	svcs := sortServices([]hostService{
		{Name: "b", DisplayName: "Zeta Agent", Process: "zeta"},
		{Name: "ExampleOrderService", DisplayName: "Example Order Server", Process: "Example.OrderServer",
			ListenPorts: []int{8090}, Product: "Example Shop Suite", Version: "23.2.1.1", State: "running", Start: "auto"},
	})
	item := buildItem(hostFacts{Hostname: "rec01", Services: svcs}, "")
	assert.JSONEq(t, `[{"name":"ExampleOrderService","display_name":"Example Order Server","process":"Example.OrderServer",
		"listen_ports":[8090],"product":"Example Shop Suite","version":"23.2.1.1","state":"running","start":"auto"},
		{"name":"b","display_name":"Zeta Agent","process":"zeta"}]`, string(item.Observed["services"]))

	item = buildItem(hostFacts{Hostname: "rec01", Services: []hostService{}}, "")
	assert.JSONEq(t, `[]`, string(item.Observed["services"]), "read, none: the list is cleared")

	item = buildItem(hostFacts{Hostname: "lin01"}, "")
	assert.NotContains(t, item.Observed, "services", "not read (Linux): nothing sent")

	item = buildItem(hostFacts{Hostname: "rec01", Unreadable: []string{"services"}}, "")
	assert.Contains(t, item.Keep, "services", "unreadable: the last list stays")
}

func TestWithoutKeysServices(t *testing.T) {
	req := ingest.Request{Items: []ingest.Item{{Observed: map[string]json.RawMessage{"os": json.RawMessage(`"x"`), "services": json.RawMessage(`[]`)}}}}
	other := ingest.Response{Errors: []ingest.ItemError{{Index: 0, Details: []string{"os: wrong"}}}}
	assert.False(t, len(withoutKeys(&req, other, "services")) > 0)
	require.Contains(t, req.Items[0].Observed, "services")

	old := ingest.Response{Errors: []ingest.ItemError{{Index: 0, Details: []string{"services: unknown attribute (not in the type's schema)"}}}}
	assert.True(t, len(withoutKeys(&req, old, "services")) > 0)
	assert.NotContains(t, req.Items[0].Observed, "services")
	assert.Contains(t, req.Items[0].Observed, "os")
	assert.False(t, len(withoutKeys(&req, old, "services")) > 0, "once only")

	req.Items[0].Observed["services"] = json.RawMessage(`[{"name":"a","listen_ports":[1]}]`)
	older := ingest.Response{Errors: []ingest.ItemError{{Index: 0, Details: []string{"services: at '/0': additional properties 'listen_ports' not allowed"}}}}
	assert.True(t, len(withoutKeys(&req, older, "services")) > 0, "a pack whose services lack this agent's keys")
}

func TestWithoutKeysGPUs(t *testing.T) {
	req := ingest.Request{Items: []ingest.Item{{Observed: map[string]json.RawMessage{
		"os": json.RawMessage(`"x"`), "services": json.RawMessage(`[]`), "gpus": json.RawMessage(`[]`)}}}}
	old := ingest.Response{Errors: []ingest.ItemError{{Index: 0, Details: []string{"gpus: unknown attribute (not in the type's schema)"}}}}
	assert.Equal(t, []string{"gpus"}, withoutKeys(&req, old, "services", "gpus"))
	assert.NotContains(t, req.Items[0].Observed, "gpus")
	assert.Contains(t, req.Items[0].Observed, "services")
}

func TestListenPortsByPID(t *testing.T) {
	any4, any6 := netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("::")
	got := listenPortsByPID([]socket{
		{Listen: true, LocalAddr: any4, LocalPort: 8090, PID: 10},
		{Listen: true, LocalAddr: any6, LocalPort: 8090, PID: 10}, // same port on IPv6
		{Listen: true, LocalAddr: any4, LocalPort: 554, PID: 10},
		{Listen: true, LocalAddr: any4, LocalPort: 8090, PID: 20},     // another instance
		{LocalAddr: any4, LocalPort: 50000, RemotePort: 443, PID: 10}, // outbound: not a listener
		{Listen: true, LocalAddr: any4, LocalPort: 22},                // no PID (Linux)
	})
	assert.Equal(t, map[uint32][]int{10: {554, 8090}, 20: {8090}}, got)
}

func TestVersions(t *testing.T) {
	assert.Equal(t, "23.2.1234.5", fixedVersion(23<<16|2, 1234<<16|5))
	assert.Equal(t, "", fixedVersion(0, 0), "not set")
	assert.Equal(t, "1.2.3.4", cleanVersion(" 1, 2, 3, 4 "))
	assert.Equal(t, "2023 R2", cleanVersion("2023 R2"))
}

func TestProgramDir(t *testing.T) {
	assert.Equal(t, `C:\Program Files\Example\Management Server\`, programDir(` C:\Program Files\Example\Management Server\ `, `C:\x.ico`), "InstallLocation first")
	assert.Equal(t, `C:\Program Files\Example\Log Server`, programDir("", `"C:\Program Files\Example\Log Server\Example.LogServer.exe",0`))
	assert.Equal(t, `C:\Program Files\App`, programDir("", `C:\Program Files\App\app.ico`))
	assert.Equal(t, `C:\Program Files\App`, programDir("", `C:\Program Files\App\app.exe,-101`))
	assert.Equal(t, "", programDir("", ""))
}

func TestTransposeGUID(t *testing.T) {
	packed, ok := transposeGUID("12345678123412341234123456789012")
	require.True(t, ok)
	assert.Equal(t, "87654321432143212143214365870921", packed)
	back, _ := transposeGUID(packed)
	assert.Equal(t, "12345678123412341234123456789012", back, "its own inverse")
	code, ok := productCode("87654321432143212143214365870921")
	require.True(t, ok)
	assert.Equal(t, "{12345678-1234-1234-1234-123456789012}", code)
	for _, bad := range []string{"", "1234", "0000000000000000000000000000000Z", "00000000000000000000000000000000"} {
		_, ok := productCode(bad)
		assert.False(t, ok, bad)
	}
}

func TestServicePackage(t *testing.T) {
	root := `C:\Windows`
	progs := []program{
		{Name: "Example Suite 2025", Version: "25.2.1", Code: "{AAAAAAAA-0000-0000-0000-000000000001}"}, // the bundle, listed
		{Name: "Example Management Server", Version: "25.2.100.1", Code: "{AAAAAAAA-0000-0000-0000-000000000002}", SystemComponent: true},
		{Name: "Example Service", Version: "25.2.100.1", Code: "{AAAAAAAA-0000-0000-0000-000000000003}", SystemComponent: true},
		{Name: "Example Agent", Version: "3.1", Location: `C:\Program Files\Example\Agent\`},
		{Name: "Example Tools", Version: "1", Location: `C:\Program Files\Example`}, // vendor folder: less specific
		{Name: "Broad", Version: "1", Location: `C:\Program Files`},                 // too broad
		{Name: "Hidden", Version: "1", Location: `C:\Program Files\Example\Hidden`, SystemComponent: true},
		{Name: "In Windows", Version: "1", Location: `C:\Windows\System32\Thing`},
		{Name: "Twin", Version: "1"}, {Name: "twin", Version: "2"},
		{Name: "Example Hotfix", Version: "25.2.100.2", Code: "{AAAAAAAA-0000-0000-0000-000000000009}", ReleaseType: "Hotfix"},
	}
	name := func(i int) string {
		if i < 0 {
			return ""
		}
		return progs[i].Name
	}
	for _, tc := range []struct{ exe, display, owner, want string }{
		// 1. Windows Installer's record wins, hidden or not, even over a
		// service named like another program.
		{`C:\Program Files\Example\Management Server\Mgmt.exe`, "Example Event Server", "{aaaaaaaa-0000-0000-0000-000000000002}", "Example Management Server"},
		{`C:\Program Files\Example\Agent\agent.exe`, "", "{AAAAAAAA-0000-0000-0000-000000000003}", "Example Service"},
		{`C:\x.exe`, "", "{AAAAAAAA-0000-0000-0000-000000000009}", ""}, // an update isn't a package
		// 2. the most specific listed folder.
		{`C:\Program Files\Example\Agent\agent.exe`, "", "", "Example Agent"},
		{`C:\Program Files\Example\Hidden\h.exe`, "", "", "Example Tools"}, // the hidden entry's folder doesn't count
		{`C:\Program Files\Example Extra\x.exe`, "", "", ""},               // a folder boundary, not a string prefix
		{`C:\Windows\System32\Thing\t.exe`, "", "", ""},
		// 3. the one program named like the service, shown or hidden.
		{`D:\Apps\rec.exe`, "example service", "", "Example Service"},
		{`D:\Apps\twin.exe`, "Twin", "", ""}, // two programs with the name: no guess
		{`D:\Apps\other.exe`, "Something Else", "", ""},
	} {
		assert.Equal(t, tc.want, name(servicePackage(tc.exe, tc.display, tc.owner, progs, root)), tc.exe+" "+tc.display)
	}
}

func TestPlacementEdges(t *testing.T) {
	f := hostFacts{Services: []hostService{{Name: "postgresql.service", Process: "postgres"}, {Name: "Postgres"}, {Name: "nginx.service", Process: "nginx"}}}
	host := ingest.Item{Type: "vm"}
	placementEdges(&host, f, "application")
	assert.Equal(t, []string{"deployed_on"}, host.Incoming)
	var names []string
	for _, e := range host.Relationships {
		assert.Equal(t, "deployed_on", e.Type)
		assert.Equal(t, "application", e.From.Type)
		names = append(names, e.From.Name)
	}
	assert.Equal(t, []string{"postgresql.service", "postgres", "nginx.service", "nginx"}, names, "each name once, ignoring case")

	req := ingest.Request{Items: []ingest.Item{host}}
	req.Items[0].Relationships = append(req.Items[0].Relationships, ingest.Edge{Type: "connects_to", To: ingest.Ref{Type: "endpoint", Address: "192.0.2.21"}})
	assert.True(t, withoutPlacement(&req))
	assert.Nil(t, req.Items[0].Incoming)
	assert.Len(t, req.Items[0].Relationships, 1, "the edges from the host stay")
	assert.False(t, withoutPlacement(&req))

	for name, f := range map[string]hostFacts{
		"unreadable": {Services: []hostService{{Name: "x"}}, Unreadable: []string{"services"}},
		"none read":  {},
	} {
		h := ingest.Item{Type: "vm"}
		placementEdges(&h, f, "application")
		assert.Nil(t, h.Incoming, name)
		assert.Empty(t, h.Relationships, name)
	}
	h := ingest.Item{Type: "vm"}
	placementEdges(&h, f, "")
	assert.Nil(t, h.Incoming, "application type none")

	assert.True(t, oldServer(&ingest.APIError{StatusCode: 400, Message: `invalid JSON body: json: unknown field "incoming"`}))
	assert.False(t, oldServer(&ingest.APIError{StatusCode: 422, Message: "validation failed"}))
}
