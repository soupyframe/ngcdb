// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/impact"
)

// Reported failures: what a monitoring system currently says is
// down, held only so impact answers count it. Not CI data: no change_log
// rows, no effect on a CI's status, no history. A row goes when its source
// reports it up, leaves it out of a resync, or lets its lease run out.

// DefaultFailureLease is how long a reported failure is held unless its
// source reports it again (a resync refreshes every one it sends).
const DefaultFailureLease = 24 * time.Hour

// DefaultFailureStorm is how many new reports one source may make in a
// minute before its POSTs stop carrying an impact answer (a storm: a
// proxy or a site link went and every host behind it alarms at once).
const DefaultFailureStorm = 60

// FailureReport is one CI a source reports down, with the source's own
// reference for the problem ("" when it has none). With On, only the CI as
// it runs on that one is down (an application on one of its hosts).
type FailureReport struct {
	CI  string
	On  string
	Ref string
}

// FailureClear removes a source's reports: those with Ref (any CI) when CI
// is empty, those of CI (any ref) when Ref is empty, else that one report.
// On narrows it to reports on that CI; empty takes every report of CI.
type FailureClear struct {
	CI  string
	On  string
	Ref string
}

// HeldFailure is a failure ngcdb holds.
type HeldFailure struct {
	Source      string     `json:"source"`
	Ref         string     `json:"ref,omitempty"`
	CI          impact.CI  `json:"ci"`
	On          *impact.CI `json:"on,omitempty"` // down only as it runs on this CI
	ReportedAt  time.Time  `json:"reported_at"`
	RefreshedAt time.Time  `json:"refreshed_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
}

// FailureCounts says what a report or resync changed.
type FailureCounts struct {
	Added     int `json:"added"`     // new reports
	Refreshed int `json:"refreshed"` // reports already held, lease renewed
	Cleared   int `json:"cleared"`   // reports removed (up, or left out of a resync)
}

// purgeExpired deletes failures whose lease ran out.
func (s *Store) purgeExpired(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM reported_failure WHERE expires_at <= now()`)
	return err
}

// reportColumns splits reports into columns for unnest; On is "" for none.
func reportColumns(down []FailureReport) (cis, ons, refs []string) {
	cis, ons, refs = make([]string, len(down)), make([]string, len(down)), make([]string, len(down))
	for i, d := range down {
		cis[i], ons[i], refs[i] = d.CI, d.On, d.Ref
	}
	return cis, ons, refs
}

// upsertFailures holds each report for lease from now, counting new ones
// and refreshed ones.
func (s *Store) upsertFailures(ctx context.Context, source string, down []FailureReport, lease time.Duration, c *FailureCounts) error {
	if len(down) == 0 {
		return nil
	}
	cis, ons, refs := reportColumns(down)
	rows, err := s.db.Query(ctx,
		`INSERT INTO reported_failure (source, ci_id, on_ci, ref, expires_at)
		 SELECT DISTINCT $1, c, NULLIF(o, '')::uuid, r, now() + $5::interval
		   FROM unnest($2::uuid[], $3::text[], $4::text[]) AS u(c, o, r)
		 ON CONFLICT (source, ci_id, on_ci, ref) DO UPDATE
		    SET refreshed_at = now(), expires_at = EXCLUDED.expires_at
		 RETURNING xmax = 0`,
		source, cis, ons, refs, lease)
	if err != nil {
		return err
	}
	inserted, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return err
	}
	for _, in := range inserted {
		if in {
			c.Added++
		} else {
			c.Refreshed++
		}
	}
	return nil
}

