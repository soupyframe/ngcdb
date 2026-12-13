// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	fakeTokenID = "ngcdb@pve!collector"
	fakeSecret  = "00000000-0000-4000-8000-000000000000"
)

// fakeCluster is a fixture file: what a Proxmox VE cluster's API returns.
type fakeCluster struct {
	Resources []map[string]any           `json:"resources"`
	Nodes     map[string]json.RawMessage `json:"nodes"`
	DNS       map[string]json.RawMessage `json:"dns"` // by node; none: 404
	Configs   map[string]json.RawMessage `json:"configs"`
	Agents    map[string]json.RawMessage `json:"agents"`
	Storages  json.RawMessage            `json:"storages"`
	Backups   map[string]json.RawMessage `json:"backups"`        // by storage
	Jobs      json.RawMessage            `json:"jobs"`           // GET /cluster/backup; none: []
	StorStat  map[string]json.RawMessage `json:"storage_status"` // by storage
	// Privileges by path for GET /access/permissions; a path not listed
	// has every privilege the collector checks.
	Privileges map[string][]string        `json:"privileges"`
	PCI        map[string]json.RawMessage `json:"pci"`      // by node; none: []
	Mappings   json.RawMessage            `json:"mappings"` // GET /cluster/mapping/pci; none: []
}

// fakePVE serves a fakeCluster as /api2/json, checking the API token.
type fakePVE struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	data     fakeCluster
	hidden   map[int]bool   // VMIDs left out of /cluster/resources
	failures map[string]int // path (after /api2/json) → status to answer
	requests []string
}

func newFakePVE(t *testing.T, fixture string) *fakePVE {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", fixture))
	require.NoError(t, err)
	f := &fakePVE{t: t, hidden: map[int]bool{}, failures: map[string]int{}}
	require.NoError(t, json.Unmarshal(b, &f.data))
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// spec is a -cluster spec for this fake (TLS verification off: the test
// server's certificate is self-signed).
func (f *fakePVE) spec(name string) string {
	return fmt.Sprintf("name=%s,url=%s,token-id=%s,domain=example.local,insecure", name, f.srv.URL, fakeTokenID)
}

func (f *fakePVE) config(name string) clusterConfig {
	return clusterConfig{Name: name, URL: f.srv.URL, TokenID: fakeTokenID, Secret: fakeSecret, Insecure: true, Domain: "example.local"}
}

func (f *fakePVE) hide(vmid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hidden[vmid] = true
}

// grant sets the token's privileges on a path.
func (f *fakePVE) grant(path string, privs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data.Privileges == nil {
		f.data.Privileges = map[string][]string{}
	}
	f.data.Privileges[path] = privs
}

func (f *fakePVE) fail(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[path] = status
}

func (f *fakePVE) errorReply(w http.ResponseWriter, status int, msg string) {
	// Proxmox sends the reason as the HTTP status text and {"data":null}.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"data":null,"message":%q}`, msg)
}

func (f *fakePVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.errorReply(w, http.StatusNotImplemented, "read-only fake")
		return
	}
	if r.Header.Get("Authorization") != "PVEAPIToken="+fakeTokenID+"="+fakeSecret {
		f.errorReply(w, http.StatusUnauthorized, "authentication failure")
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/api2/json")
	if !ok {
		http.NotFound(w, r)
		return
	}
	f.requests = append(f.requests, path)
	if status, ok := f.failures[path]; ok {
		f.errorReply(w, status, "injected failure")
		return
	}

	var data any
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/cluster/resources":
		var rows []map[string]any
		for _, row := range f.data.Resources {
			if id, ok := row["vmid"].(float64); ok && f.hidden[int(id)] {
				continue
			}
			rows = append(rows, row)
		}
		data = rows
	case path == "/storage":
		data = f.data.Storages
	case path == "/access/permissions":
		p := r.URL.Query().Get("path")
		privs, ok := f.data.Privileges[p]
		if !ok {
			privs = []string{"Datastore.Audit", "Datastore.AllocateSpace", "VM.Audit", "VM.Backup"}
		}
		m := map[string]int{}
		for _, k := range privs {
			m[k] = 1
		}
		data = map[string]any{p: m}
	case path == "/cluster/backup":
		data = []any{}
		if len(f.data.Jobs) > 0 {
			data = f.data.Jobs
		}
	case len(parts) == 5 && parts[0] == "nodes" && parts[2] == "storage" && parts[4] == "status":
		st, ok := f.data.StorStat[parts[3]]
		if !ok {
			f.errorReply(w, http.StatusInternalServerError, "storage '"+parts[3]+"' does not exist")
			return
		}
		data = st
	case path == "/cluster/mapping/pci":
		data = []any{}
		if len(f.data.Mappings) > 0 {
			data = f.data.Mappings
		}
	case len(parts) == 4 && parts[0] == "nodes" && parts[2] == "hardware" && parts[3] == "pci":
		if d, ok := f.data.PCI[parts[1]]; ok {
			data = d
		} else {
			data = []any{}
		}
	case len(parts) == 5 && parts[0] == "nodes" && parts[2] == "storage" && parts[4] == "content":
		if r.URL.Query().Get("content") != "backup" {
			http.NotFound(w, r)
			return
		}
		b, ok := f.data.Backups[parts[3]]
		if !ok {
			f.errorReply(w, http.StatusInternalServerError, "storage '"+parts[3]+"' does not exist")
			return
		}
		data = b
	case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "status":
		st, ok := f.data.Nodes[parts[1]]
		if !ok {
			f.errorReply(w, http.StatusInternalServerError, "no route to host")
			return
		}
		data = st
	case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "dns":
		d, ok := f.data.DNS[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data = d
	case len(parts) >= 5 && parts[0] == "nodes" && parts[2] == "qemu":
		vmid, _ := strconv.Atoi(parts[3])
		if !f.vmOn(parts[1], vmid) {
			f.errorReply(w, http.StatusInternalServerError, fmt.Sprintf("Configuration file 'nodes/%s/qemu-server/%d.conf' does not exist", parts[1], vmid))
			return
		}
		switch strings.Join(parts[4:], "/") {
		case "config":
			data = f.data.Configs[parts[3]]
		case "agent/network-get-interfaces":
			res, ok := f.data.Agents[parts[3]]
			if !ok {
				f.errorReply(w, http.StatusInternalServerError, "QEMU guest agent is not running")
				return
			}
			data = map[string]json.RawMessage{"result": res}
		default:
			http.NotFound(w, r)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// vmOn reports whether the fixture has the VM on that node (the real API
// only serves a VM's config from the node it lives on).
func (f *fakePVE) vmOn(node string, vmid int) bool {
	for _, row := range f.data.Resources {
		if id, ok := row["vmid"].(float64); ok && int(id) == vmid && row["node"] == node {
			return true
		}
	}
	return false
}
