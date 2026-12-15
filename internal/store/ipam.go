// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// IPAM: VLANs, prefixes and IP address records are typed tables
// managed through the API. The addresses CIs use stay in their attributes
// (any property with format ipv4/ipv6, schema.Compiled.IPKeys); Resolve and
// PrefixUsage read both.

// Prefix and address statuses.
var (
	prefixStatuses  = []string{"active", "reserved", "deprecated"}
	addressStatuses = []string{"active", "reserved", "dhcp", "deprecated"}
)

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// VLAN is a VLAN on a site ("" for none); (site, vid) is unique.
type VLAN struct {
	ID          string    `json:"id"`
	VID         int       `json:"vid"`
	Name        string    `json:"name"`
	Site        string    `json:"site"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// VLANInput creates a VLAN (vid and name required) or patches one (nil
// fields are left alone).
type VLANInput struct {
	VID         *int    `json:"vid"`
	Name        *string `json:"name"`
	Site        *string `json:"site"`
	Description *string `json:"description"`
}

// Prefix is an IP prefix (IPv4 or IPv6) in canonical form, for example
// "192.0.2.0/24". Prefixes nest: a prefix's parent is the most specific
// prefix that contains it.
type Prefix struct {
	ID     string  `json:"id"`
	Prefix string  `json:"prefix"`
	Status string  `json:"status"`
	VLANID *string `json:"vlan_id"`
	// Site is where the prefix is (its location).
	Site        string `json:"site"`
	Description string `json:"description"`
	// Name, Owner and Gateway are the subnet's fields as iTop keeps them.
	// The gateway is an address of the prefix, never handed out.
	Name    string  `json:"name"`
	Owner   string  `json:"owner"`
	Gateway *string `json:"gateway"`
	// Scan flags the prefix for the network sweep.
	Scan bool `json:"scan"`
	// ScannerCI is the host whose ngcdb-agent scans it (needs Scan); none
	// means a scan token does.
	ScannerCI *string `json:"scanner_ci"`
	// ScannedAt is when a scanner last reported the prefix (not in
	// change_log).
	ScannedAt *time.Time `json:"scanned_at"`
	// ManagedBy is the source that masters the prefix (an Azure subnet:
	// "azure"), "" for prefixes people manage; ExternalID is its key there.
	// A managed prefix is read-only (PUT /api/managed-prefixes/{source}).
	ManagedBy  string    `json:"managed_by"`
	ExternalID string    `json:"external_id"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// Seen counts the distinct addresses the sweep has seen in the prefix
	// (ListPrefixes only).
	Seen *int `json:"seen,omitempty"`
	// UsedPercent is how full the prefix is, 0 to 100: the share of its
	// addresses in child prefixes, ranges or used (ListPrefixes only).
	UsedPercent *float64 `json:"used_percent,omitempty"`
}

// PrefixInput creates a prefix (prefix required) or patches one. VLANID ""
// removes the VLAN.
type PrefixInput struct {
	Prefix      *string `json:"prefix"`
	Status      *string `json:"status"`
	VLANID      *string `json:"vlan_id"`
	Site        *string `json:"site"`
	Description *string `json:"description"`
	Name        *string `json:"name"`
	Owner       *string `json:"owner"`
	// Gateway "" removes the gateway.
	Gateway *string `json:"gateway"`
	Scan    *bool   `json:"scan"`
	// ScannerCI "" removes the scanning host.
	ScannerCI *string `json:"scanner_ci"`
}

