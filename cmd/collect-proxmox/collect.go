// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/netif"
)

var (
	fqdnPattern = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	nicPattern  = regexp.MustCompile(`^net[0-9]+$`)
	// The last label of an FQDN, its top-level domain, is never all digits
	// (RFC 3696 §2), so a name that ends in an IPv4 address is not one.
	tldPattern = regexp.MustCompile(`\.[0-9-]*[A-Za-z][A-Za-z0-9-]*$`)
)

// isFQDN reports whether s is a dotted host name: "app01.example.local",
// not "app01-192.0.2.10" or "vm-1.5".
func isFQDN(s string) bool {
	return fqdnPattern.MatchString(s) && tldPattern.MatchString(s)
}

// A Proxmox VE node is reported as a server CI (schema-packs/infra) whose
// observed roles are [hypervisor]. The server may have other roles the
// collector can't see; the schema's drift rule (covers) allows that.
const (
	typeServer     = "server"
	roleHypervisor = "hypervisor"
)

// Keys the collector sometimes can't read. It then lists them in the item's
// Keep, so a snapshot leaves their previous values alone instead of
// removing them.
var (
	nodeStatusKeys = []string{"cpu_model", "cpu_cores", "cpu_sockets", "cpu_threads", "memory_mb", "hypervisor_version", "kernel_version"}
	agentKeys      = []string{"guest_agent", "ip_addresses"}
)

// collection is what one cluster run produced.
type collection struct {
	Request ingest.Request
	// Warnings are problems that didn't stop the run (an unreachable VM
	// config, a node whose status failed).
	Warnings []string
	// Degraded is set when some VMs could not be read: the request is then
	// sent as a delta (upserts only), because a snapshot would wrongly mark
	// the missing VMs stale.
	Degraded bool
	// Backups is the backup request (backup datastores, and each VM's
	// backup attributes and backed_up_to edges), sent after Request with
	// the backup source. Nil when backups are off or a backup storage could
	// not be read; the previous values then stay.
	Backups *ingest.Request
}

// collector reads one cluster.
type collector struct {
	cfg         clusterConfig
	pve         *pveClient
	concurrency int
	// backups enables the backup request (Proxmox Backup Server storages).
	backups bool
}

// collect reads the cluster and builds one ingest request for it. An error
// means the cluster could not be read at all, and nothing should be sent.
func (c *collector) collect(ctx context.Context) (collection, error) {
	var out collection
	res, err := c.pve.resources(ctx)
	if err != nil {
		return out, err
	}

	var nodes, vms []resource
	for _, r := range res {
		switch {
		case r.Type == "node":
			nodes = append(nodes, r)
		case r.Type == "qemu" && r.Template == 0:
			vms = append(vms, r)
		}
	}
	if len(nodes) == 0 {
		// A token without Sys.Audit sees no nodes. Sending an empty
		// snapshot would mark every CI of the cluster stale.
		return out, errors.New("GET /cluster/resources returned no nodes (does the token have the PVEAuditor role on /?)")
	}
	// A role granted on /vms replaces what the token inherits from /, so
	// one without VM.Audit there (the backup role alone, say) hides every
	// VM, and a snapshot would mark them all stale. If the privileges
	// can't be read, collection goes ahead.
	if privs, err := c.pve.privileges(ctx, "/vms"); err == nil && !privs["VM.Audit"] {
		return out, errors.New("the token has no VM.Audit on /vms, so it sees no VMs: a role granted on /vms replaces the PVEAuditor role from /; " +
			"grant PVEAuditor on /vms too (README, \"Token setup\")")
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Node < nodes[j].Node })
	sort.Slice(vms, func(i, j int) bool { return vms[i].VMID < vms[j].VMID })

	domains, warns := c.nodeDomains(ctx, nodes)
	out.Warnings = append(out.Warnings, warns...)
	nodeIdentity := map[string]map[string]json.RawMessage{}
	gc := gpuContext{pci: map[string]pciIndex{}}
	var items []ingest.Item
	for _, n := range nodes {
		item, warn := c.nodeItem(ctx, n, domains[n.Node])
		if warn != "" {
			out.Warnings = append(out.Warnings, warn)
		}
		if warn := c.addNodeGPUs(ctx, n, &item, gc); warn != "" {
			out.Warnings = append(out.Warnings, warn)
		}
		nodeIdentity[n.Node] = item.Identity
		items = append(items, item)
	}
	if maps, err := c.pve.pciMappings(ctx); err != nil {
		gc.mapErr = err
	} else {
		gc.mappings = map[string]pciMapping{}
		for _, m := range maps {
			gc.mappings[m.ID] = m
		}
	}

	vmItems := make([]*ingest.Item, len(vms))
	vmCreated := make([]int64, len(vms))
	vmErrs := make([]error, len(vms))
	vmWarns := make([]string, len(vms))
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(c.concurrency, 1))
	for i, r := range vms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			vmItems[i], vmCreated[i], vmWarns[i], vmErrs[i] = c.vmItem(ctx, r, nodeIdentity[r.Node], gc)
		}()
	}
	wg.Wait()
	var read []vmRead
	for i := range vms {
		if vmWarns[i] != "" {
			out.Warnings = append(out.Warnings, vmWarns[i])
		}
		if vmErrs[i] != nil {
			out.Warnings = append(out.Warnings, vmErrs[i].Error())
			out.Degraded = true
			continue
		}
		read = append(read, vmRead{item: vmItems[i], vmid: int64(vms[i].VMID), node: vms[i].Node, pool: vms[i].Pool,
			created: vmCreated[i], running: vms[i].Status == "running"})
	}
	read, warns = sharedIdentities(read)
	out.Warnings = append(out.Warnings, warns...)
	for _, v := range read {
		items = append(items, *v.item)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}

	mode := ingest.ModeSnapshot
	if out.Degraded {
		mode = ingest.ModeDelta
	}
	out.Request = ingest.Request{Mode: mode, Scope: map[string]string{"cluster": c.cfg.Name}, Items: items}
	if c.backups {
		req, warns, err := c.backupRequest(ctx, nodes, read)
		out.Warnings = append(out.Warnings, warns...)
		if err != nil {
			out.Warnings = append(out.Warnings, "backups not sent this run: "+err.Error())
		} else {
			// Same mode: a VM left out of a degraded run must not go stale.
			req.Mode = mode
			out.Backups = &req
		}
	}
	return out, nil
}

