// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ngcdb is the source of truth for VLANs, prefixes and ranges,
// as for policies: the network team edits them in the web UI. YAML is for
// moving them: export prints the server's as YAML (a backup, or a copy for
// another server), apply creates or updates them from files (an import, or
// a starter set such as examples/ipam), diff compares files with the
// server. apply -prune deletes every VLAN, prefix and range not in the files,
// including ones made in the UI, so it is for a server whose IPAM is kept
// only in files. Address records are not in the files: they are day-to-day
// allocations, made through the API or the UI.
//
// A VLAN is identified by (site, vid), a prefix by its CIDR, a range by its
// first and last address. A prefix names its VLAN by vid, on the prefix's
// own site unless vlan_site says otherwise:
//
//	kind: ipam
//	vlans:
//	  - {vid: 100, name: servers, site: dc1}
//	prefixes:
//	  - prefix: 192.0.2.0/24
//	    site: dc1
//	    vlan: 100
//	    name: servers
//	    gateway: 192.0.2.1
//	    owner: team-infra
//	ranges:
//	  - {start: 192.0.2.100, end: 192.0.2.199, status: dhcp, name: office pool}
//
// The server has no upsert for these records, so ngcdbctl matches the files
// to the server's lists and creates or patches each one (source "ngcdbctl").

const docIPAM = "ipam"

// ipamDefs is what a set of IPAM files defines.
type ipamDefs struct {
	VLANs    []vlanDef   `yaml:"vlans,omitempty"`
	Prefixes []prefixDef `yaml:"prefixes,omitempty"`
	Ranges   []rangeDef  `yaml:"ranges,omitempty"`
}

// rangeDef is a range: a DHCP pool or a reserved block (the default).
type rangeDef struct {
	Start       string `yaml:"start"`
	End         string `yaml:"end"`
	Status      string `yaml:"status,omitempty"`
	Name        string `yaml:"name,omitempty"`
	Description string `yaml:"description,omitempty"`
}

func (r rangeDef) key() string { return r.Start + "-" + r.End }

// normalize puts r in the form export writes: canonical addresses, no
// "reserved" status.
func (r *rangeDef) normalize() {
	for _, a := range []*string{&r.Start, &r.End} {
		if ip, err := netip.ParseAddr(*a); err == nil {
			*a = ip.Unmap().String()
		}
	}
	if r.Status == "reserved" {
		r.Status = ""
	}
}

func sameRange(a, b rangeDef) bool {
	a.normalize()
	b.normalize()
	return a == b
}

type vlanDef struct {
	VID         int    `yaml:"vid"`
	Name        string `yaml:"name"`
	Site        string `yaml:"site,omitempty"`
	Description string `yaml:"description,omitempty"`
}

func (v vlanDef) key() string { return vlanKey(v.Site, v.VID) }

func vlanKey(site string, vid int) string {
	if site == "" {
		return fmt.Sprint(vid)
	}
	return fmt.Sprintf("%s/%d", site, vid)
}

type prefixDef struct {
	Prefix string `yaml:"prefix"`
	// Status is left out when it is active (the default).
	Status string `yaml:"status,omitempty"`
	Site   string `yaml:"site,omitempty"`
	// VLAN is the vid of the prefix's VLAN (0 for none), on VLANSite if set
	// and on the prefix's site otherwise.
	VLAN        int     `yaml:"vlan,omitempty"`
	VLANSite    *string `yaml:"vlan_site,omitempty"`
	Description string  `yaml:"description,omitempty"`
	Name        string  `yaml:"name,omitempty"`
	Gateway     string  `yaml:"gateway,omitempty"`
	Owner       string  `yaml:"owner,omitempty"`
	// Scan flags the prefix for the network sweep.
	Scan bool `yaml:"scan,omitempty"`
}

// vlanKey is the key of the prefix's VLAN, or "" for none.
func (p prefixDef) vlanKey() string {
	if p.VLAN == 0 {
		return ""
	}
	site := p.Site
	if p.VLANSite != nil {
		site = *p.VLANSite
	}
	return vlanKey(site, p.VLAN)
}

