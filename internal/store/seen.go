// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// The network sweep: a scanner reports which addresses respond
// in the prefixes flagged for scanning (Prefix.Scan). A sighting is not CI
// data: first and last seen per (address, source), no change_log rows, no
// liveness. An address seen here is never handed out by FreeAddresses or
// AllocateAddress, however long ago it was seen, until a person deletes the
// row (logged, entity seen_address); a scanner that sees it again adds it
// back.

// EntitySeenAddress is the change_log entity of deleted sightings.
const EntitySeenAddress = "seen_address"

// MethodPattern is how an address may have been seen: "icmp", "arp", later
// probes such as "tcp:22". Not an enum, so a new probe needs no change here.
var MethodPattern = regexp.MustCompile(`^[a-z][a-z0-9_:-]{0,31}$`)

// MaxSightings caps one scan report (a /16).
const MaxSightings = 65536

// SeenAddress is an address a source saw responding.
type SeenAddress struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Source  string `json:"source"`
	// Methods are every way the source has seen it, sorted.
	Methods   []string  `json:"methods"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

func (a SeenAddress) fields() []field {
	return []field{{"address", a.Address}, {"source", a.Source}, {"methods", a.Methods},
		{"first_seen", a.FirstSeen}, {"last_seen", a.LastSeen}}
}

// Sighting is one responding address in a scan report.
type Sighting struct {
	Address string   `json:"address"`
	Methods []string `json:"methods"`
}

// ScanResult is what a scan report changed.
type ScanResult struct {
	Prefix Prefix `json:"prefix"`
	// New counts addresses the source had not seen before, Seen the
	// others it saw again.
	New  int `json:"new"`
	Seen int `json:"seen"`
}

const seenCols = `id, host(address), source, methods, first_seen, last_seen`

func scanSeen(row pgx.Row) (SeenAddress, error) {
	var a SeenAddress
	err := row.Scan(&a.ID, &a.Address, &a.Source, &a.Methods, &a.FirstSeen, &a.LastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// checkSightings validates a scan report's addresses against its prefix
// and merges repeats, returning addresses and their methods (comma-joined),
// in address order.
func checkSightings(p netip.Prefix, in []Sighting) ([]string, []string, error) {
	if len(in) > MaxSightings {
		return nil, nil, schema.Problems{fmt.Sprintf("at most %d addresses in one report", MaxSightings)}
	}
	var problems schema.Problems
	byAddr := map[netip.Addr][]string{}
	for i, s := range in {
		a, err := netip.ParseAddr(s.Address)
		if err != nil || a.Zone() != "" {
			problems = append(problems, fmt.Sprintf("addresses[%d]: %q is not an IP address", i, s.Address))
			continue
		}
		a = a.Unmap()
		if !p.Contains(a) {
			problems = append(problems, fmt.Sprintf("addresses[%d]: %s is not in %s", i, a, p))
			continue
		}
		if len(s.Methods) == 0 {
			problems = append(problems, fmt.Sprintf("addresses[%d]: methods: at least one (icmp, arp)", i))
		}
		for _, m := range s.Methods {
			if !MethodPattern.MatchString(m) {
				problems = append(problems, fmt.Sprintf("addresses[%d]: method %q must match %s", i, m, MethodPattern))
			}
		}
		byAddr[a] = append(byAddr[a], s.Methods...)
	}
	if len(problems) > 0 {
		return nil, nil, problems
	}
	addrs := make([]netip.Addr, 0, len(byAddr))
	for a := range byAddr {
		addrs = append(addrs, a)
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	outA := make([]string, len(addrs))
	outM := make([]string, len(addrs))
	for i, a := range addrs {
		ms := byAddr[a]
		slices.Sort(ms)
		outA[i], outM[i] = a.String(), strings.Join(slices.Compact(ms), ",")
	}
	return outA, outM, nil
}

// Scanner is who reports a scan, for ScanJobs and ReportScan: nil is a
// write token (any flagged prefix). A scan token (ScopeKey "") may report
// prefixes with no scanning host; a host's ngcdb-agent (its ingest token's
// source and scope) those whose scanning host is a CI it reports.
type Scanner struct {
	Source   string
	ScopeKey string // the ingest scope as JSON, as ingest_presence keys it
}

// scannerFilter is SQL over ip_prefix p for the prefixes sc may report
// ($1 source, $2 scope key).
const scannerFilter = `p.scan AND CASE WHEN $2 = '' THEN p.scanner_ci IS NULL
	  ELSE p.scanner_ci IN (SELECT ci_id FROM ingest_presence WHERE source = $1 AND scope_key = $2) END`

// ScanJobs lists the prefixes sc is to scan, in address order.
func (s *Store) ScanJobs(ctx context.Context, sc Scanner) ([]Prefix, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+prefixColsOf("p")+` FROM ip_prefix p WHERE `+scannerFilter+` ORDER BY p.prefix`,
		sc.Source, sc.ScopeKey)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanPrefix)
}

// CountSeen sets each prefix's Seen: the distinct addresses any source
// saw inside it. One query.
func (s *Store) CountSeen(ctx context.Context, ps []Prefix) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	rows, err := s.db.Query(ctx,
		`SELECT p.id::text, count(DISTINCT a.address) FROM ip_prefix p
		   LEFT JOIN seen_address a ON a.address <<= p.prefix
		  WHERE p.id = ANY ($1::uuid[]) GROUP BY p.id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := map[string]int{}
	for rows.Next() {
		var id string
		var c int
		if err := rows.Scan(&id, &c); err != nil {
			return err
		}
		n[id] = c
	}
	for i := range ps {
		c := n[ps[i].ID]
		ps[i].Seen = &c
	}
	return rows.Err()
}