// nodeDomains returns the DNS domain that makes each node's FQDN. With
// domain= set, that is it for every node, and no request is made.
// Otherwise each online node's DNS search domain is read
// (GET /nodes/{node}/dns). A node whose domain can't be read (offline, or
// no search domain) takes the one most of the others have, so its
// identity doesn't flip between fqdn and name from run to run. A node left
// with none is identified by name, with a warning: an agent on it sends its
// FQDN, never its name, and would make a second server CI.
func (c *collector) nodeDomains(ctx context.Context, nodes []resource) (map[string]string, []string) {
	out := map[string]string{}
	if c.cfg.Domain != "" {
		for _, n := range nodes {
			out[n.Node] = c.cfg.Domain
		}
		return out, nil
	}
	var warns []string
	count := map[string]int{}
	for _, n := range nodes {
		if n.Status != "online" || strings.Contains(n.Node, ".") {
			continue
		}
		dns, err := c.pve.nodeDNS(ctx, n.Node)
		if err != nil {
			warns = append(warns, fmt.Sprintf("node %s: DNS search domain: %v", n.Node, err))
			continue
		}
		if f := strings.Fields(dns.Search); len(f) > 0 {
			if d := strings.ToLower(strings.Trim(f[0], ".")); d != "" {
				out[n.Node] = d
				count[d]++
			}
		}
	}
	common := ""
	for d, k := range count {
		if k > count[common] || (k == count[common] && d < common) {
			common = d
		}
	}
	for _, n := range nodes {
		if strings.Contains(n.Node, ".") || out[n.Node] != "" {
			continue
		}
		if common != "" {
			out[n.Node] = common
			continue
		}
		warns = append(warns, fmt.Sprintf("node %s: no domain= and no DNS search domain, so it is identified by name; "+
			"set domain= so that node name + domain equals the host's `hostname -f`, or an ngcdb-agent on it makes a second server CI", n.Node))
	}
	return out, warns
}