// normalize puts p in the form export writes: canonical prefix, no
// "active" status, no vlan_site that repeats the site.
func (p *prefixDef) normalize() {
	if np, err := netip.ParsePrefix(p.Prefix); err == nil {
		p.Prefix = np.String()
	}
	if p.Status == "active" {
		p.Status = ""
	}
	if p.VLANSite != nil && (*p.VLANSite == p.Site || p.VLAN == 0) {
		p.VLANSite = nil
	}
	if ip, err := netip.ParseAddr(p.Gateway); err == nil {
		p.Gateway = ip.Unmap().String()
	}
}

func samePrefix(a, b prefixDef) bool {
	a.normalize()
	b.normalize()
	return a.Prefix == b.Prefix && a.Status == b.Status && a.Site == b.Site &&
		a.vlanKey() == b.vlanKey() && a.Description == b.Description && a.Scan == b.Scan &&
		a.Name == b.Name && a.Gateway == b.Gateway && a.Owner == b.Owner
}

// loadIPAM reads every *.yaml / *.yml file under paths. Documents of other
// kinds are an error, so a directory of IPAM files stays one.
func loadIPAM(paths ...string) (ipamDefs, error) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return ipamDefs{}, err
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			ext := strings.ToLower(filepath.Ext(path))
			if !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return ipamDefs{}, err
		}
	}
	slices.Sort(files)
	var out ipamDefs
	vlanAt, prefixAt, rangeAt := map[string]string{}, map[string]string{}, map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return ipamDefs{}, err
		}
		defs, err := parseIPAM(f, data)
		if err != nil {
			return ipamDefs{}, err
		}
		for _, v := range defs.VLANs {
			if prev, dup := vlanAt[v.key()]; dup {
				return ipamDefs{}, fmt.Errorf("%s: vlan %s is also defined in %s", f, v.key(), prev)
			}
			vlanAt[v.key()] = f
		}
		for _, p := range defs.Prefixes {
			if prev, dup := prefixAt[p.Prefix]; dup {
				return ipamDefs{}, fmt.Errorf("%s: prefix %s is also defined in %s", f, p.Prefix, prev)
			}
			prefixAt[p.Prefix] = f
		}
		for _, r := range defs.Ranges {
			if prev, dup := rangeAt[r.key()]; dup {
				return ipamDefs{}, fmt.Errorf("%s: range %s is also defined in %s", f, r.key(), prev)
			}
			rangeAt[r.key()] = f
		}
		out.VLANs = append(out.VLANs, defs.VLANs...)
		out.Prefixes = append(out.Prefixes, defs.Prefixes...)
		out.Ranges = append(out.Ranges, defs.Ranges...)
	}
	return out, nil
}