// ReportScan records what source saw responding in the prefix cidr, which
// must exist and be flagged for scanning (ErrConflict otherwise), and be
// one sc may report (nil: any; ErrForbidden otherwise): each
// address's last seen becomes now (first seen too, if new) and its methods
// gain the reported ones. Addresses left out are kept: a report adds
// sightings, it never removes one. It sets the prefix's ScannedAt.
func (s *Store) ReportScan(ctx context.Context, sc *Scanner, source, cidr string, in []Sighting) (ScanResult, error) {
	var res ScanResult
	if !schema.SourcePattern.MatchString(source) {
		return res, schema.Problems{fmt.Sprintf("source %q must match %s", source, schema.SourcePattern)}
	}
	np, err := canonicalPrefix(cidr)
	if err != nil {
		return res, err
	}
	addrs, methods, err := checkSightings(np, in)
	if err != nil {
		return res, err
	}
	err = s.InTx(ctx, func(tx *Store) error {
		p, err := scanPrefix(tx.db.QueryRow(ctx,
			`UPDATE ip_prefix SET scanned_at = now() WHERE prefix = $1::cidr RETURNING `+prefixCols, np.String()))
		if errors.Is(err, ErrNotFound) {
			return schema.Problems{fmt.Sprintf("prefix: no prefix %s", np)}
		}
		if err != nil {
			return err
		}
		if !p.Scan {
			return conflictf("prefix %s is not flagged for scanning", p.Prefix)
		}
		if sc != nil {
			var ok bool
			if err := tx.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ip_prefix p WHERE p.id = $3 AND `+scannerFilter+`)`,
				sc.Source, sc.ScopeKey, p.ID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: prefix %s is scanned by another host", ErrForbidden, p.Prefix)
			}
		}
		res.Prefix = p
		rows, err := tx.db.Query(ctx,
			`INSERT INTO seen_address AS s (address, source, methods)
			 SELECT a::inet, $1, string_to_array(m, ',') FROM unnest($2::text[], $3::text[]) AS i (a, m)
			 ON CONFLICT (address, source) DO UPDATE
			   SET last_seen = now(),
			       methods = ARRAY(SELECT DISTINCT x FROM unnest(s.methods || excluded.methods) x ORDER BY x)
			 RETURNING xmax = 0`, source, addrs, methods)
		if err != nil {
			return err
		}
		inserted, err := pgx.CollectRows(rows, pgx.RowTo[bool])
		if err != nil {
			return err
		}
		for _, ok := range inserted {
			if ok {
				res.New++
			} else {
				res.Seen++
			}
		}
		return nil
	})
	return res, err
}

// SeenFilter narrows ListSeenAddresses; zero values mean no filter.
type SeenFilter struct {
	Within  string // addresses inside this prefix
	Address string // one address
	Source  string
}

// ListSeenAddresses returns sightings in address order, then by source.
func (s *Store) ListSeenAddresses(ctx context.Context, f SeenFilter) ([]SeenAddress, error) {
	var within, addr *string
	if f.Within != "" {
		p, err := netip.ParsePrefix(f.Within)
		if err != nil {
			return nil, schema.Problems{fmt.Sprintf("within %q is not an IP prefix", f.Within)}
		}
		w := p.Masked().String()
		within = &w
	}
	if f.Address != "" {
		a, err := parseAddr(f.Address)
		if err != nil {
			return nil, err
		}
		v := a.String()
		addr = &v
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+seenCols+` FROM seen_address
		  WHERE ($1::cidr IS NULL OR address <<= $1::cidr)
		    AND ($2::inet IS NULL OR address = $2::inet)
		    AND ($3 = '' OR source = $3)
		  ORDER BY address, source`, within, addr, f.Source)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanSeen)
}

// seenWithin lists the distinct addresses any source saw inside cidr.
func (s *Store) seenWithin(ctx context.Context, cidr string) ([]netip.Addr, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT host(address) FROM seen_address WHERE address <<= $1::cidr`, cidr)
	if err != nil {
		return nil, err
	}
	hosts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, len(hosts))
	for i, h := range hosts {
		out[i] = netip.MustParseAddr(h)
	}
	return out, nil
}