// nodeItem builds the item for a Proxmox VE node: a server CI with the
// observed role "hypervisor". The API offers no DMI UUID or serial, so the
// identity is the FQDN (node name plus domain, from nodeDomains) or,
// without a domain, the node name.
func (c *collector) nodeItem(ctx context.Context, n resource, domain string) (ingest.Item, string) {
	identity := map[string]json.RawMessage{}
	fqdn := n.Node
	if domain != "" && !strings.Contains(fqdn, ".") {
		fqdn += "." + domain
	}
	if isFQDN(fqdn) {
		identity["fqdn"] = raw(strings.ToLower(fqdn))
	} else {
		identity["name"] = raw(n.Node)
	}

	status := n.Status
	if status != "online" && status != "offline" {
		status = "unknown"
	}
	obs := map[string]json.RawMessage{
		"role":              raw([]string{roleHypervisor}),
		"cluster":           raw(c.cfg.Name),
		"hypervisor_status": raw(status),
	}
	item := ingest.Item{Type: typeServer, Name: n.Node, Identity: identity, Observed: obs}
	if status != "online" {
		item.Keep = nodeStatusKeys
		return item, ""
	}
	st, err := c.pve.nodeStatus(ctx, n.Node)
	if err != nil {
		// The node is still reported; its hardware attributes keep their
		// previous values.
		item.Keep = nodeStatusKeys
		return item, fmt.Sprintf("node %s: %v", n.Node, err)
	}
	if st.CPUInfo.Model != "" {
		obs["cpu_model"] = raw(strings.TrimSpace(st.CPUInfo.Model))
	}
	if cores := int64(st.CPUInfo.Cores) * max(int64(st.CPUInfo.Sockets), 1); cores > 0 {
		obs["cpu_cores"] = raw(cores)
	}
	if st.CPUInfo.Sockets > 0 {
		obs["cpu_sockets"] = raw(int64(st.CPUInfo.Sockets))
	}
	if st.CPUInfo.CPUs > 0 {
		obs["cpu_threads"] = raw(int64(st.CPUInfo.CPUs))
	}
	if st.Memory.Total > 0 {
		obs["memory_mb"] = raw(int64(st.Memory.Total) / (1 << 20))
	}
	if v := pveManagerVersion(st.PVEVersion); v != "" {
		obs["hypervisor_version"] = raw(v)
	}
	if st.KVersion != "" {
		obs["kernel_version"] = raw(st.KVersion)
	}
	return item, ""
}

// vmItem builds the item for a QEMU VM, and returns the VM's creation time
// (Unix seconds from its config's meta, 0 if unknown). An error means the
// VM's config could not be read; the VM is then left out of this run.
func (c *collector) vmItem(ctx context.Context, r resource, node map[string]json.RawMessage, gc gpuContext) (*ingest.Item, int64, string, error) {
	vmid := int64(r.VMID)
	cfg, err := c.pve.vmConfig(ctx, r.Node, vmid)
	if err != nil {
		return nil, 0, "", fmt.Errorf("vm %d (%s) on %s: %w", vmid, r.Name, r.Node, err)
	}
	created := vmCreatedAt(cfg)
	name := r.Name
	if n, ok := cfg.str("name"); ok && n != "" {
		name = n
	}
	if name == "" {
		name = fmt.Sprintf("vm-%d", vmid)
	}

	macs := vmMACs(cfg)
	identity := map[string]json.RawMessage{}
	if s, ok := cfg.str("smbios1"); ok {
		if _, props := propertyString(s); uuidPattern.MatchString(strings.ToLower(props["uuid"])) {
			identity["smbios_uuid"] = raw(strings.ToLower(props["uuid"]))
		}
	}
	if len(macs) > 0 {
		identity["primary_mac"] = raw(macs[0])
	}
	if isFQDN(name) {
		identity["fqdn"] = raw(strings.ToLower(name))
	}
	if len(identity) == 0 {
		// Last resort only: names repeat across clusters.
		identity["name"] = raw(name)
	}

	obs := map[string]json.RawMessage{
		"cluster":         raw(c.cfg.Name),
		"vmid":            raw(vmid),
		"mac_addresses":   raw(sortedUnique(macs)),
		"hypervisor_tags": raw(vmTags(cfg)),
		"onboot":          raw(cfg.bool("onboot")),
		"ha_state":        raw(haState(r.HAState)),
	}
	var keep []string
	if ps := powerState(r.Status); ps != "" {
		obs["power_state"] = raw(ps)
	} else {
		keep = append(keep, "power_state")
	}
	if v := vmVCPUs(cfg); v > 0 {
		obs["vcpus"] = raw(v)
	}
	if m, ok := cfg.int("memory"); ok && m > 0 {
		obs["memory_mb"] = raw(m)
	} else if r.MaxMem > 0 {
		obs["memory_mb"] = raw(int64(r.MaxMem) / (1 << 20))
	}
	if s, ok := cfg.str("ostype"); ok && s != "" {
		obs["os_type"] = raw(s)
	}
	var gpuWarn string
	if pts, ok, warn := vmPassthroughs(cfg, r.Node, gc); !ok {
		keep = append(keep, "gpu_passthrough")
		if warn != "" {
			gpuWarn = fmt.Sprintf("vm %d (%s): %s", vmid, name, warn)
		}
	} else if len(pts) > 0 {
		obs["gpu_passthrough"] = raw(pts)
	}

	item := &ingest.Item{
		Type: "vm", Name: name, Identity: identity, Observed: obs,
		Relationships: []ingest.Edge{{Type: "runs_on", To: ingest.Ref{Type: typeServer, Identity: node}}},
	}

	// Guest agent: only meaningful for a running VM. A stopped VM keeps
	// its last guest_agent and ip_addresses values.
	if r.Status != "running" {
		item.Keep = append(keep, agentKeys...)
		return item, created, gpuWarn, nil
	}
	item.Keep = keep
	if !cfg.bool("agent") {
		obs["guest_agent"] = raw(false)
		return item, created, gpuWarn, nil
	}
	ifaces, err := c.pve.agentInterfaces(ctx, r.Node, vmid)
	if err != nil {
		var pe *pveError
		if errors.As(err, &pe) && (pe.Status == http.StatusForbidden || pe.Status == http.StatusUnauthorized) {
			// Missing privilege, not a missing agent: say nothing about it.
			item.Keep = append(item.Keep, agentKeys...)
			return item, created, joinWarn(fmt.Sprintf("vm %d (%s): guest agent not readable with this token: %v", vmid, name, err), gpuWarn), nil
		}
		if ctx.Err() != nil {
			return nil, 0, "", ctx.Err()
		}
		obs["guest_agent"] = raw(false)
		return item, created, gpuWarn, nil
	}
	obs["guest_agent"] = raw(true)
	obs["ip_addresses"] = raw(agentIPs(ifaces))
	return item, created, gpuWarn, nil
}

