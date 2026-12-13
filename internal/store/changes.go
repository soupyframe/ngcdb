// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/soupyframe/ngcdb/internal/graph"
)

// ChangesQuery selects the changes around some CIs.
type ChangesQuery struct {
	Graph GraphQuery // depth (default 3), kind, layer
	All   bool       // every CI within depth along any edge, not only causes
	Since time.Time
	Until time.Time // zero: no upper bound
	Limit int       // default 200, at most 1000
}

// DefaultChangesDepth is how far upstream ChangesAround looks by default.
const DefaultChangesDepth = 3

// NearbyCI is a CI whose changes ChangesAround includes. Depth 0 is a start
// CI. Upstream: its failure or change reaches a start CI by the impact
// rules; Via is how it was reached (the relationship read from it).
type NearbyCI struct {
	CI       GraphCI    `json:"ci"`
	Depth    int        `json:"depth"`
	Upstream bool       `json:"upstream"`
	Via      *graph.Via `json:"via,omitempty"`
}

// NearbyChange is a change_log row with the nearby CIs it touches.
type NearbyChange struct {
	Change
	Touches []string `json:"touches"`
}

// ChangesResult is the body of GET /api/changes.
type ChangesResult struct {
	Start     []GraphCI      `json:"start"`
	Since     time.Time      `json:"since"`
	Until     *time.Time     `json:"until,omitempty"`
	CIs       []NearbyCI     `json:"cis"`
	Changes   []NearbyChange `json:"changes"`
	Truncated bool           `json:"truncated"`
}

// ChangesAround lists the change_log entries in the time window that touch
// the start CIs or the CIs near them (graph.Around: what could have caused
// a problem seen there, and what runs on them), newest first, in one
// read-only snapshot. A start CI that does not exist is ErrNotFound.
func (s *Store) ChangesAround(ctx context.Context, starts []string, q ChangesQuery) (ChangesResult, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	if q.Graph.Depth == 0 {
		q.Graph.Depth = DefaultChangesDepth
	}
	out := ChangesResult{Since: q.Since, Start: []GraphCI{}, CIs: []NearbyCI{}, Changes: []NearbyChange{}}
	if !q.Until.IsZero() {
		out.Until = &q.Until
	}
	err := s.readSnapshot(ctx, func(tx *Store) error {
		cis, err := tx.graphCIs(ctx, starts)
		if err != nil {
			return err
		}
		var ids []string
		for _, id := range starts {
			c, ok := cis[id]
			if !ok {
				return fmt.Errorf("ci %s: %w", id, ErrNotFound)
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
				out.Start = append(out.Start, c)
				out.CIs = append(out.CIs, NearbyCI{CI: c})
			}
		}
		near, err := graph.Around(ctx, tx, ids, q.Graph.Filter, q.Graph.Depth, q.All)
		if err != nil {
			return err
		}
		more := make([]string, len(near))
		for i, n := range near {
			more[i] = n.CI
		}
		got, err := tx.graphCIs(ctx, more)
		if err != nil {
			return err
		}
		for _, n := range near {
			via := n.Via
			out.CIs = append(out.CIs, NearbyCI{CI: got[n.CI], Depth: n.Depth, Upstream: n.Upstream, Via: &via})
			ids = append(ids, n.CI)
		}

		var until any
		if !q.Until.IsZero() {
			until = q.Until
		}
		rows, err := tx.db.Query(ctx,
			`SELECT id, at, actor, source, entity, entity_id, op, ci_ids, diff
			   FROM change_log
			  WHERE ci_ids && $1::uuid[] AND at >= $2 AND ($3::timestamptz IS NULL OR at < $3)
			  ORDER BY id DESC LIMIT $4`, ids, q.Since, until, q.Limit+1)
		if err != nil {
			return err
		}
		changes, err := scanChanges(rows)
		if err != nil {
			return err
		}
		if len(changes) > q.Limit {
			changes, out.Truncated = changes[:q.Limit], true
		}
		for _, c := range changes {
			nc := NearbyChange{Change: c, Touches: []string{}}
			for _, id := range c.CIIDs {
				if slices.Contains(ids, id) && !slices.Contains(nc.Touches, id) {
					nc.Touches = append(nc.Touches, id)
				}
			}
			out.Changes = append(out.Changes, nc)
		}
		return nil
	})
	return out, err
}