// IPAddress is an address record: a reservation, a DHCP address, a device
// that is not a CI, or an assignment to a CI with a DNS name.
type IPAddress struct {
	ID          string    `json:"id"`
	Address     string    `json:"address"`
	Status      string    `json:"status"`
	CIID        *string   `json:"ci_id"`
	DNSName     string    `json:"dns_name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// IPAddressInput creates an address record (address required) or patches
// one. CIID "" removes the CI.
type IPAddressInput struct {
	Address     *string `json:"address"`
	Status      *string `json:"status"`
	CIID        *string `json:"ci_id"`
	DNSName     *string `json:"dns_name"`
	Description *string `json:"description"`
}

// field is one named value of a record, for change_log diffs.
type field struct {
	name  string
	value any
}

func (v VLAN) fields() []field {
	return []field{{"vid", v.VID}, {"name", v.Name}, {"site", v.Site}, {"description", v.Description}}
}

func (p Prefix) fields() []field {
	f := []field{{"prefix", p.Prefix}, {"status", p.Status}, {"vlan_id", p.VLANID}, {"site", p.Site}, {"description", p.Description}, {"name", p.Name}, {"owner", p.Owner}, {"gateway", p.Gateway}, {"scan", p.Scan}, {"scanner_ci", p.ScannerCI}}
	if p.ManagedBy != "" {
		// Only on managed prefixes, so other prefixes' history is as before.
		f = append(f, field{"managed_by", p.ManagedBy}, field{"external_id", p.ExternalID})
	}
	return f
}

// readOnly refuses a change to a prefix another system masters.
func (p Prefix) readOnly(what string) error {
	if p.ManagedBy == "" {
		return nil
	}
	return conflictf("prefix %s is managed by %s; %s it there", p.Prefix, p.ManagedBy, what)
}

func (a IPAddress) fields() []field {
	return []field{{"address", a.Address}, {"status", a.Status}, {"ci_id", a.CIID}, {"dns_name", a.DNSName}, {"description", a.Description}}
}

// recordDiff diffs two field lists; nil old means a create, nil new a delete.
func recordDiff(old, new []field) []FieldDiff {
	var out []FieldDiff
	for i := range max(len(old), len(new)) {
		var fd FieldDiff
		if old != nil {
			fd.Field, fd.Old = old[i].name, jsonValue(old[i].value)
		}
		if new != nil {
			fd.Field, fd.New = new[i].name, jsonValue(new[i].value)
		}
		if old != nil && new != nil && string(fd.Old) == string(fd.New) {
			continue
		}
		out = append(out, fd)
	}
	return out
}

// canonicalPrefix parses s and requires it in canonical form (host bits
// zero), so the same network can't be stored twice under two spellings.
func canonicalPrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil {
		return p, schema.Problems{fmt.Sprintf("prefix %q is not an IP prefix (for example 192.0.2.0/24)", s)}
	}
	if p != p.Masked() {
		return p, schema.Problems{fmt.Sprintf("prefix %q has host bits set; did you mean %s?", s, p.Masked())}
	}
	return p, nil
}

func parseAddr(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || a.Zone() != "" {
		return a, schema.Problems{fmt.Sprintf("address %q is not an IP address", s)}
	}
	return a.Unmap(), nil
}

func checkOneOf(what, v string, allowed []string) error {
	if !slices.Contains(allowed, v) {
		return schema.Problems{fmt.Sprintf("%s must be one of %v", what, allowed)}
	}
	return nil
}

// checkRef requires id to be a row of table (vlan or ci), as a 422 rather
// than a foreign key error.
func (s *Store) checkRef(ctx context.Context, what, table, id string) error {
	if !uuidRE.MatchString(id) {
		return schema.Problems{fmt.Sprintf("%s %q is not a UUID", what, id)}
	}
	var one int
	err := s.db.QueryRow(ctx, `SELECT 1 FROM `+table+` WHERE id = $1`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return schema.Problems{fmt.Sprintf("%s %s does not exist", what, id)}
	}
	return err
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// --- VLANs

const vlanCols = `id, vid, name, site, description, created_at, updated_at`

func scanVLAN(row pgx.Row) (VLAN, error) {
	var v VLAN
	err := row.Scan(&v.ID, &v.VID, &v.Name, &v.Site, &v.Description, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

func checkVLAN(v VLAN) error {
	var p schema.Problems
	if v.VID < 1 || v.VID > 4094 {
		p = append(p, "vid must be between 1 and 4094")
	}
	if v.Name == "" {
		p = append(p, "name is required")
	}
	if len(p) > 0 {
		return p
	}
	return nil
}

// CreateVLAN creates a VLAN.
func (s *Store) CreateVLAN(ctx context.Context, a Actor, in VLANInput) (VLAN, error) {
	var v VLAN
	if in.VID == nil {
		return v, schema.Problems{"vid is required"}
	}
	set(&v.VID, in.VID)
	set(&v.Name, in.Name)
	set(&v.Site, in.Site)
	set(&v.Description, in.Description)
	if err := checkVLAN(v); err != nil {
		return v, err
	}
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		v, err = scanVLAN(tx.db.QueryRow(ctx,
			`INSERT INTO vlan (vid, name, site, description) VALUES ($1, $2, $3, $4) RETURNING `+vlanCols,
			v.VID, v.Name, v.Site, v.Description))
		if err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityVLAN, v.ID, OpCreate, nil, recordDiff(nil, v.fields()))
	})
	return v, err
}

// GetVLAN returns one VLAN.
func (s *Store) GetVLAN(ctx context.Context, id string) (VLAN, error) {
	if !uuidRE.MatchString(id) {
		return VLAN{}, ErrNotFound
	}
	return scanVLAN(s.db.QueryRow(ctx, `SELECT `+vlanCols+` FROM vlan WHERE id = $1`, id))
}

// ListVLANs returns VLANs by site and vid; site and vid (0 = any) filter.
func (s *Store) ListVLANs(ctx context.Context, site *string, vid int) ([]VLAN, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+vlanCols+` FROM vlan
		  WHERE ($1::text IS NULL OR site = $1) AND ($2 = 0 OR vid = $2)
		  ORDER BY site, vid`, site, vid)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanVLAN)
}

// UpdateVLAN patches a VLAN.
func (s *Store) UpdateVLAN(ctx context.Context, a Actor, id string, in VLANInput) (VLAN, error) {
	var v VLAN
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanVLAN(tx.db.QueryRow(ctx, `SELECT `+vlanCols+` FROM vlan WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		v = old
		set(&v.VID, in.VID)
		set(&v.Name, in.Name)
		set(&v.Site, in.Site)
		set(&v.Description, in.Description)
		if err := checkVLAN(v); err != nil {
			return err
		}
		diff := recordDiff(old.fields(), v.fields())
		if len(diff) == 0 {
			return nil
		}
		if v, err = scanVLAN(tx.db.QueryRow(ctx,
			`UPDATE vlan SET vid = $2, name = $3, site = $4, description = $5, updated_at = now()
			  WHERE id = $1 RETURNING `+vlanCols, id, v.VID, v.Name, v.Site, v.Description)); err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityVLAN, id, OpUpdate, nil, diff)
	})
	return v, err
}

// DeleteVLAN deletes a VLAN no prefix uses; its last state is in change_log.
func (s *Store) DeleteVLAN(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanVLAN(tx.db.QueryRow(ctx, `DELETE FROM vlan WHERE id = $1 RETURNING `+vlanCols, id))
		if err != nil {
			if mapped := mapPgError(err); errors.Is(mapped, ErrConflict) {
				return conflictf("the VLAN is still used by a prefix; remove it from the prefix first")
			}
			return err
		}
		return tx.logChange(ctx, a, EntityVLAN, id, OpDelete, nil, recordDiff(old.fields(), nil))
	})
}

