// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// pveClient reads the Proxmox VE API (/api2/json) with an API token.
type pveClient struct {
	base   string // https://host:8006
	auth   string // PVEAPIToken=user@realm!name=secret
	client *http.Client
}

func newPVEClient(c clusterConfig, hc *http.Client) *pveClient {
	return &pveClient{base: c.URL, auth: "PVEAPIToken=" + c.TokenID + "=" + c.Secret, client: hc}
}

// pveError is a non-2xx answer from the Proxmox VE API.
type pveError struct {
	Path   string
	Status int
	Msg    string
}

func (e *pveError) Error() string {
	return fmt.Sprintf("GET %s: %d %s", e.Path, e.Status, e.Msg)
}

// get fetches path (relative to /api2/json) and decodes its "data" into out.
func (p *pveClient) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api2/json"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", p.auth)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if resp.StatusCode/100 != 2 {
		// Proxmox puts the reason in the status text; the body is often
		// {"data":null} or a JSON object with "message" or "errors".
		msg := strings.TrimSpace(resp.Status)
		if _, after, ok := strings.Cut(msg, " "); ok {
			msg = after
		}
		var envelope struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &envelope) == nil && envelope.Message != "" {
			msg = strings.TrimSpace(envelope.Message)
		}
		return &pveError{Path: path, Status: resp.StatusCode, Msg: msg}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("GET %s: decode: %w", path, err)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("GET %s: decode data: %w", path, err)
	}
	return nil
}

// resource is one row of GET /cluster/resources. Only the fields the
// collector uses are listed.
type resource struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"` // node, qemu, lxc, storage, sdn, pool
	Node     string    `json:"node"`
	VMID     pveNumber `json:"vmid"`
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	Template pveNumber `json:"template"`
	HAState  string    `json:"hastate"`
	MaxMem   pveNumber `json:"maxmem"`
	Pool     string    `json:"pool"` // the guest's resource pool, if any
}

func (p *pveClient) resources(ctx context.Context) ([]resource, error) {
	var out []resource
	return out, p.get(ctx, "/cluster/resources", &out)
}

// nodeStatus is GET /nodes/{node}/status (the fields used).
type nodeStatus struct {
	CPUInfo struct {
		Model   string    `json:"model"`
		Cores   pveNumber `json:"cores"`
		Sockets pveNumber `json:"sockets"`
		CPUs    pveNumber `json:"cpus"`
	} `json:"cpuinfo"`
	Memory struct {
		Total pveNumber `json:"total"`
	} `json:"memory"`
	PVEVersion string `json:"pveversion"`
	KVersion   string `json:"kversion"`
}

func (p *pveClient) nodeStatus(ctx context.Context, node string) (nodeStatus, error) {
	var out nodeStatus
	return out, p.get(ctx, "/nodes/"+url.PathEscape(node)+"/status", &out)
}

// nodeDNS is GET /nodes/{node}/dns (the fields used): the node's DNS
// search domain, from its /etc/resolv.conf.
type nodeDNS struct {
	Search string `json:"search"`
}

func (p *pveClient) nodeDNS(ctx context.Context, node string) (nodeDNS, error) {
	var out nodeDNS
	return out, p.get(ctx, "/nodes/"+url.PathEscape(node)+"/dns", &out)
}

// vmConfig is GET /nodes/{node}/qemu/{vmid}/config. Values are kept raw:
// Proxmox returns some numbers as strings, and NICs are dynamic keys (net0…).
type vmConfig map[string]json.RawMessage

func (p *pveClient) vmConfig(ctx context.Context, node string, vmid int64) (vmConfig, error) {
	var out vmConfig
	return out, p.get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid), &out)
}

// agentInterface is one entry of the guest agent's network-get-interfaces.
type agentInterface struct {
	Name        string `json:"name"`
	HWAddr      string `json:"hardware-address"`
	IPAddresses []struct {
		Address string `json:"ip-address"`
		Type    string `json:"ip-address-type"`
	} `json:"ip-addresses"`
}

func (p *pveClient) agentInterfaces(ctx context.Context, node string, vmid int64) ([]agentInterface, error) {
	var out struct {
		Result []agentInterface `json:"result"`
	}
	err := p.get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/agent/network-get-interfaces", url.PathEscape(node), vmid), &out)
	return out.Result, err
}

// pveNumber decodes a JSON number or a numeric string (Proxmox uses both).
type pveNumber int64

func (n *pveNumber) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		*n = pveNumber(i)
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("not a number: %s", b)
	}
	*n = pveNumber(f)
	return nil
}

// str returns a config value as a string (numbers are formatted).
func (c vmConfig) str(key string) (string, bool) {
	raw, ok := c[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String(), true
	}
	return "", false
}

// int returns a config value as an integer, accepting "4", 4 and the
// property-string form "current=4" (used by memory).
func (c vmConfig) int(key string) (int64, bool) {
	s, ok := c.str(key)
	if !ok {
		return 0, false
	}
	first, props := propertyString(s)
	if v, ok := props["current"]; ok {
		first = v
	}
	i, err := strconv.ParseInt(first, 10, 64)
	return i, err == nil
}

// bool returns a config flag ("1", 1, "enabled=1" all mean true).
func (c vmConfig) bool(key string) bool {
	s, ok := c.str(key)
	if !ok {
		return false
	}
	first, props := propertyString(s)
	if v, ok := props["enabled"]; ok {
		first = v
	}
	b, err := strconv.ParseBool(first)
	return err == nil && b
}