// vmMACs returns the NIC MAC addresses in netN order, lower-cased.
func vmMACs(cfg vmConfig) []string {
	type nic struct {
		idx int
		mac string
	}
	var nics []nic
	for k := range cfg {
		if !nicPattern.MatchString(k) {
			continue
		}
		s, _ := cfg.str(k)
		var idx int
		fmt.Sscanf(k, "net%d", &idx)
		for i, part := range strings.Split(s, ",") {
			key, v, _ := strings.Cut(part, "=")
			// "virtio=BC:24:…" (model=MAC, first) or "macaddr=…".
			if i == 0 || key == "macaddr" {
				if hw, err := net.ParseMAC(v); err == nil && len(hw) == 6 {
					nics = append(nics, nic{idx, hw.String()})
					break
				}
			}
		}
	}
	sort.Slice(nics, func(i, j int) bool { return nics[i].idx < nics[j].idx })
	out := make([]string, 0, len(nics))
	for _, n := range nics {
		out = append(out, n.mac)
	}
	return out
}

func vmVCPUs(cfg vmConfig) int64 {
	if v, ok := cfg.int("vcpus"); ok && v > 0 {
		return v
	}
	cores, ok := cfg.int("cores")
	if !ok || cores < 1 {
		cores = 1
	}
	sockets, ok := cfg.int("sockets")
	if !ok || sockets < 1 {
		sockets = 1
	}
	return cores * sockets
}

// vmTags splits the Proxmox tags string ("web;prod", also , or space).
func vmTags(cfg vmConfig) []string {
	s, _ := cfg.str("tags")
	return sortedUnique(strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }))
}

func haState(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func powerState(s string) string {
	switch s {
	case "running", "stopped", "paused":
		return s
	}
	return ""
}

// agentIPs returns the guest's addresses, without loopback and link-local
// ones and those of container and virtual bridges (docker0, br-…), as
// ngcdb-agent leaves them out (internal/netif), sorted.
func agentIPs(ifaces []agentInterface) []string {
	var ips []string
	for _, ifc := range ifaces {
		if netif.Virtual(ifc.Name) {
			continue
		}
		for _, a := range ifc.IPAddresses {
			ip, err := netip.ParseAddr(a.Address)
			if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			ips = append(ips, ip.Unmap().String())
		}
	}
	return sortedUnique(ips)
}

// pveManagerVersion trims "pve-manager/8.2.4/faa83925c9641325" to
// "pve-manager/8.2.4".
func pveManagerVersion(s string) string {
	parts := strings.SplitN(s, "/", 3)
	if len(parts) < 2 {
		return s
	}
	return parts[0] + "/" + parts[1]
}

func sortedUnique(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only called with plain values
	}
	return b
}