// --- prefixes

const prefixCols = `id, prefix::text, status, vlan_id, site, description, name, owner, host(gateway), scan, scanner_ci, scanned_at, managed_by, external_id, created_at, updated_at`

// prefixColsOf is prefixCols on a table alias.
func prefixColsOf(alias string) string {
	cols := strings.Split(prefixCols, ", ")
	for i, c := range cols {
		if inner, ok := strings.CutPrefix(c, "host("); ok {
			cols[i] = "host(" + alias + "." + inner
		} else {
			cols[i] = alias + "." + c
		}
	}
	return strings.Join(cols, ", ")
}

func scanPrefix(row pgx.Row) (Prefix, error) {
	var p Prefix
	err := row.Scan(&p.ID, &p.Prefix, &p.Status, &p.VLANID, &p.Site, &p.Description, &p.Name, &p.Owner, &p.Gateway, &p.Scan, &p.ScannerCI, &p.ScannedAt, &p.ManagedBy, &p.ExternalID, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// applyPrefix applies in to p and validates the result.
func (s *Store) applyPrefix(ctx context.Context, p *Prefix, in PrefixInput) error {
	if in.Prefix != nil {
		np, err := canonicalPrefix(*in.Prefix)
		if err != nil {
			return err
		}
		p.Prefix = np.String()
	}
	set(&p.Status, in.Status)
	set(&p.Site, in.Site)
	set(&p.Description, in.Description)
	set(&p.Name, in.Name)
	set(&p.Owner, in.Owner)
	set(&p.Scan, in.Scan)
	if in.Gateway != nil {
		p.Gateway = nil
		if *in.Gateway != "" {
			g, err := parseAddr(*in.Gateway)
			if err != nil {
				return schema.Problems{fmt.Sprintf("gateway %q is not an IP address", *in.Gateway)}
			}
			gs := g.String()
			p.Gateway = &gs
		}
	}
	if p.Gateway != nil {
		np := netip.MustParsePrefix(p.Prefix)
		g := netip.MustParseAddr(*p.Gateway)
		first, last := usableRange(np)
		if !np.Contains(g) || g.Compare(first) < 0 || g.Compare(last) > 0 {
			return schema.Problems{fmt.Sprintf("gateway %s is not a usable address of %s", g, np)}
		}
	}
	if in.VLANID != nil {
		p.VLANID = nil
		if *in.VLANID != "" {
			id := strings.ToLower(*in.VLANID)
			if err := s.checkRef(ctx, "vlan_id", "vlan", id); err != nil {
				return err
			}
			p.VLANID = &id
		}
	}
	if in.ScannerCI != nil {
		p.ScannerCI = nil
		if *in.ScannerCI != "" {
			id := strings.ToLower(*in.ScannerCI)
			if err := s.checkRef(ctx, "scanner_ci", "ci", id); err != nil {
				return err
			}
			p.ScannerCI = &id
		}
	}
	if in.Scan != nil && !*in.Scan && in.ScannerCI == nil {
		p.ScannerCI = nil // no longer scanned, by anyone
	}
	if p.ScannerCI != nil && !p.Scan {
		return schema.Problems{"scanner_ci: only a prefix flagged for scanning (scan) has a scanning host"}
	}
	return checkOneOf("status", p.Status, prefixStatuses)
}

// CreatePrefix creates a prefix. Status defaults to active.
func (s *Store) CreatePrefix(ctx context.Context, a Actor, in PrefixInput) (Prefix, error) {
	p := Prefix{Status: "active"}
	if in.Prefix == nil {
		return p, schema.Problems{"prefix is required"}
	}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.applyPrefix(ctx, &p, in); err != nil {
			return err
		}
		var err error
		p, err = scanPrefix(tx.db.QueryRow(ctx,
			`INSERT INTO ip_prefix (prefix, status, vlan_id, site, description, scan, scanner_ci, name, owner, gateway)
			 VALUES ($1::cidr, $2, $3, $4, $5, $6, $7, $8, $9, $10::inet)
			 RETURNING `+prefixCols, p.Prefix, p.Status, p.VLANID, p.Site, p.Description, p.Scan, p.ScannerCI, p.Name, p.Owner, p.Gateway))
		if err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityPrefix, p.ID, OpCreate, nil, recordDiff(nil, p.fields()))
	})
	return p, err
}

// GetPrefix returns one prefix.
func (s *Store) GetPrefix(ctx context.Context, id string) (Prefix, error) {
	if !uuidRE.MatchString(id) {
		return Prefix{}, ErrNotFound
	}
	return scanPrefix(s.db.QueryRow(ctx, `SELECT `+prefixCols+` FROM ip_prefix WHERE id = $1`, id))
}

// PrefixFilter narrows ListPrefixes; zero values mean no filter.
type PrefixFilter struct {
	Within   string // prefixes inside this one (including itself)
	Contains string // prefixes containing this address or prefix
	Site     *string
	VLANID   string
	Status   string
	Scan     *bool // flagged for the network sweep, or not
}