// GetSeenAddress returns one sighting.
func (s *Store) GetSeenAddress(ctx context.Context, id string) (SeenAddress, error) {
	if !uuidRE.MatchString(id) {
		return SeenAddress{}, ErrNotFound
	}
	return scanSeen(s.db.QueryRow(ctx, `SELECT `+seenCols+` FROM seen_address WHERE id = $1`, id))
}

// DeleteSeenAddress deletes a sighting, so the address may be handed out
// again (unless another source saw it too); the delete is in change_log.
func (s *Store) DeleteSeenAddress(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanSeen(tx.db.QueryRow(ctx, `DELETE FROM seen_address WHERE id = $1 RETURNING `+seenCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntitySeenAddress, id, OpDelete, nil, recordDiff(old.fields(), nil))
	})
}

// UnknownAddress is an address the network sweep saw responding that
// ngcdb can't account for: no address record and no CI using it.
type UnknownAddress struct {
	Address string `json:"address"`
	// Prefix is the most specific prefix holding it.
	Prefix *PrefixRef `json:"prefix"`
	// Methods are every way any source saw it, sorted.
	Methods   []string  `json:"methods"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	// Sightings are its seen_address rows, one per source.
	Sightings []SeenAddress `json:"sightings"`
}

// PrefixRef names a prefix.
type PrefixRef struct {
	ID     string `json:"id"`
	Prefix string `json:"prefix"`
}

// UnknownAddresses lists, in address order, the addresses seen
// responding that have no address record, that no CI uses (as
// GET /api/resolve finds them) and that are in no DHCP range, with their
// most specific prefix.
func (s *Store) UnknownAddresses(ctx context.Context) ([]UnknownAddress, error) {
	var out []UnknownAddress
	err := s.InTx(ctx, func(tx *Store) error {
		rows, err := tx.db.Query(ctx,
			`SELECT s.id, host(s.address), s.source, s.methods, s.first_seen, s.last_seen,
			        p.id, p.prefix::text
			   FROM seen_address s
			   LEFT JOIN LATERAL (SELECT id, prefix FROM ip_prefix
			                       WHERE prefix >>= s.address
			                       ORDER BY masklen(prefix) DESC LIMIT 1) p ON true
			  WHERE NOT EXISTS (SELECT 1 FROM ip_address r WHERE r.address = s.address)
			  ORDER BY s.address, s.source`)
		if err != nil {
			return err
		}
		byAddr := map[netip.Addr]*UnknownAddress{}
		var addrs []netip.Addr
		for rows.Next() {
			var sa SeenAddress
			var pid, pfx *string
			if err := rows.Scan(&sa.ID, &sa.Address, &sa.Source, &sa.Methods, &sa.FirstSeen, &sa.LastSeen, &pid, &pfx); err != nil {
				rows.Close()
				return err
			}
			a := netip.MustParseAddr(sa.Address)
			u := byAddr[a]
			if u == nil {
				u = &UnknownAddress{Address: sa.Address, FirstSeen: sa.FirstSeen, LastSeen: sa.LastSeen}
				if pid != nil {
					u.Prefix = &PrefixRef{ID: *pid, Prefix: *pfx}
				}
				byAddr[a] = u
				addrs = append(addrs, a)
			}
			if sa.FirstSeen.Before(u.FirstSeen) {
				u.FirstSeen = sa.FirstSeen
			}
			if sa.LastSeen.After(u.LastSeen) {
				u.LastSeen = sa.LastSeen
			}
			for _, m := range sa.Methods {
				if !slices.Contains(u.Methods, m) {
					u.Methods = append(u.Methods, m)
				}
			}
			u.Sightings = append(u.Sightings, sa)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		users, err := tx.AddressUsers(ctx, addrs)
		if err != nil {
			return err
		}
		pools, err := tx.ListIPRanges(ctx, RangeFilter{Status: "dhcp"})
		if err != nil {
			return err
		}
		out = make([]UnknownAddress, 0, len(addrs))
		for _, a := range addrs {
			if len(users[a]) > 0 || inDHCP(pools, a) {
				continue
			}
			u := byAddr[a]
			slices.Sort(u.Methods)
			out = append(out, *u)
		}
		return nil
	})
	return out, err
}

// QueueUnseen is the dismissal queue of address records a person keeps
// although the sweep doesn't see them (the key is the record's id).
const QueueUnseen = "unseen"

// UnseenRecord is an address record in a swept prefix that nothing has
// answered from for a while: likely a stale reservation.
type UnseenRecord struct {
	Record IPAddress `json:"record"`
	// Prefix is the most specific swept prefix holding it.
	Prefix PrefixRef `json:"prefix"`
	// SweptSince is the prefix's first sighting: how long the sweep has
	// been looking.
	SweptSince time.Time `json:"swept_since"`
	// LastSeen is when any source last saw the address; nil is never.
	LastSeen *time.Time `json:"last_seen"`
	// Kept is the dismissal that keeps it, when listed with kept.
	Kept *string `json:"kept,omitempty"`
}

// UnseenRecords lists, in address order, the active and reserved address
// records that are older than days, in a prefix the sweep has looked at
// for at least that long (since its first sighting), and that nothing has
// seen for that long. Records kept in queue QueueUnseen are left out, or
// with kept only they are listed.
func (s *Store) UnseenRecords(ctx context.Context, days int, kept bool) ([]UnseenRecord, error) {
	if days < 1 || days > 3650 {
		return nil, schema.Problems{fmt.Sprintf("days %d is not between 1 and 3650", days)}
	}
	rows, err := s.db.Query(ctx,
		`WITH swept AS (
		   SELECT p.id, p.prefix, (SELECT min(first_seen) FROM seen_address s WHERE s.address <<= p.prefix) AS since
		     FROM ip_prefix p WHERE p.scan)
		 SELECT r.id, host(r.address), r.status, r.ci_id, r.dns_name, r.description, r.created_at, r.updated_at,
		        w.id, w.prefix::text, w.since,
		        (SELECT max(last_seen) FROM seen_address s WHERE s.address = r.address),
		        d.id
		   FROM ip_address r
		   JOIN LATERAL (SELECT id, prefix, since FROM swept
		                  WHERE prefix >>= r.address ORDER BY masklen(prefix) DESC LIMIT 1) w ON true
		   LEFT JOIN dismissal d ON d.queue = $3 AND d.key = r.id::text
		  WHERE r.status IN ('active', 'reserved')
		    AND w.since <= now() - make_interval(days => $1)
		    AND r.created_at <= now() - make_interval(days => $1)
		    AND NOT EXISTS (SELECT 1 FROM seen_address s WHERE s.address = r.address
		                     AND s.last_seen > now() - make_interval(days => $1))
		    AND (d.id IS NOT NULL) = $2
		  ORDER BY r.address`, days, kept, QueueUnseen)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (UnseenRecord, error) {
		var u UnseenRecord
		r := &u.Record
		err := row.Scan(&r.ID, &r.Address, &r.Status, &r.CIID, &r.DNSName, &r.Description, &r.CreatedAt, &r.UpdatedAt,
			&u.Prefix.ID, &u.Prefix.Prefix, &u.SweptSince, &u.LastSeen, &u.Kept)
		return u, err
	})
}
