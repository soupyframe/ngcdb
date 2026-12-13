// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// EntityIPRange is an address range in change_log.
const EntityIPRange = "ip_range"

var rangeStatuses = []string{"dhcp", "reserved"}

// IPRange is a block of addresses kept as one record: a DHCP
// pool or a reserved block, from Start to End inclusive. Ranges never
// overlap; addresses in one are never handed out. A range needs no
// prefix around it.
type IPRange struct {
	ID          string    `json:"id"`
	Start       string    `json:"start_address"`
	End         string    `json:"end_address"`
	Status      string    `json:"status"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Size is the number of addresses in it, as a decimal string (an IPv6
	// range may not fit a JSON number).
	Size string `json:"size"`
}

// IPRangeInput creates a range (start and end required; status defaults to
// reserved) or patches one.
type IPRangeInput struct {
	Start       *string `json:"start_address"`
	End         *string `json:"end_address"`
	Status      *string `json:"status"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (r IPRange) fields() []field {
	return []field{{"start_address", r.Start}, {"end_address", r.End}, {"status", r.Status}, {"name", r.Name}, {"description", r.Description}}
}

const rangeCols = `id, host(start_address), host(end_address), status, name, description, created_at, updated_at`

func scanRange(row pgx.Row) (IPRange, error) {
	var r IPRange
	err := row.Scan(&r.ID, &r.Start, &r.End, &r.Status, &r.Name, &r.Description, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err == nil {
		r.Size = rangeSpan(r).size().String()
	}
	return r, err
}

func applyRange(r *IPRange, in IPRangeInput) error {
	for _, f := range []struct {
		what string
		in   *string
		dst  *string
	}{{"start_address", in.Start, &r.Start}, {"end_address", in.End, &r.End}} {
		if f.in == nil {
			continue
		}
		a, err := parseAddr(*f.in)
		if err != nil {
			return schema.Problems{fmt.Sprintf("%s %q is not an IP address", f.what, *f.in)}
		}
		*f.dst = a.String()
	}
	set(&r.Status, in.Status)
	set(&r.Name, in.Name)
	set(&r.Description, in.Description)
	sp := rangeSpan(*r)
	if sp.lo.Is4() != sp.hi.Is4() {
		return schema.Problems{"start_address and end_address must both be IPv4 or both IPv6"}
	}
	if sp.lo.Compare(sp.hi) > 0 {
		return schema.Problems{fmt.Sprintf("start_address %s is after end_address %s", sp.lo, sp.hi)}
	}
	return checkOneOf("status", r.Status, rangeStatuses)
}

// checkRangeOverlap locks the range table against other range writes (reads go
// on) and refuses r if it overlaps another range.
func (s *Store) checkRangeOverlap(ctx context.Context, r IPRange) error {
	if _, err := s.db.Exec(ctx, `LOCK TABLE ip_range IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	other, err := scanRange(s.db.QueryRow(ctx,
		`SELECT `+rangeCols+` FROM ip_range
		  WHERE family(start_address) = family($1::inet)
		    AND start_address <= $2::inet AND end_address >= $1::inet
		    AND ($3 = '' OR id <> $3::uuid)
		  ORDER BY start_address LIMIT 1`, r.Start, r.End, r.ID))
	switch {
	case err == nil:
		return conflictf("range %s-%s overlaps range %s-%s", r.Start, r.End, other.Start, other.End)
	case errors.Is(err, ErrNotFound):
		return nil
	default:
		return err
	}
}

// CreateIPRange creates a range.
func (s *Store) CreateIPRange(ctx context.Context, a Actor, in IPRangeInput) (IPRange, error) {
	r := IPRange{Status: "reserved"}
	if in.Start == nil || in.End == nil {
		return r, schema.Problems{"start_address and end_address are required"}
	}
	if err := applyRange(&r, in); err != nil {
		return r, err
	}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.checkRangeOverlap(ctx, r); err != nil {
			return err
		}
		var err error
		r, err = scanRange(tx.db.QueryRow(ctx,
			`INSERT INTO ip_range (start_address, end_address, status, name, description) VALUES ($1::inet, $2::inet, $3, $4, $5)
			 RETURNING `+rangeCols, r.Start, r.End, r.Status, r.Name, r.Description))
		if err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityIPRange, r.ID, OpCreate, nil, recordDiff(nil, r.fields()))
	})
	return r, err
}

// GetIPRange returns one range.
func (s *Store) GetIPRange(ctx context.Context, id string) (IPRange, error) {
	if !uuidRE.MatchString(id) {
		return IPRange{}, ErrNotFound
	}
	return scanRange(s.db.QueryRow(ctx, `SELECT `+rangeCols+` FROM ip_range WHERE id = $1`, id))
}

// RangeFilter narrows ListIPRanges; zero values mean no filter.
type RangeFilter struct {
	// Overlaps: ranges with an address inside this prefix.
	Overlaps string
	// Contains: ranges holding this address.
	Contains string
	Status   string
}

// ListIPRanges returns ranges in address order.
func (s *Store) ListIPRanges(ctx context.Context, f RangeFilter) ([]IPRange, error) {
	var lo, hi *string
	if f.Overlaps != "" {
		p, err := canonicalPrefix(f.Overlaps)
		if err != nil {
			return nil, schema.Problems{fmt.Sprintf("overlaps %q is not an IP prefix in canonical form", f.Overlaps)}
		}
		l, h := p.Addr().String(), lastAddr(p).String()
		lo, hi = &l, &h
	}
	if f.Contains != "" {
		a, err := parseAddr(f.Contains)
		if err != nil {
			return nil, schema.Problems{fmt.Sprintf("contains %q is not an IP address", f.Contains)}
		}
		if lo != nil {
			return nil, schema.Problems{"give overlaps or contains, not both"}
		}
		as := a.String()
		lo, hi = &as, &as
	}
	if f.Status != "" {
		if err := checkOneOf("status", f.Status, rangeStatuses); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+rangeCols+` FROM ip_range
		  WHERE ($1::inet IS NULL OR (family(start_address) = family($1::inet)
		                              AND start_address <= $2::inet AND end_address >= $1::inet))
		    AND ($3 = '' OR status = $3)
		  ORDER BY start_address`, lo, hi, f.Status)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanRange)
}

// UpdateIPRange patches a range.
func (s *Store) UpdateIPRange(ctx context.Context, a Actor, id string, in IPRangeInput) (IPRange, error) {
	var r IPRange
	err := s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanRange(tx.db.QueryRow(ctx, `SELECT `+rangeCols+` FROM ip_range WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		r = old
		if err := applyRange(&r, in); err != nil {
			return err
		}
		diff := recordDiff(old.fields(), r.fields())
		if len(diff) == 0 {
			return nil
		}
		if r.Start != old.Start || r.End != old.End {
			if err := tx.checkRangeOverlap(ctx, r); err != nil {
				return err
			}
		}
		if r, err = scanRange(tx.db.QueryRow(ctx,
			`UPDATE ip_range SET start_address = $2::inet, end_address = $3::inet, status = $4, name = $5, description = $6, updated_at = now()
			  WHERE id = $1 RETURNING `+rangeCols, id, r.Start, r.End, r.Status, r.Name, r.Description)); err != nil {
			return mapPgError(err)
		}
		return tx.logChange(ctx, a, EntityIPRange, id, OpUpdate, nil, diff)
	})
	return r, err
}

// DeleteIPRange deletes a range; address records inside it stay and its
// last state is in change_log.
func (s *Store) DeleteIPRange(ctx context.Context, a Actor, id string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if !uuidRE.MatchString(id) {
			return ErrNotFound
		}
		old, err := scanRange(tx.db.QueryRow(ctx, `DELETE FROM ip_range WHERE id = $1 RETURNING `+rangeCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityIPRange, id, OpDelete, nil, recordDiff(old.fields(), nil))
	})
}

// inDHCP reports whether a is in one of ranges that is a DHCP pool: an
// address there is leased to whatever asks, so the sweep seeing it is no
// unknown machine.
func inDHCP(ranges []IPRange, a netip.Addr) bool {
	for _, r := range ranges {
		sp := rangeSpan(r)
		if r.Status == "dhcp" && sp.lo.BitLen() == a.BitLen() && sp.lo.Compare(a) <= 0 && a.Compare(sp.hi) <= 0 {
			return true
		}
	}
	return false
}