// ListPrefixes returns prefixes in address order (a parent before its
// children).
func (s *Store) ListPrefixes(ctx context.Context, f PrefixFilter) ([]Prefix, error) {
	var within, contains *string
	if f.Within != "" {
		p, err := netip.ParsePrefix(f.Within)
		if err != nil {
			return nil, schema.Problems{fmt.Sprintf("within %q is not an IP prefix", f.Within)}
		}
		w := p.Masked().String()
		within = &w
	}
	if f.Contains != "" {
		c := f.Contains
		if a, err := netip.ParseAddr(c); err == nil {
			c = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()).String()
		} else if _, err := netip.ParsePrefix(c); err != nil {
			return nil, schema.Problems{fmt.Sprintf("contains %q is not an IP address or prefix", f.Contains)}
		}
		contains = &c
	}
	if f.VLANID != "" && !uuidRE.MatchString(f.VLANID) {
		return nil, schema.Problems{fmt.Sprintf("vlan_id %q is not a UUID", f.VLANID)}
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+prefixCols+` FROM ip_prefix
		  WHERE ($1::cidr IS NULL OR prefix <<= $1::cidr)
		    AND ($2::cidr IS NULL OR prefix >>= $2::cidr)
		    AND ($3::text IS NULL OR site = $3)
		    AND ($4 = '' OR vlan_id = $4::uuid)
		    AND ($5 = '' OR status = $5)
		    AND ($6::boolean IS NULL OR scan = $6)
		  ORDER BY prefix`, within, contains, f.Site, f.VLANID, f.Status, f.Scan)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPrefix)
}

// UpdatePrefix patches a prefix.
func (s *Store) UpdatePrefix(ctx context.Context, a Actor, id string, in PrefixInput) (Prefix, error) {
	var p Prefix
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanPrefix(tx.db.QueryRow(ctx, `SELECT `+prefixCols+` FROM ip_prefix WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		p = old
		if err := old.readOnly("change"); err != nil {
			return err
		}
		if err := tx.applyPrefix(ctx, &p, in); err != nil {
			return err
		}
		diff := recordDiff(old.fields(), p.fields())
		if len(diff) == 0 {
			return nil
		}
		if p, err = scanPrefix(tx.db.QueryRow(ctx,
			`UPDATE ip_prefix SET prefix = $2::cidr, status = $3, vlan_id = $4, site = $5, description = $6, scan = $7, scanner_ci = $8,
			        name = $9, owner = $10, gateway = $11::inet, updated_at = now()
			  WHERE id = $1 RETURNING `+prefixCols, id, p.Prefix, p.Status, p.VLANID, p.Site, p.Description, p.Scan, p.ScannerCI, p.Name, p.Owner, p.Gateway)); err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityPrefix, id, OpUpdate, nil, diff)
	})
	return p, err
}

// DeletePrefix deletes a prefix; address records inside it stay.
func (s *Store) DeletePrefix(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		cur, err := scanPrefix(tx.db.QueryRow(ctx, `SELECT `+prefixCols+` FROM ip_prefix WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if err := cur.readOnly("delete"); err != nil {
			return err
		}
		old, err := scanPrefix(tx.db.QueryRow(ctx, `DELETE FROM ip_prefix WHERE id = $1 RETURNING `+prefixCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityPrefix, id, OpDelete, nil, recordDiff(old.fields(), nil))
	})
}

// --- address records

const addressCols = `id, host(address), status, ci_id, dns_name, description, created_at, updated_at`

func scanAddress(row pgx.Row) (IPAddress, error) {
	var r IPAddress
	err := row.Scan(&r.ID, &r.Address, &r.Status, &r.CIID, &r.DNSName, &r.Description, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func ciIDs(id *string) []string {
	if id == nil {
		return nil
	}
	return []string{*id}
}

func (s *Store) applyAddress(ctx context.Context, r *IPAddress, in IPAddressInput) error {
	if in.Address != nil {
		addr, err := parseAddr(*in.Address)
		if err != nil {
			return err
		}
		r.Address = addr.String()
	}
	set(&r.Status, in.Status)
	set(&r.DNSName, in.DNSName)
	set(&r.Description, in.Description)
	if in.CIID != nil {
		r.CIID = nil
		if *in.CIID != "" {
			id := strings.ToLower(*in.CIID)
			if err := s.checkRef(ctx, "ci_id", "ci", id); err != nil {
				return err
			}
			r.CIID = &id
		}
	}
	return checkOneOf("status", r.Status, addressStatuses)
}

// CreateIPAddress creates an address record. Status defaults to active.
func (s *Store) CreateIPAddress(ctx context.Context, a Actor, in IPAddressInput) (IPAddress, error) {
	r := IPAddress{Status: "active"}
	if in.Address == nil {
		return r, schema.Problems{"address is required"}
	}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.applyAddress(ctx, &r, in); err != nil {
			return err
		}
		var err error
		r, err = scanAddress(tx.db.QueryRow(ctx,
			`INSERT INTO ip_address (address, status, ci_id, dns_name, description) VALUES ($1::inet, $2, $3, $4, $5)
			 RETURNING `+addressCols, r.Address, r.Status, r.CIID, r.DNSName, r.Description))
		if err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityIPAddress, r.ID, OpCreate, ciIDs(r.CIID), recordDiff(nil, r.fields()))
	})
	return r, err
}

// GetIPAddress returns one address record.
func (s *Store) GetIPAddress(ctx context.Context, id string) (IPAddress, error) {
	if !uuidRE.MatchString(id) {
		return IPAddress{}, ErrNotFound
	}
	return scanAddress(s.db.QueryRow(ctx, `SELECT `+addressCols+` FROM ip_address WHERE id = $1`, id))
}

// AddressFilter narrows ListIPAddresses; zero values mean no filter.
type AddressFilter struct {
	Within  string // addresses inside this prefix
	CIID    string
	Status  string
	DNSName string
}