// propertyString splits a Proxmox property string such as
// "uuid=…,manufacturer=…" or "1,fstrim_cloned_disks=1" into its leading
// unnamed value (if any) and its key=value pairs.
func propertyString(s string) (first string, props map[string]string) {
	props = map[string]string{}
	for i, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			if i == 0 {
				first = k
			}
			continue
		}
		props[k] = v
	}
	return first, props
}

// storage is one entry of GET /storage (the cluster's storage
// configuration; the fields used).
type storage struct {
	Storage   string    `json:"storage"`
	Type      string    `json:"type"` // "pbs" for Proxmox Backup Server
	Server    string    `json:"server"`
	Datastore string    `json:"datastore"`
	Namespace string    `json:"namespace"`
	Nodes     string    `json:"nodes"` // comma-separated; "" means every node
	Disable   pveNumber `json:"disable"`
}

func (p *pveClient) storages(ctx context.Context) ([]storage, error) {
	var out []storage
	return out, p.get(ctx, "/storage", &out)
}

// backupEntry is one backup in GET /nodes/{node}/storage/{storage}/content
// (content=backup; the fields used).
type backupEntry struct {
	VolID        string    `json:"volid"`
	VMID         pveNumber `json:"vmid"`
	CTime        pveNumber `json:"ctime"`
	Subtype      string    `json:"subtype"` // qemu or lxc
	Size         pveNumber `json:"size"`
	Encrypted    string    `json:"encrypted"` // the key fingerprint; "" when not encrypted
	Protected    pveNumber `json:"protected"`
	Verification *struct {
		State string `json:"state"` // ok or failed
	} `json:"verification"`
}

func (p *pveClient) backups(ctx context.Context, node, store string) ([]backupEntry, error) {
	var out []backupEntry
	return out, p.get(ctx, fmt.Sprintf("/nodes/%s/storage/%s/content?content=backup", url.PathEscape(node), url.PathEscape(store)), &out)
}

// storageStatus is GET /nodes/{node}/storage/{storage}/status (the fields
// used): for a Proxmox Backup Server storage, the datastore's size.
type storageStatus struct {
	Total pveNumber `json:"total"`
	Used  pveNumber `json:"used"`
}

func (p *pveClient) storageStatus(ctx context.Context, node, store string) (storageStatus, error) {
	var out storageStatus
	return out, p.get(ctx, fmt.Sprintf("/nodes/%s/storage/%s/status", url.PathEscape(node), url.PathEscape(store)), &out)
}

// privileges is GET /access/permissions?path=P: the asking token's
// effective privileges on that path (a privilege listed is held; its
// value only says whether it propagates).
func (p *pveClient) privileges(ctx context.Context, path string) (map[string]bool, error) {
	var out map[string]map[string]json.RawMessage
	if err := p.get(ctx, "/access/permissions?path="+url.QueryEscape(path), &out); err != nil {
		return nil, err
	}
	privs := map[string]bool{}
	for k := range out[path] {
		privs[k] = true
	}
	return privs, nil
}

// backupJob is one scheduled backup job in GET /cluster/backup (the fields
// used). Which guests it takes: the pool's members, else the vmid list,
// else every guest less exclude when all is set; with node set, only
// guests on that node. A job is enabled unless enabled is 0.
type backupJob struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"` // vzdump
	Enabled  *pveNumber      `json:"enabled"`
	Schedule string          `json:"schedule"`
	Storage  string          `json:"storage"`
	All      pveNumber       `json:"all"`
	VMID     string          `json:"vmid"`
	Pool     string          `json:"pool"`
	Exclude  string          `json:"exclude"`
	Node     string          `json:"node"`
	Mode     string          `json:"mode"`
	Prune    json.RawMessage `json:"prune-backups"` // "keep-daily=7,…" or an object
}

func (p *pveClient) backupJobs(ctx context.Context) ([]backupJob, error) {
	var out []backupJob
	return out, p.get(ctx, "/cluster/backup", &out)
}

// pciDevice is one entry of GET /nodes/{node}/hardware/pci (the fields
// used). The list needs Sys.Audit on / (PVEAuditor has it).
type pciDevice struct {
	ID         string    `json:"id"`     // "0000:01:00.0"
	Class      string    `json:"class"`  // "0x030000"
	Vendor     string    `json:"vendor"` // "0x10de"
	Device     string    `json:"device"`
	VendorName string    `json:"vendor_name"`
	DeviceName string    `json:"device_name"`
	Mdev       pveNumber `json:"mdev"` // 1: can make mediated devices (vGPU)
}

func (p *pveClient) nodePCI(ctx context.Context, node string) ([]pciDevice, error) {
	var out []pciDevice
	return out, p.get(ctx, "/nodes/"+url.PathEscape(node)+"/hardware/pci", &out)
}

// pciMapping is one entry of GET /cluster/mapping/pci (Proxmox VE 8):
// a named set of host devices, one or more per node, that a VM's hostpci
// can name instead of an address. Each map entry is a property string
// "node=…,path=0000:01:00.0[;…],id=10de:2204,…". Entries need
// Mapping.Audit (PVEAuditor has it); others are left out silently.
type pciMapping struct {
	ID  string   `json:"id"`
	Map []string `json:"map"`
}

func (p *pveClient) pciMappings(ctx context.Context) ([]pciMapping, error) {
	var out []pciMapping
	return out, p.get(ctx, "/cluster/mapping/pci", &out)
}
