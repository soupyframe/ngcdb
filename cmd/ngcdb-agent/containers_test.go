// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/soupyframe/ngcdb/ingest"
)

// engineJSON is what GET /containers/json answers: a scaled Compose
// service, a plain running container, an exited one-off and a stopped
// Compose service.
const engineJSON = `[
 {"Names":["/shop-web-1"],"Image":"nginx:1.27","ImageID":"sha256:aaa","State":"running","Created":1700000100,
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"},
  "Ports":[{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":80,"PublicPort":8080,"Type":"tcp"}],
  "NetworkSettings":{"Networks":{"shop_default":{}}}},
 {"Names":["/shop-web-2"],"Image":"nginx:1.27","ImageID":"sha256:aaa","State":"running","Created":1700000200,
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"},
  "Ports":[{"PrivatePort":80,"PublicPort":8081,"Type":"tcp"}],
  "NetworkSettings":{"Networks":{"shop_default":{}}}},
 {"Names":["/registry"],"Image":"registry:2","ImageID":"sha256:bbb","State":"running","Created":1700000000,
  "Labels":{},"Ports":[{"PrivatePort":5000,"PublicPort":5000,"Type":"tcp"},{"PrivatePort":9000}],
  "NetworkSettings":{"Networks":{"bridge":{}}}},
 {"Names":["/quirky_darwin"],"Image":"alpine","ImageID":"sha256:ccc","State":"exited","Created":1700000300,
  "Labels":{},"Ports":[],"NetworkSettings":{"Networks":{"bridge":{}}}},
 {"Names":["/shop-worker-1"],"Image":"worker:3","ImageID":"sha256:ddd","State":"exited","Created":1700000400,
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"worker"},
  "Ports":[],"NetworkSettings":{"Networks":{}}}
]`

// fakeEngine serves body at /containers/json on a unix socket.
func fakeEngine(t *testing.T, body string) string {
	t.Helper()
	// Unix socket paths are short; t.TempDir() can be too long on some systems.
	sock := filepath.Join(t.TempDir(), "e.sock")
	l, err := net.Listen("unix", sock)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "1", r.URL.Query().Get("all"))
		_, _ = w.Write([]byte(body))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestReadContainersNoEngine(t *testing.T) {
	cs, err := readContainers(context.Background(), []string{filepath.Join(t.TempDir(), "none.sock")})
	require.NoError(t, err)
	assert.Empty(t, cs)
}

func TestReadContainersEngineError(t *testing.T) {
	_, err := readContainers(context.Background(), []string{fakeEngine(t, `not json`)})
	require.Error(t, err)
	assert.NotErrorIs(t, err, errEngineDown, "the engine is there, its containers are unknown")
}

// deadSocket is a socket path nothing listens on.
func deadSocket(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "d.sock")
	require.NoError(t, os.WriteFile(p, nil, 0o600))
	return p
}

// A socket left behind by one engine doesn't hide the other.
func TestReadContainersDeadSocket(t *testing.T) {
	live := fakeEngine(t, `[{"Names":["/registry"],"State":"running"}]`)
	cs, err := readContainers(context.Background(), []string{deadSocket(t), live})
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, "registry", cs[0].Name)

	cs, err = readContainers(context.Background(), []string{deadSocket(t)})
	assert.ErrorIs(t, err, errEngineDown)
	assert.Empty(t, cs)
}

// The engines' sockets are looked for under the host's root, so reading a
// fake host never reads the machine's own engine.
func TestGatherReadsEngineUnderRoot(t *testing.T) {
	root := fakeRoot(t, map[string]string{"proc/sys/kernel/hostname": "app01\n", "proc/net/tcp": "", "var/run/docker.sock": ""})
	h := linuxHost{Root: root, Run: fakeRun(map[string]string{"systemd-detect-virt --container": "none\n"}),
		SocketOwners: func() map[string]sockOwner { return nil }}
	f, err := h.gather(context.Background())
	require.NoError(t, err)
	assert.ErrorIs(t, f.EngineErr, errEngineDown)
}

// Containers whose name is not lasting are left out: a compose run one-off
// (which carries its service's labels), an orchestrator's, a pod's infra.
func TestTransientContainers(t *testing.T) {
	cs, err := readContainers(context.Background(), []string{fakeEngine(t, `[
 {"Names":["/shop-web-run-1a2b"],"State":"running","Created":1700000900,
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web","com.docker.compose.oneoff":"True"}},
 {"Names":["/shop-web-1"],"State":"running","Created":1700000100,
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web","com.docker.compose.oneoff":"False"}},
 {"Names":["/shop-migrate-run-9"],"State":"exited",
  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"migrate","com.docker.compose.oneoff":"True"}},
 {"Names":["/stack_web.1.abc123"],"State":"running","Labels":{"com.docker.swarm.task.id":"abc123"}},
 {"Names":["/k8s_web_web-0_default"],"State":"running","Labels":{"io.kubernetes.pod.uid":"u"}},
 {"Names":["/0123456789ab-infra"],"State":"running"}
]`)})
	require.NoError(t, err)
	g := groupContainers(cs, nil)
	require.Len(t, g, 1)
	assert.Equal(t, "shop/web", g[0].Ref)
	assert.Equal(t, 1, g[0].Replicas)
	assert.Equal(t, "shop-web-1", g[0].Rep.Name)
}

func TestEngineState(t *testing.T) {
	for in, want := range map[string]string{"running": "running", "Exited": "exited", "stopped": "exited",
		"stopping": "running", "configured": "created", "initialized": "created", "unknown": "", "": ""} {
		assert.Equal(t, want, engineState(in), in)
	}
	items := containerItems(ingest.Item{Type: "vm"}, hostFacts{Hostname: "app01", Containers: []hostContainer{{Name: "registry"}}}, nil)
	require.Len(t, items, 1)
	assert.NotContains(t, items[0].Observed, "state", "a state the type doesn't allow is not sent")
}