// parseIPAM reads the "kind: ipam" documents in data and checks what the
// server would refuse anyway, so a typo fails before anything is applied.
// A prefix must be canonical (host bits zero), since it is the key.
func parseIPAM(name string, data []byte) (ipamDefs, error) {
	var out ipamDefs
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for i := 1; ; i++ {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		where := fmt.Sprintf("%s: document %d", name, i)
		if err != nil {
			return out, fmt.Errorf("%s: %w", where, err)
		}
		if len(node.Content) == 0 || node.Content[0].Kind == yaml.ScalarNode && node.Content[0].Tag == "!!null" {
			continue // an empty document
		}
		var head struct {
			Kind string `yaml:"kind"`
		}
		if err := node.Decode(&head); err != nil {
			return out, fmt.Errorf("%s: %w", where, err)
		}
		if head.Kind != docIPAM {
			return out, fmt.Errorf("%s: kind must be %q, got %q", where, docIPAM, head.Kind)
		}
		// Decode again strictly, so a misspelt field is an error.
		raw, err := yaml.Marshal(&node)
		if err != nil {
			return out, fmt.Errorf("%s: %w", where, err)
		}
		var doc struct {
			Kind     string `yaml:"kind"`
			ipamDefs `yaml:",inline"`
		}
		strict := yaml.NewDecoder(bytes.NewReader(raw))
		strict.KnownFields(true)
		if err := strict.Decode(&doc); err != nil {
			return out, fmt.Errorf("%s: %w", where, err)
		}
		for _, v := range doc.VLANs {
			if v.VID < 1 || v.VID > 4094 {
				return out, fmt.Errorf("%s: vlan %s: vid must be between 1 and 4094", where, v.key())
			}
			if v.Name == "" {
				return out, fmt.Errorf("%s: vlan %s: name is required", where, v.key())
			}
		}
		for j, p := range doc.Prefixes {
			np, err := netip.ParsePrefix(p.Prefix)
			if err != nil {
				return out, fmt.Errorf("%s: prefix %q is not an IP prefix", where, p.Prefix)
			}
			if np != np.Masked() {
				return out, fmt.Errorf("%s: prefix %q has host bits set; did you mean %s?", where, p.Prefix, np.Masked())
			}
			if p.VLAN < 0 || p.VLAN > 4094 {
				return out, fmt.Errorf("%s: prefix %s: vlan must be a vid between 1 and 4094", where, p.Prefix)
			}
			if p.VLANSite != nil && p.VLAN == 0 {
				return out, fmt.Errorf("%s: prefix %s: vlan_site without vlan", where, p.Prefix)
			}
			if p.Gateway != "" {
				if _, err := netip.ParseAddr(p.Gateway); err != nil {
					return out, fmt.Errorf("%s: prefix %s: gateway %q is not an IP address", where, p.Prefix, p.Gateway)
				}
			}
			doc.Prefixes[j].normalize()
		}
		for j, r := range doc.Ranges {
			for _, a := range []string{r.Start, r.End} {
				if _, err := netip.ParseAddr(a); err != nil {
					return out, fmt.Errorf("%s: range %s: %q is not an IP address", where, r.key(), a)
				}
			}
			if r.Status != "" && r.Status != "dhcp" && r.Status != "reserved" {
				return out, fmt.Errorf("%s: range %s: status must be dhcp or reserved", where, r.key())
			}
			doc.Ranges[j].normalize()
		}
		out.VLANs = append(out.VLANs, doc.VLANs...)
		out.Prefixes = append(out.Prefixes, doc.Prefixes...)
		out.Ranges = append(out.Ranges, doc.Ranges...)
	}
}