// ReportFailures records down reports for source and removes cleared ones,
// in one transaction. Expired failures of every source are purged first.
func (s *Store) ReportFailures(ctx context.Context, source string, down []FailureReport, up []FailureClear, lease time.Duration) (FailureCounts, error) {
	var c FailureCounts
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.purgeExpired(ctx); err != nil {
			return err
		}
		for _, u := range up {
			tag, err := tx.db.Exec(ctx,
				`DELETE FROM reported_failure
				  WHERE source = $1
				    AND ($2 = '' OR ci_id = $2::uuid)
				    AND ($3 = '' OR ref = $3)
				    AND ($4 = '' OR on_ci = $4::uuid)`, source, u.CI, u.Ref, u.On)
			if err != nil {
				return err
			}
			c.Cleared += int(tag.RowsAffected())
		}
		return tx.upsertFailures(ctx, source, down, lease, &c)
	})
	return c, err
}

// ResyncFailures replaces everything source reported with down: reports it
// left out are cleared, the others held (or refreshed) for lease.
func (s *Store) ResyncFailures(ctx context.Context, source string, down []FailureReport, lease time.Duration) (FailureCounts, error) {
	var c FailureCounts
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.purgeExpired(ctx); err != nil {
			return err
		}
		cis, ons, refs := reportColumns(down)
		tag, err := tx.db.Exec(ctx,
			`DELETE FROM reported_failure f
			  WHERE f.source = $1
			    AND NOT EXISTS (SELECT 1 FROM unnest($2::uuid[], $3::text[], $4::text[]) AS u(c, o, r)
			                     WHERE u.c = f.ci_id AND u.r = f.ref
			                       AND NULLIF(u.o, '')::uuid IS NOT DISTINCT FROM f.on_ci)`, source, cis, ons, refs)
		if err != nil {
			return err
		}
		c.Cleared = int(tag.RowsAffected())
		return tx.upsertFailures(ctx, source, down, lease, &c)
	})
	return c, err
}

// RecentFailureReports counts the reports source made first within the
// last window that are still held: how fast its problems are opening.
func (s *Store) RecentFailureReports(ctx context.Context, source string, window time.Duration) (int, error) {
	var n int
	err := s.db.QueryRow(ctx,
		`SELECT count(*) FROM reported_failure
		  WHERE source = $1 AND reported_at > now() - $2::interval AND expires_at > now()`,
		source, window).Scan(&n)
	return n, err
}

// ListFailures lists the failures held (unexpired), of one source or all
// ("" ), oldest report first.
func (s *Store) ListFailures(ctx context.Context, source string) ([]HeldFailure, error) {
	return s.heldFailures(ctx, source)
}

// heldFailures lists unexpired failures, of source ("" for all), oldest
// report first. Those of a retired CI, or on one, are left out.
func (s *Store) heldFailures(ctx context.Context, source string) ([]HeldFailure, error) {
	rows, err := s.db.Query(ctx,
		`SELECT f.source, f.ref, c.id::text, c.type, c.name, c.status, c.owner,
		        o.id::text, coalesce(o.type, ''), coalesce(o.name, ''), coalesce(o.status, ''), coalesce(o.owner, ''),
		        f.reported_at, f.refreshed_at, f.expires_at
		   FROM reported_failure f
		   JOIN ci c ON c.id = f.ci_id
		   LEFT JOIN ci o ON o.id = f.on_ci
		  WHERE f.expires_at > now() AND c.status <> 'retired'
		    AND (o.id IS NULL OR o.status <> 'retired')
		    AND ($1 = '' OR f.source = $1)
		  ORDER BY f.reported_at, f.source, c.name, o.name, f.ref`, source)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HeldFailure, error) {
		var h HeldFailure
		var onID *string
		var on impact.CI
		err := r.Scan(&h.Source, &h.Ref, &h.CI.ID, &h.CI.Type, &h.CI.Name, &h.CI.Status, &h.CI.Owner,
			&onID, &on.Type, &on.Name, &on.Status, &on.Owner,
			&h.ReportedAt, &h.RefreshedAt, &h.ExpiresAt)
		if onID != nil {
			on.ID = *onID
			h.On = &on
		}
		return h, err
	})
}
