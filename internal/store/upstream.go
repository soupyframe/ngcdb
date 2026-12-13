// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"fmt"

	"github.com/soupyframe/ngcdb/internal/graph"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// DefaultUpstreamDepth is how far Upstream looks by default: a service, its
// applications, their VMs, and the servers those run on.
const DefaultUpstreamDepth = 4

// UpstreamResult is the body of GET /api/cis/{id}/upstream.
type UpstreamResult struct {
	Start GraphCI    `json:"start"`
	CIs   []NearbyCI `json:"cis"`
}

// Upstream lists what a CI is built from: every CI whose failure reaches it
// by the impact rules (graph.Around's causes, without its plain
// neighbours), to q.Depth hops, by depth then id, each with the CI it was
// reached from. A whole component picked for a change request offers these
// as its parts. CIs of x-ngcdb-detail types (ports) are left out unless
// q.Details; the walk still passes through them. Retired CIs are never
// reached. A start that does not exist is ErrNotFound.
func (s *Store) Upstream(ctx context.Context, id string, q GraphQuery) (UpstreamResult, error) {
	if !uuidRE.MatchString(id) {
		return UpstreamResult{}, ErrNotFound
	}
	if q.Depth == 0 {
		q.Depth = DefaultUpstreamDepth
	}
	out := UpstreamResult{CIs: []NearbyCI{}}
	err := s.readSnapshot(ctx, func(tx *Store) error {
		start, err := tx.graphCIs(ctx, []string{id})
		if err != nil {
			return err
		}
		c, ok := start[id]
		if !ok {
			return fmt.Errorf("ci %s: %w", id, ErrNotFound)
		}
		out.Start = c
		near, err := graph.Around(ctx, tx, []string{id}, q.Filter, q.Depth, false)
		if err != nil {
			return err
		}
		var ids []string
		for _, n := range near {
			if n.Upstream {
				ids = append(ids, n.CI)
			}
		}
		cis, err := tx.graphCIs(ctx, ids)
		if err != nil {
			return err
		}
		detail := map[string]bool{}
		if !q.Details {
			if detail, err = tx.typesWithKeyword(ctx, schema.KeywordDetail); err != nil {
				return err
			}
		}
		for _, n := range near {
			ci, ok := cis[n.CI]
			if !n.Upstream || !ok || detail[ci.Type] {
				continue
			}
			via := n.Via
			out.CIs = append(out.CIs, NearbyCI{CI: ci, Depth: n.Depth, Upstream: true, Via: &via})
		}
		return nil
	})
	return out, err
}