// addNodeGPUs sets a node's gpus from its PCI list and records the list in
// gc for its VMs' passthrough. An offline node, or one whose list can't be
// read, keeps its last gpus.
func (c *collector) addNodeGPUs(ctx context.Context, n resource, item *ingest.Item, gc gpuContext) string {
	keep := func() { item.Keep = append(slices.Clone(item.Keep), "gpus") }
	if n.Status != "online" {
		keep()
		return ""
	}
	devs, err := c.pve.nodePCI(ctx, n.Node)
	if err != nil {
		keep()
		return fmt.Sprintf("node %s: PCI devices not readable, gpus kept: %v", n.Node, err)
	}
	gc.pci[n.Node] = newPCIIndex(devs)
	if gpus := nodeGPUs(devs); len(gpus) > 0 {
		item.Observed["gpus"] = raw(gpus)
	}
	return ""
}

// joinWarn joins two warnings, either of which may be empty.
func joinWarn(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

// sharedIdentities finds VMs that send the same identity value: a VM
// restored or cloned beside its original keeps its SMBIOS UUID and MACs
// unless told otherwise. ngcdb takes them for one CI and writes only the
// first item of a request that matches it, failing the others. So within
// each set of VMs linked by a shared value, the one ngcdb should describe
// goes first: the running one, else the newest (by creation time), else
// the lowest VMID. The others move to the end of the list, and a warning
// names them all.
func sharedIdentities(vms []vmRead) ([]vmRead, []string) {
	// Union-find over VMs, joined by any identity value they share.
	parent := make([]int, len(vms))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	type shared struct {
		key, value string
	}
	first := map[shared]int{}
	var values []shared // in first-seen order, for the warning
	for i, v := range vms {
		for _, key := range []string{"smbios_uuid", "primary_mac", "fqdn"} {
			val, ok := v.item.Identity[key]
			if !ok {
				continue
			}
			k := shared{key, string(val)}
			if j, seen := first[k]; seen {
				if !slices.Contains(values, k) {
					values = append(values, k)
				}
				parent[find(i)] = find(j)
			} else {
				first[k] = i
			}
		}
	}
	if len(values) == 0 {
		return vms, nil
	}

	groups := map[int][]int{}
	var roots []int
	for i := range vms {
		r := find(i)
		if groups[r] == nil {
			roots = append(roots, r)
		}
		groups[r] = append(groups[r], i)
	}
	better := func(a, b vmRead) bool {
		if a.running != b.running {
			return a.running
		}
		if a.created != b.created {
			return a.created > b.created
		}
		return a.vmid < b.vmid
	}
	loser := make([]bool, len(vms))
	var warns []string
	for _, r := range roots {
		g := groups[r]
		if len(g) < 2 {
			continue
		}
		best := g[0]
		for _, i := range g[1:] {
			if better(vms[i], vms[best]) {
				best = i
			}
		}
		var others, keys []string
		for _, i := range g {
			if i != best {
				loser[i] = true
				others = append(others, fmt.Sprintf("%d", vms[i].vmid))
			}
		}
		for _, k := range values {
			if find(first[k]) == r {
				keys = append(keys, k.key+" "+k.value)
			}
		}
		why := "the lowest VMID"
		switch w := vms[best]; {
		case w.running:
			why = "running"
		case slices.ContainsFunc(g, func(i int) bool { return i != best && vms[i].created != w.created }):
			why = "the newest"
		}
		warns = append(warns, fmt.Sprintf("vm %d (%s) shares %s with vm %s, so ngcdb can't tell them apart: "+
			"it records vm %d (%s) and refuses the others; give the copies a new SMBIOS UUID and MAC address "+
			"(restore with Unique), or remove the ones no longer needed",
			vms[best].vmid, vms[best].item.Name, strings.Join(keys, ", "), strings.Join(others, ", vm "), vms[best].vmid, why))
	}
	out := make([]vmRead, 0, len(vms))
	for i, v := range vms {
		if !loser[i] {
			out = append(out, v)
		}
	}
	for i, v := range vms {
		if loser[i] {
			out = append(out, v)
		}
	}
	return out, warns
}