func TestContainerItems(t *testing.T) {
	cs, err := readContainers(context.Background(), []string{fakeEngine(t, engineJSON)})
	require.NoError(t, err)
	require.Len(t, cs, 5)

	host := ingest.Item{Type: "server", Identity: map[string]json.RawMessage{"fqdn": json.RawMessage(`"app01.example.local"`)}}
	items := containerItems(host, hostFacts{Hostname: "app01", FQDN: "app01.example.local", Containers: cs}, nil)

	// The exited one-off is left out; the stopped Compose service stays; a
	// scaled service is one CI named by project and service, not container.
	require.Len(t, items, 3)
	refs := map[string]ingest.Item{}
	for _, it := range items {
		assert.Equal(t, "container", it.Type)
		assert.NotContains(t, it.Observed, "container_id")
		var ref string
		require.NoError(t, json.Unmarshal(it.Identity["container_ref"], &ref))
		refs[ref] = it
		require.Len(t, it.Relationships, 1)
		assert.Equal(t, "container_on", it.Relationships[0].Type)
		assert.Equal(t, "server", it.Relationships[0].To.Type)
		assert.JSONEq(t, `"app01.example.local"`, string(it.Relationships[0].To.Identity["fqdn"]))
	}
	assert.Contains(t, refs, "app01.example.local/shop/web")
	assert.Contains(t, refs, "app01.example.local/shop/worker")
	assert.Contains(t, refs, "app01.example.local/registry")

	web := refs["app01.example.local/shop/web"]
	assert.Equal(t, "app01/web", web.Name)
	assert.JSONEq(t, `"shop-web-2"`, string(web.Observed["container_name"])) // the newest running one
	assert.JSONEq(t, `2`, string(web.Observed["replicas"]))
	assert.JSONEq(t, `[8080,8081]`, string(web.Observed["published_ports"]))
	assert.JSONEq(t, `"running"`, string(web.Observed["state"]))
	assert.JSONEq(t, `"shop"`, string(web.Observed["compose_project"]))
	assert.JSONEq(t, `["shop_default"]`, string(web.Observed["networks"]))

	reg := refs["app01.example.local/registry"]
	assert.Equal(t, "app01/registry", reg.Name)
	assert.JSONEq(t, `[5000]`, string(reg.Observed["published_ports"]))
	assert.NotContains(t, reg.Observed, "compose_service")

	worker := refs["app01.example.local/shop/worker"]
	assert.JSONEq(t, `"exited"`, string(worker.Observed["state"]))
	assert.JSONEq(t, `0`, string(worker.Observed["replicas"]))
}

// A recreated container (new name, new ID) is the same CI.
func TestContainerIdentityIgnoresRecreate(t *testing.T) {
	a := []hostContainer{{Name: "shop-web-1", Project: "shop", Service: "web", State: "running"}}
	b := []hostContainer{{Name: "shop_web_7", Project: "shop", Service: "web", State: "running"}}
	h := ingest.Item{Type: "vm", Identity: map[string]json.RawMessage{"name": json.RawMessage(`"app01"`)}}
	ia := containerItems(h, hostFacts{Hostname: "app01", Containers: a}, nil)
	ib := containerItems(h, hostFacts{Hostname: "app01", Containers: b}, nil)
	require.Len(t, ia, 1)
	require.Len(t, ib, 1)
	assert.Equal(t, ia[0].Identity, ib[0].Identity)
}

func TestContainerExclude(t *testing.T) {
	cs := []hostContainer{
		{Name: "ci-runner-1", State: "running"},
		{Name: "shop-web-1", Project: "shop", Service: "web", State: "running"},
		{Name: "registry", State: "running"},
	}
	g := groupContainers(cs, []string{"ci-*", "web"})
	require.Len(t, g, 1)
	assert.Equal(t, "registry", g[0].Ref)
}

func TestNoContainersNoItems(t *testing.T) {
	assert.Nil(t, containerItems(ingest.Item{}, hostFacts{Hostname: "app01"}, nil))
}

func TestWithoutTypes(t *testing.T) {
	req := ingest.Request{Items: []ingest.Item{{Type: "server"}, {Type: "container"}, {Type: "endpoint"}, {Type: "container"}, {Type: controllerType}}}
	assert.Equal(t, []string{"container"}, withoutTypes(&req, "container"))
	require.Len(t, req.Items, 3)
	assert.Empty(t, withoutTypes(&req, "container"))
	assert.Equal(t, []string{controllerType}, withoutTypes(&req, optionalTypes...))
	require.Len(t, req.Items, 2)

	// Only a missing type drops them all, whatever else was rejected; a
	// container refused for a value of its own doesn't.
	req = ingest.Request{Items: []ingest.Item{{Type: "server"}, {Type: "container"}, {Type: controllerType}}}
	noType := ingest.ItemError{Index: 1, Details: []string{`unknown CI type "container"`}}
	noMC := ingest.ItemError{Index: 2, Details: []string{`unknown CI type "management_controller"`}}
	assert.Equal(t, []string{"container"}, unknownTypes(req, ingest.Response{Errors: []ingest.ItemError{noType}}, optionalTypes...))
	assert.Equal(t, []string{"container", controllerType}, unknownTypes(req, ingest.Response{Errors: []ingest.ItemError{{Index: 0}, noMC, noType}}, optionalTypes...))
	assert.Empty(t, unknownTypes(req, ingest.Response{Errors: []ingest.ItemError{{Index: 1, Details: []string{"state: value must be one of"}}}}, optionalTypes...))
	assert.Empty(t, unknownTypes(req, ingest.Response{}, optionalTypes...))
}