// marshalIPAM renders defs as one "kind: ipam" document.
func marshalIPAM(defs ipamDefs) ([]byte, error) {
	for i := range defs.Prefixes {
		defs.Prefixes[i].normalize()
	}
	for i := range defs.Ranges {
		defs.Ranges[i].normalize()
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err := enc.Encode(struct {
		Kind     string `yaml:"kind"`
		ipamDefs `yaml:",inline"`
	}{docIPAM, defs})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

func vlanYAML(v vlanDef) string {
	b, err := marshalIPAM(ipamDefs{VLANs: []vlanDef{v}})
	if err != nil {
		return fmt.Sprintf("<%v>\n", err)
	}
	return string(b)
}

func prefixYAML(p prefixDef) string {
	b, err := marshalIPAM(ipamDefs{Prefixes: []prefixDef{p}})
	if err != nil {
		return fmt.Sprintf("<%v>\n", err)
	}
	return string(b)
}

func rangeYAML(r rangeDef) string {
	b, err := marshalIPAM(ipamDefs{Ranges: []rangeDef{r}})
	if err != nil {
		return fmt.Sprintf("<%v>\n", err)
	}
	return string(b)
}

// apiVLAN and apiPrefix are the fields of GET /api/vlans and
// GET /api/prefixes that the files hold (ngcdbctl doesn't import the store).
type apiVLAN struct {
	ID          string `json:"id"`
	VID         int    `json:"vid"`
	Name        string `json:"name"`
	Site        string `json:"site"`
	Description string `json:"description"`
}

type apiPrefix struct {
	ID          string  `json:"id"`
	Prefix      string  `json:"prefix"`
	Status      string  `json:"status"`
	VLANID      *string `json:"vlan_id"`
	Site        string  `json:"site"`
	Description string  `json:"description"`
	Name        string  `json:"name"`
	Gateway     *string `json:"gateway"`
	Owner       string  `json:"owner"`
	Scan        bool    `json:"scan"`
	ManagedBy   string  `json:"managed_by"`
}

type apiRange struct {
	ID          string `json:"id"`
	Start       string `json:"start_address"`
	End         string `json:"end_address"`
	Status      string `json:"status"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func rangeDefOf(r apiRange) rangeDef {
	d := rangeDef{Start: r.Start, End: r.End, Status: r.Status, Name: r.Name, Description: r.Description}
	d.normalize()
	return d
}

// ipamServer is the server's VLANs, prefixes and ranges, with lookups.
// Prefixes another system masters (Azure subnets, managed_by) are left
// out of prefixes: the files never export, diff or prune them.
type ipamServer struct {
	vlans    []apiVLAN
	prefixes []apiPrefix
	managed  map[string]string // CIDR → the source that masters it
	ranges   []apiRange
	vlanByID map[string]apiVLAN
}

func loadIPAMServer(c *client) (*ipamServer, error) {
	s := &ipamServer{vlanByID: map[string]apiVLAN{}, managed: map[string]string{}}
	if err := c.do(http.MethodGet, "/api/v1/vlans", nil, &s.vlans); err != nil {
		return nil, err
	}
	if err := c.do(http.MethodGet, "/api/v1/prefixes", nil, &s.prefixes); err != nil {
		return nil, err
	}
	if err := c.do(http.MethodGet, "/api/v1/ip-ranges", nil, &s.ranges); err != nil {
		return nil, err
	}
	for _, v := range s.vlans {
		s.vlanByID[v.ID] = v
	}
	s.prefixes = slices.DeleteFunc(s.prefixes, func(p apiPrefix) bool {
		if p.ManagedBy != "" {
			s.managed[canonical(p.Prefix)] = p.ManagedBy
		}
		return p.ManagedBy != ""
	})
	return s, nil
}

func (s *ipamServer) vlan(key string) (apiVLAN, bool) {
	i := slices.IndexFunc(s.vlans, func(v apiVLAN) bool { return vlanKey(v.Site, v.VID) == key })
	if i < 0 {
		return apiVLAN{}, false
	}
	return s.vlans[i], true
}

func (s *ipamServer) prefix(cidr string) (apiPrefix, bool) {
	i := slices.IndexFunc(s.prefixes, func(p apiPrefix) bool { return canonical(p.Prefix) == cidr })
	if i < 0 {
		return apiPrefix{}, false
	}
	return s.prefixes[i], true
}

func (s *ipamServer) ipRange(key string) (apiRange, bool) {
	i := slices.IndexFunc(s.ranges, func(r apiRange) bool { return rangeDefOf(r).key() == key })
	if i < 0 {
		return apiRange{}, false
	}
	return s.ranges[i], true
}

func canonical(cidr string) string {
	if np, err := netip.ParsePrefix(cidr); err == nil {
		return np.String()
	}
	return cidr
}

func vlanDefOf(v apiVLAN) vlanDef {
	return vlanDef{VID: v.VID, Name: v.Name, Site: v.Site, Description: v.Description}
}

// prefixDefOf is a server prefix as the files write it.
func (s *ipamServer) prefixDefOf(p apiPrefix) prefixDef {
	d := prefixDef{Prefix: canonical(p.Prefix), Status: p.Status, Site: p.Site, Description: p.Description, Scan: p.Scan, Name: p.Name, Owner: p.Owner}
	if p.Gateway != nil {
		d.Gateway = *p.Gateway
	}
	if p.VLANID != nil {
		if v, ok := s.vlanByID[*p.VLANID]; ok {
			d.VLAN = v.VID
			site := v.Site
			d.VLANSite = &site
		}
	}
	d.normalize()
	return d
}

// runIPAM dispatches "ngcdbctl ipam <command> ...".
func runIPAM(c *client, args []string, out io.Writer) (int, error) {
	cmd, args := args[0], args[1:]
	switch cmd {
	case "apply":
		fs := flag.NewFlagSet("ipam apply", flag.ContinueOnError)
		prune := fs.Bool("prune", false, "also delete every VLAN, prefix and range on the server that is not in the files, including ones made in the UI")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("ipam apply needs at least one PATH")
		}
		return applyIPAM(c, fs.Args(), *prune, out)
	case "diff":
		fs := flag.NewFlagSet("ipam diff", flag.ContinueOnError)
		exitCode := fs.Bool("exit-code", false, "exit 1 if there are differences")
		if err := fs.Parse(args); err != nil {
			return 2, err
		}
		if fs.NArg() == 0 {
			return 2, errors.New("ipam diff needs at least one PATH")
		}
		changed, err := diffIPAM(c, fs.Args(), out)
		if err != nil {
			return 1, err
		}
		if changed && *exitCode {
			return 1, nil
		}
		return 0, nil
	case "export":
		if len(args) > 0 {
			return 2, errors.New("ipam export takes no arguments")
		}
		return exportIPAM(c, out)
	default:
		return 2, fmt.Errorf("unknown ipam command %q (want apply, diff or export)", cmd)
	}
}

// applyIPAM creates or patches every VLAN, then every prefix (which refer
// to VLANs), then every range. With prune, ranges not in the files are
// deleted before any is created (a range moved in the files would overlap
// its old self), and prefixes and then VLANs not in the files after,
// unless something failed. Address records are never touched.
func applyIPAM(c *client, paths []string, prune bool, out io.Writer) (int, error) {
	defs, err := loadIPAM(paths...)
	if err != nil {
		return 1, err
	}
	if prune && len(defs.VLANs) == 0 && len(defs.Prefixes) == 0 && len(defs.Ranges) == 0 {
		return 1, errors.New("refusing to prune: the files hold no VLANs, prefixes or ranges")
	}
	srv, err := loadIPAMServer(c)
	if err != nil {
		return 1, err
	}
	failed := 0
	report := func(what, key, result string, err error) {
		if err != nil {
			fmt.Fprintf(out, "%s %s: error: %v\n", what, key, err)
			failed++
			return
		}
		fmt.Fprintf(out, "%s %s: %s\n", what, key, result)
	}

	for _, v := range defs.VLANs {
		body := map[string]any{"vid": v.VID, "name": v.Name, "site": v.Site, "description": v.Description, "source": "ngcdbctl"}
		cur, ok := srv.vlan(v.key())
		var got apiVLAN
		switch {
		case !ok:
			err = c.do(http.MethodPost, "/api/v1/vlans", body, &got)
			report("vlan", v.key(), "created", err)
		case vlanDefOf(cur) == v:
			report("vlan", v.key(), "unchanged", nil)
			continue
		default:
			err = c.do(http.MethodPatch, "/api/v1/vlans/"+cur.ID, body, &got)
			report("vlan", v.key(), "updated", err)
		}
		if err == nil {
			srv.vlans = slices.DeleteFunc(srv.vlans, func(x apiVLAN) bool { return x.ID == got.ID })
			srv.vlans = append(srv.vlans, got)
			srv.vlanByID[got.ID] = got
		}
	}

	for _, p := range defs.Prefixes {
		vlanID := ""
		if k := p.vlanKey(); k != "" {
			v, ok := srv.vlan(k)
			if !ok {
				report("prefix", p.Prefix, "", fmt.Errorf("vlan %s is neither on the server nor applied from the files", k))
				continue
			}
			vlanID = v.ID
		}
		status := p.Status
		if status == "" {
			status = "active"
		}
		body := map[string]any{"prefix": p.Prefix, "status": status, "site": p.Site, "vlan_id": vlanID, "description": p.Description, "scan": p.Scan,
			"name": p.Name, "gateway": p.Gateway, "owner": p.Owner, "source": "ngcdbctl"}
		cur, ok := srv.prefix(p.Prefix)
		switch {
		case srv.managed[p.Prefix] != "":
			report("prefix", p.Prefix, "", fmt.Errorf("managed by %s on the server; leave it out of the files", srv.managed[p.Prefix]))
		case !ok:
			report("prefix", p.Prefix, "created", c.do(http.MethodPost, "/api/v1/prefixes", body, nil))
		case samePrefix(srv.prefixDefOf(cur), p):
			report("prefix", p.Prefix, "unchanged", nil)
		default:
			report("prefix", p.Prefix, "updated", c.do(http.MethodPatch, "/api/v1/prefixes/"+cur.ID, body, nil))
		}
	}

	if prune && failed == 0 {
		for _, sr := range srv.ranges {
			key := rangeDefOf(sr).key()
			if slices.ContainsFunc(defs.Ranges, func(r rangeDef) bool { return r.key() == key }) {
				continue
			}
			report("range", key, "deleted", c.do(http.MethodDelete, "/api/v1/ip-ranges/"+sr.ID+"?source=ngcdbctl", nil, nil))
		}
	}
	for _, r := range defs.Ranges {
		status := r.Status
		if status == "" {
			status = "reserved"
		}
		body := map[string]any{"start_address": r.Start, "end_address": r.End, "status": status, "name": r.Name, "description": r.Description, "source": "ngcdbctl"}
		cur, ok := srv.ipRange(r.key())
		switch {
		case !ok:
			report("range", r.key(), "created", c.do(http.MethodPost, "/api/v1/ip-ranges", body, nil))
		case sameRange(rangeDefOf(cur), r):
			report("range", r.key(), "unchanged", nil)
		default:
			report("range", r.key(), "updated", c.do(http.MethodPatch, "/api/v1/ip-ranges/"+cur.ID, body, nil))
		}
	}

	if prune {
		if failed > 0 {
			return 1, fmt.Errorf("%d VLAN(s), prefix(es) or range(s) failed; nothing more pruned", failed)
		}
		if srv, err = loadIPAMServer(c); err != nil {
			return 1, err
		}
		// Prefixes first: a VLAN still used by a prefix can't be deleted.
		for _, sp := range srv.prefixes {
			key := canonical(sp.Prefix)
			if slices.ContainsFunc(defs.Prefixes, func(p prefixDef) bool { return p.Prefix == key }) {
				continue
			}
			report("prefix", key, "deleted", c.do(http.MethodDelete, "/api/v1/prefixes/"+sp.ID+"?source=ngcdbctl", nil, nil))
		}
		for _, sv := range srv.vlans {
			key := vlanKey(sv.Site, sv.VID)
			if slices.ContainsFunc(defs.VLANs, func(v vlanDef) bool { return v.key() == key }) {
				continue
			}
			report("vlan", key, "deleted", c.do(http.MethodDelete, "/api/v1/vlans/"+sv.ID+"?source=ngcdbctl", nil, nil))
		}
	}
	if failed > 0 {
		return 1, fmt.Errorf("%d VLAN(s), prefix(es) or range(s) failed", failed)
	}
	return 0, nil
}

// diffIPAM prints, for every VLAN, prefix and range in the files and on the
// server, whether it is unchanged, changed (a line diff server → file), new
// or only on the server, and reports whether anything differs.
func diffIPAM(c *client, paths []string, out io.Writer) (bool, error) {
	defs, err := loadIPAM(paths...)
	if err != nil {
		return false, err
	}
	srv, err := loadIPAMServer(c)
	if err != nil {
		return false, err
	}
	changed := false
	inFiles := map[string]bool{}
	for _, v := range defs.VLANs {
		inFiles[v.key()] = true
		cur, ok := srv.vlan(v.key())
		switch {
		case !ok:
			changed = true
			fmt.Fprintf(out, "vlan %s: new\n", v.key())
			printDiff(out, "", vlanYAML(v))
		case vlanDefOf(cur) != v:
			changed = true
			fmt.Fprintf(out, "vlan %s: changed\n", v.key())
			printDiff(out, vlanYAML(vlanDefOf(cur)), vlanYAML(v))
		default:
			fmt.Fprintf(out, "vlan %s: unchanged\n", v.key())
		}
	}
	for _, sv := range srv.vlans {
		if key := vlanKey(sv.Site, sv.VID); !inFiles[key] {
			changed = true
			fmt.Fprintf(out, "vlan %s: only on server (export to copy it into the files; apply -prune would delete it)\n", key)
			printDiff(out, vlanYAML(vlanDefOf(sv)), "")
		}
	}
	for _, p := range defs.Prefixes {
		inFiles["prefix "+p.Prefix] = true
		cur, ok := srv.prefix(p.Prefix)
		switch {
		case srv.managed[p.Prefix] != "":
			changed = true
			fmt.Fprintf(out, "prefix %s: managed by %s on the server; apply refuses it, leave it out of the files\n", p.Prefix, srv.managed[p.Prefix])
		case !ok:
			changed = true
			fmt.Fprintf(out, "prefix %s: new\n", p.Prefix)
			printDiff(out, "", prefixYAML(p))
		case !samePrefix(srv.prefixDefOf(cur), p):
			changed = true
			fmt.Fprintf(out, "prefix %s: changed\n", p.Prefix)
			printDiff(out, prefixYAML(srv.prefixDefOf(cur)), prefixYAML(p))
		default:
			fmt.Fprintf(out, "prefix %s: unchanged\n", p.Prefix)
		}
	}
	for _, sp := range srv.prefixes {
		if key := canonical(sp.Prefix); !inFiles["prefix "+key] {
			changed = true
			fmt.Fprintf(out, "prefix %s: only on server (export to copy it into the files; apply -prune would delete it)\n", key)
			printDiff(out, prefixYAML(srv.prefixDefOf(sp)), "")
		}
	}
	for _, r := range defs.Ranges {
		inFiles["range "+r.key()] = true
		cur, ok := srv.ipRange(r.key())
		switch {
		case !ok:
			changed = true
			fmt.Fprintf(out, "range %s: new\n", r.key())
			printDiff(out, "", rangeYAML(r))
		case !sameRange(rangeDefOf(cur), r):
			changed = true
			fmt.Fprintf(out, "range %s: changed\n", r.key())
			printDiff(out, rangeYAML(rangeDefOf(cur)), rangeYAML(r))
		default:
			fmt.Fprintf(out, "range %s: unchanged\n", r.key())
		}
	}
	for _, sr := range srv.ranges {
		if key := rangeDefOf(sr).key(); !inFiles["range "+key] {
			changed = true
			fmt.Fprintf(out, "range %s: only on server (export to copy it into the files; apply -prune would delete it)\n", key)
			printDiff(out, rangeYAML(rangeDefOf(sr)), "")
		}
	}
	return changed, nil
}

// exportIPAM writes the server's VLANs, prefixes and ranges as one YAML document,
// ready to commit.
func exportIPAM(c *client, out io.Writer) (int, error) {
	srv, err := loadIPAMServer(c)
	if err != nil {
		return 1, err
	}
	var defs ipamDefs
	for _, v := range srv.vlans {
		defs.VLANs = append(defs.VLANs, vlanDefOf(v))
	}
	for _, p := range srv.prefixes {
		defs.Prefixes = append(defs.Prefixes, srv.prefixDefOf(p))
	}
	for _, r := range srv.ranges {
		defs.Ranges = append(defs.Ranges, rangeDefOf(r))
	}
	b, err := marshalIPAM(defs)
	if err != nil {
		return 1, err
	}
	if _, err := io.WriteString(out, "# Exported from ngcdb by ngcdbctl ipam export.\n"); err != nil {
		return 1, err
	}
	_, err = out.Write(b)
	return 0, err
}