// ListIPAddresses returns address records in address order.
func (s *Store) ListIPAddresses(ctx context.Context, f AddressFilter) ([]IPAddress, error) {
	var within *string
	if f.Within != "" {
		p, err := netip.ParsePrefix(f.Within)
		if err != nil {
			return nil, schema.Problems{fmt.Sprintf("within %q is not an IP prefix", f.Within)}
		}
		w := p.Masked().String()
		within = &w
	}
	if f.CIID != "" && !uuidRE.MatchString(f.CIID) {
		return nil, schema.Problems{fmt.Sprintf("ci_id %q is not a UUID", f.CIID)}
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+addressCols+` FROM ip_address
		  WHERE ($1::cidr IS NULL OR address <<= $1::cidr)
		    AND ($2 = '' OR ci_id = $2::uuid)
		    AND ($3 = '' OR status = $3)
		    AND ($4 = '' OR dns_name = $4)
		  ORDER BY address`, within, f.CIID, f.Status, f.DNSName)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanAddress)
}

// UpdateIPAddress patches an address record.
func (s *Store) UpdateIPAddress(ctx context.Context, a Actor, id string, in IPAddressInput) (IPAddress, error) {
	var r IPAddress
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanAddress(tx.db.QueryRow(ctx, `SELECT `+addressCols+` FROM ip_address WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		r = old
		if err := tx.applyAddress(ctx, &r, in); err != nil {
			return err
		}
		diff := recordDiff(old.fields(), r.fields())
		if len(diff) == 0 {
			return nil
		}
		if r, err = scanAddress(tx.db.QueryRow(ctx,
			`UPDATE ip_address SET address = $2::inet, status = $3, ci_id = $4, dns_name = $5, description = $6, updated_at = now()
			  WHERE id = $1 RETURNING `+addressCols, id, r.Address, r.Status, r.CIID, r.DNSName, r.Description)); err != nil {
			return mapPgError(err)
		}
		// Both the old and the new CI see the change in their history.
		cis := ciIDs(old.CIID)
		if r.CIID != nil && !slices.Contains(cis, *r.CIID) {
			cis = append(cis, *r.CIID)
		}
		return tx.logChange(ctx, a, EntityIPAddress, id, OpUpdate, cis, diff)
	})
	return r, err
}

// DeleteIPAddress deletes an address record; its last state is in change_log.
func (s *Store) DeleteIPAddress(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanAddress(tx.db.QueryRow(ctx, `DELETE FROM ip_address WHERE id = $1 RETURNING `+addressCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityIPAddress, id, OpDelete, ciIDs(old.CIID), recordDiff(old.fields(), nil))
	})
}

func collect[T any](rows pgx.Rows, scan func(pgx.Row) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// --- lookups

// IPUser is a CI that uses an address, and how ngcdb knows.
type IPUser struct {
	ID     string  `json:"id"`
	Type   string  `json:"type"`
	Name   string  `json:"name"`
	Status string  `json:"status"`
	Owner  string  `json:"owner"`
	Via    []IPVia `json:"via"`
}

// IPVia says where an address-to-CI link comes from: an address record
// ("ip_address"), or an attribute value with its key, kind and source.
type IPVia struct {
	From   string `json:"from"`
	Key    string `json:"key,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Source string `json:"source,omitempty"`
}

// attributeIPs returns, by address, the CIs (not retired) whose IP
// attributes hold one of addrs, or, with addrs nil, any address inside
// scope (every address if scope is not valid). It reads attribute_address,
// which holds every address in an attribute value; the types' schemas say
// which keys count.
func (s *Store) attributeIPs(ctx context.Context, addrs []netip.Addr, scope netip.Prefix) (map[netip.Addr][]IPUser, error) {
	types, err := s.ListCITypes(ctx)
	if err != nil {
		return nil, err
	}
	var typeCol, keyCol []string
	for _, t := range types {
		comp, err := s.schemas.Get("ci_type/"+t.Name, t.Version, t.AttributeSchema)
		if err != nil {
			return nil, err
		}
		for _, k := range comp.IPKeys() {
			typeCol, keyCol = append(typeCol, t.Name), append(keyCol, k)
		}
	}
	out := map[netip.Addr][]IPUser{}
	if len(typeCol) == 0 {
		return out, nil
	}
	// Separate statements, so each is planned for the index it can use.
	where, args := "", []any{typeCol, keyCol}
	switch {
	case addrs != nil:
		texts := make([]string, len(addrs))
		for i, a := range addrs {
			texts[i] = a.Unmap().String()
		}
		where, args = ` AND a.address = ANY ($3::inet[])`, append(args, texts)
	case scope.IsValid():
		where, args = ` AND a.address <<= $3::cidr`, append(args, scope.String())
	}
	rows, err := s.db.Query(ctx,
		`SELECT ci.id, ci.type, ci.name, ci.status, ci.owner, a.key, a.kind, a.source, host(a.address)
		   FROM attribute_address a JOIN ci ON ci.id = a.ci_id
		  WHERE ci.status <> 'retired'
		    AND (ci.type, a.key) IN (SELECT * FROM unnest($1::text[], $2::text[]))`+where+`
		  ORDER BY ci.name, ci.id, a.key, a.kind, a.source`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u IPUser
		via := IPVia{From: "attribute"}
		var text string
		if err := rows.Scan(&u.ID, &u.Type, &u.Name, &u.Status, &u.Owner, &via.Key, &via.Kind, &via.Source, &text); err != nil {
			return nil, err
		}
		addr, err := netip.ParseAddr(text)
		if err != nil {
			return nil, err
		}
		users := out[addr]
		if n := len(users); n > 0 && users[n-1].ID == u.ID {
			users[n-1].Via = append(users[n-1].Via, via)
		} else {
			u.Via = []IPVia{via}
			users = append(users, u)
		}
		out[addr] = users
	}
	return out, rows.Err()
}

// addRecordUser adds the CI of an address record to users.
func (s *Store) addRecordUser(ctx context.Context, users []IPUser, r IPAddress) ([]IPUser, error) {
	if r.CIID == nil {
		return users, nil
	}
	via := IPVia{From: "ip_address"}
	for i := range users {
		if users[i].ID == *r.CIID {
			users[i].Via = append([]IPVia{via}, users[i].Via...)
			return users, nil
		}
	}
	c, err := scanCIRow(s.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1`, *r.CIID))
	if err != nil {
		return nil, err
	}
	return append([]IPUser{{ID: c.ID, Type: c.Type, Name: c.Name, Status: c.Status, Owner: c.Owner, Via: []IPVia{via}}}, users...), nil
}

// Resolution is what ngcdb knows about one address (GET /api/resolve).
type Resolution struct {
	IP string `json:"ip"`
	// Prefixes that contain the address, most specific first.
	Prefixes []Prefix `json:"prefixes"`
	// VLAN of the most specific prefix that has one.
	VLAN *VLAN `json:"vlan,omitempty"`
	// Address is the address record, if there is one.
	Address *IPAddress `json:"address,omitempty"`
	// CIs that use the address: the record's CI, then CIs whose IP
	// attributes hold it (retired CIs left out).
	CIs []IPUser `json:"cis"`
	// Seen lists the network sweep's sightings of the address, by source.
	Seen []SeenAddress `json:"seen"`
}

// Resolve answers "what is this IP": its prefixes and VLAN, its record and
// the CIs that use it, to turn an IP into CIs.
func (s *Store) Resolve(ctx context.Context, ip string) (Resolution, error) {
	addr, err := parseAddr(ip)
	if err != nil {
		return Resolution{}, err
	}
	res := Resolution{IP: addr.String(), CIs: []IPUser{}}
	var out Resolution
	err = s.InTx(ctx, func(tx *Store) error {
		rows, err := tx.db.Query(ctx,
			`SELECT `+prefixCols+` FROM ip_prefix WHERE prefix >>= $1::inet ORDER BY masklen(prefix) DESC`, res.IP)
		if err != nil {
			return err
		}
		if res.Prefixes, err = collect(rows, scanPrefix); err != nil {
			return err
		}
		for _, p := range res.Prefixes {
			if p.VLANID != nil {
				v, err := scanVLAN(tx.db.QueryRow(ctx, `SELECT `+vlanCols+` FROM vlan WHERE id = $1`, *p.VLANID))
				if err != nil {
					return err
				}
				res.VLAN = &v
				break
			}
		}
		rec, err := scanAddress(tx.db.QueryRow(ctx, `SELECT `+addressCols+` FROM ip_address WHERE address = $1::inet`, res.IP))
		switch {
		case err == nil:
			res.Address = &rec
		case !errors.Is(err, ErrNotFound):
			return err
		}
		users, err := tx.attributeIPs(ctx, []netip.Addr{addr}, netip.Prefix{})
		if err != nil {
			return err
		}
		res.CIs = append(res.CIs, users[addr]...)
		if res.Address != nil {
			if res.CIs, err = tx.addRecordUser(ctx, res.CIs, *res.Address); err != nil {
				return err
			}
		}
		if res.Seen, err = tx.ListSeenAddresses(ctx, SeenFilter{Address: res.IP}); err != nil {
			return err
		}
		out = res
		return nil
	})
	return out, err
}

// UsedAddress is one address in use inside a prefix.
type UsedAddress struct {
	Address string     `json:"address"`
	Record  *IPAddress `json:"record,omitempty"`
	CIs     []IPUser   `json:"cis"`
	// Seen lists the network sweep's sightings of it, by source.
	Seen []SeenAddress `json:"seen,omitempty"`
	// Gateway marks the prefix's gateway.
	Gateway bool `json:"gateway,omitempty"`
}

// PrefixUsage is a prefix with the addresses used inside it.
type PrefixUsage struct {
	Prefix Prefix `json:"prefix"`
	// Size is the number of addresses in the prefix.
	Size *big.Int `json:"size"`
	// Used counts the distinct addresses with a record, a CI or a
	// sighting (none of them is handed out).
	Used int `json:"used"`
	// Seen counts the addresses the network sweep saw, Unknown those of
	// them with no record and no CI (a machine ngcdb doesn't know, or a
	// host without the agent), outside DHCP ranges.
	Seen      int           `json:"seen"`
	Unknown   int           `json:"unknown"`
	Addresses []UsedAddress `json:"addresses"`
	// Ranges are the ranges with an address in the prefix.
	Ranges []IPRange `json:"ranges"`
	// UsedPercent is the share of its addresses in child prefixes, ranges
	// or used, 0 to 100.
	UsedPercent float64 `json:"used_percent"`
}

// PrefixUsage lists the addresses used inside a prefix: address records,
// addresses in CIs' IP attributes and addresses the sweep saw, in address
// order.
func (s *Store) PrefixUsage(ctx context.Context, id string) (PrefixUsage, error) {
	var u PrefixUsage
	err := s.InTx(ctx, func(tx *Store) error {
		p, err := tx.GetPrefix(ctx, id)
		if err != nil {
			return err
		}
		np := netip.MustParsePrefix(p.Prefix)
		u.Prefix = p
		u.Size = new(big.Int).Lsh(big.NewInt(1), uint(np.Addr().BitLen()-np.Bits()))
		if u.Ranges, err = tx.ListIPRanges(ctx, RangeFilter{Overlaps: p.Prefix}); err != nil {
			return err
		}
		byAddr, err := tx.usedIn(ctx, np, p.Gateway)
		if err != nil {
			return err
		}
		for a, ua := range byAddr {
			if ua.Seen != nil {
				u.Seen++
				if ua.Record == nil && len(ua.CIs) == 0 && !inDHCP(u.Ranges, a) {
					u.Unknown++
				}
			}
		}
		addrs := make([]netip.Addr, 0, len(byAddr))
		for a := range byAddr {
			addrs = append(addrs, a)
		}
		slices.SortFunc(addrs, netip.Addr.Compare)
		u.Addresses = make([]UsedAddress, 0, len(addrs))
		for _, a := range addrs {
			u.Addresses = append(u.Addresses, *byAddr[a])
		}
		u.Used = len(addrs)
		ix, err := tx.loadIPAMIndex(ctx, np)
		if err != nil {
			return err
		}
		u.UsedPercent = ix.usedPercent(np)
		return nil
	})
	return u, err
}

// usedIn gathers the addresses used inside scope: address records (with
// the CI each names), addresses in CIs' IP attributes, the network
// sweep's sightings, and gateway if it lies inside.
func (s *Store) usedIn(ctx context.Context, scope netip.Prefix, gateway *string) (map[netip.Addr]*UsedAddress, error) {
	cidr := scope.String()
	records, err := s.ListIPAddresses(ctx, AddressFilter{Within: cidr})
	if err != nil {
		return nil, err
	}
	users, err := s.attributeIPs(ctx, nil, scope)
	if err != nil {
		return nil, err
	}
	byAddr := map[netip.Addr]*UsedAddress{}
	at := func(a netip.Addr) *UsedAddress {
		ua := byAddr[a]
		if ua == nil {
			ua = &UsedAddress{Address: a.String(), CIs: []IPUser{}}
			byAddr[a] = ua
		}
		return ua
	}
	for a, us := range users {
		at(a).CIs = us
	}
	for _, r := range records {
		ua := at(netip.MustParseAddr(r.Address))
		rec := r
		ua.Record = &rec
		if ua.CIs, err = s.addRecordUser(ctx, ua.CIs, r); err != nil {
			return nil, err
		}
	}
	if gateway != nil {
		if a := netip.MustParseAddr(*gateway); scope.Contains(a) {
			at(a).Gateway = true
		}
	}
	seen, err := s.ListSeenAddresses(ctx, SeenFilter{Within: cidr})
	if err != nil {
		return nil, err
	}
	for _, sa := range seen {
		ua := at(netip.MustParseAddr(sa.Address))
		ua.Seen = append(ua.Seen, sa)
	}
	return byAddr, nil
}

// --- free addresses

// MaxFreeAddresses caps one FreeAddresses call.
const MaxFreeAddresses = 1000

// lastAddr is the last address of p (the IPv4 broadcast address).
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// usableRange is the first and last address of p that can be handed out.
// IPv4 leaves out the network and broadcast addresses and IPv6 the
// subnet-router anycast address (the first one), except in /31, /32, /127
// and /128, where every address is usable.
func usableRange(p netip.Prefix) (first, last netip.Addr) {
	first, last = p.Masked().Addr(), lastAddr(p)
	if p.Bits() >= first.BitLen()-1 {
		return first, last
	}
	first = first.Next()
	if first.Is4() {
		last = last.Prev()
	}
	return first, last
}

// FreeAddresses is the start of a prefix's free addresses.
type FreeAddresses struct {
	Prefix    Prefix   `json:"prefix"`
	Addresses []string `json:"addresses"`
}

// FreeAddresses returns up to n (1 to MaxFreeAddresses) of a prefix's free
// addresses, lowest first: addresses with no record, in no CI's IP
// attributes (retired CIs left out), never seen by the network sweep,
// not the gateway and outside every range and more specific prefix (a
// child prefix hands out its own addresses), and not the network,
// broadcast or IPv6 subnet-router address.
func (s *Store) FreeAddresses(ctx context.Context, id string, n int) (FreeAddresses, error) {
	if n < 1 || n > MaxFreeAddresses {
		return FreeAddresses{}, schema.Problems{fmt.Sprintf("limit must be between 1 and %d", MaxFreeAddresses)}
	}
	var out FreeAddresses
	err := s.InTx(ctx, func(tx *Store) error {
		p, err := tx.GetPrefix(ctx, id)
		if err != nil {
			return err
		}
		addrs, err := tx.freeAddresses(ctx, p, n)
		out = FreeAddresses{Prefix: p, Addresses: addrs}
		return err
	})
	return out, err
}

func (s *Store) freeAddresses(ctx context.Context, p Prefix, n int) ([]string, error) {
	np := netip.MustParsePrefix(p.Prefix)
	ix, err := s.loadIPAMIndex(ctx, np)
	if err != nil {
		return nil, err
	}
	return freeIn(np, ix.occupied(np), n), nil
}

// AllocateAddress creates an address record on the prefix's first free
// address (see FreeAddresses), or on in.Address if it is set and free (a
// free one picked on the address map). Allocations from one prefix are
// serialised by a lock on its row, so two callers never get the same
// address; only active prefixes hand out addresses.
func (s *Store) AllocateAddress(ctx context.Context, a Actor, prefixID string, in IPAddressInput) (IPAddress, error) {
	var want netip.Addr
	if in.Address != nil {
		var err error
		if want, err = netip.ParseAddr(*in.Address); err != nil || want.Zone() != "" {
			return IPAddress{}, schema.Problems{"address: not an IP address without a prefix length: " + *in.Address}
		}
		want = want.Unmap()
	}
	var r IPAddress
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(prefixID) {
			return ErrNotFound
		}
		p, err := scanPrefix(tx.db.QueryRow(ctx, `SELECT `+prefixCols+` FROM ip_prefix WHERE id = $1 FOR UPDATE`, prefixID))
		if err != nil {
			return err
		}
		if err := p.readOnly("hand out its addresses"); err != nil {
			return err
		}
		if p.Status != "active" {
			return conflictf("prefix %s is %s; only active prefixes hand out addresses", p.Prefix, p.Status)
		}
		np := netip.MustParsePrefix(p.Prefix)
		if want.IsValid() {
			if !np.Contains(want) {
				return schema.Problems{fmt.Sprintf("address: %s is not in %s", want, p.Prefix)}
			}
			ix, err := tx.loadIPAMIndex(ctx, np)
			if err != nil {
				return err
			}
			if !freeAt(np, ix.occupied(np), want) {
				return conflictf("address %s is not free in %s", want, p.Prefix)
			}
			w := want.String()
			in.Address = &w
		} else {
			free, err := tx.freeAddresses(ctx, p, 1)
			if err != nil {
				return err
			}
			if len(free) == 0 {
				return conflictf("prefix %s has no free address", p.Prefix)
			}
			in.Address = &free[0]
		}
		r, err = tx.CreateIPAddress(ctx, a, in)
		return err
	})
	return r, err
}

// --- free child prefixes

// MaxFreePrefixes caps one FreePrefixes call.
const MaxFreePrefixes = 100

// FreePrefixes is the start of a prefix's free child prefixes of a length.
type FreePrefixes struct {
	Prefix   Prefix   `json:"prefix"`
	Bits     int      `json:"bits"`
	Prefixes []string `json:"prefixes"`
}

func checkBits(p netip.Prefix, bits int) error {
	if bits <= p.Bits() || bits > p.Addr().BitLen() {
		return schema.Problems{fmt.Sprintf("bits must be between %d and %d for %s", p.Bits()+1, p.Addr().BitLen(), p)}
	}
	return nil
}

// FreePrefixes returns up to n (1 to MaxFreePrefixes) prefixes of length
// bits inside a prefix, lowest first, that overlap no child prefix and no
// range and hold no used address (a record, a CI's IP attribute, a
// sighting or the gateway): "find a free /26 in 10.0.0.0/16".
func (s *Store) FreePrefixes(ctx context.Context, id string, bits, n int) (FreePrefixes, error) {
	if n < 1 || n > MaxFreePrefixes {
		return FreePrefixes{}, schema.Problems{fmt.Sprintf("limit must be between 1 and %d", MaxFreePrefixes)}
	}
	var out FreePrefixes
	err := s.InTx(ctx, func(tx *Store) error {
		p, err := tx.GetPrefix(ctx, id)
		if err != nil {
			return err
		}
		ps, err := tx.freePrefixes(ctx, p, bits, n)
		out = FreePrefixes{Prefix: p, Bits: bits, Prefixes: ps}
		return err
	})
	return out, err
}

func (s *Store) freePrefixes(ctx context.Context, p Prefix, bits, n int) ([]string, error) {
	np := netip.MustParsePrefix(p.Prefix)
	if err := checkBits(np, bits); err != nil {
		return nil, err
	}
	ix, err := s.loadIPAMIndex(ctx, np)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, b := range freeBlocks(np, bits, ix.occupied(np), n) {
		out = append(out, b.String())
	}
	return out, nil
}

// AllocatePrefix creates a child prefix of length bits on the parent's
// first free block (see FreePrefixes). in is the new prefix without its
// "prefix". Prefix allocations are serialised by a transaction-scoped
// advisory lock, so nested parents never hand out overlapping blocks;
// only active prefixes hand out children.
func (s *Store) AllocatePrefix(ctx context.Context, a Actor, parentID string, bits int, in PrefixInput) (Prefix, error) {
	if in.Prefix != nil {
		return Prefix{}, schema.Problems{"prefix is chosen by the server; leave it out and give bits"}
	}
	var out Prefix
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(parentID) {
			return ErrNotFound
		}
		if _, err := tx.db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ngcdb.allocate_prefix'))`); err != nil {
			return err
		}
		p, err := scanPrefix(tx.db.QueryRow(ctx, `SELECT `+prefixCols+` FROM ip_prefix WHERE id = $1 FOR UPDATE`, parentID))
		if err != nil {
			return err
		}
		if err := p.readOnly("make its subnets"); err != nil {
			return err
		}
		if p.Status != "active" {
			return conflictf("prefix %s is %s; only active prefixes hand out child prefixes", p.Prefix, p.Status)
		}
		free, err := tx.freePrefixes(ctx, p, bits, 1)
		if err != nil {
			return err
		}
		if len(free) == 0 {
			return conflictf("prefix %s has no free /%d", p.Prefix, bits)
		}
		in.Prefix = &free[0]
		out, err = tx.CreatePrefix(ctx, a, in)
		return err
	})
	return out, err
}
