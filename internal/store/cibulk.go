// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// MaxBulkChanges caps one UpdateCIs call.
const MaxBulkChanges = 1000

// CIChange is one CI's part of a bulk edit: its fields (as PATCH
// /api/cis/{id}) and intended values to set (as POST
// /api/cis/{id}/attributes with kind intended).
type CIChange struct {
	ID string `json:"id"`
	CIPatch
	Intended map[string]json.RawMessage `json:"intended"`
}

// UpdateCIs applies changes to several CIs in one transaction: all of them
// or, if one fails, none. Each write is in change_log as a single edit
// would be, and a change that alters nothing writes nothing. It returns
// the CIs as they are afterwards, in the order given.
func (s *Store) UpdateCIs(ctx context.Context, a Actor, changes []CIChange) ([]CI, error) {
	if len(changes) == 0 {
		return nil, schema.Problems{"changes: at least one is needed"}
	}
	if len(changes) > MaxBulkChanges {
		return nil, schema.Problems{fmt.Sprintf("changes: at most %d at once", MaxBulkChanges)}
	}
	seen := map[string]bool{}
	for _, c := range changes {
		if !uuidRE.MatchString(c.ID) {
			return nil, schema.Problems{fmt.Sprintf("changes: %q is not a CI id", c.ID)}
		}
		if seen[c.ID] {
			return nil, schema.Problems{"changes: CI " + c.ID + " is listed twice"}
		}
		seen[c.ID] = true
	}
	out := make([]CI, 0, len(changes))
	err := s.InTx(ctx, func(tx *Store) error {
		// Lock in id order, as ingest does, so two bulk edits can't
		// deadlock on each other.
		ids := make([]string, 0, len(changes))
		for _, c := range changes {
			ids = append(ids, c.ID)
		}
		if err := tx.LockCIs(ctx, ids); err != nil {
			return err
		}
		for _, c := range changes {
			ci, err := tx.applyChange(ctx, a, c)
			if err != nil {
				return about(c.ID, ci.Name, err)
			}
			out = append(out, ci)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) applyChange(ctx context.Context, a Actor, c CIChange) (CI, error) {
	cur, err := s.GetCI(ctx, c.ID)
	if err != nil {
		return CI{}, err
	}
	if c.Name != nil || c.Status != nil || c.Owner != nil || c.Tags != nil {
		if _, err := s.UpdateCI(ctx, a, c.ID, c.CIPatch); err != nil {
			return cur, err
		}
	}
	if len(c.Intended) > 0 {
		if _, err := s.SetAttributes(ctx, a, c.ID, schema.Intended, c.Intended); err != nil {
			return cur, err
		}
	}
	return s.GetCI(ctx, c.ID)
}

// about names the CI an error is about, keeping its kind (problems stay
// a 422, a missing CI a 404, a conflict a 409).
func about(id, name string, err error) error {
	who := "CI " + id
	if name != "" {
		who = name
	}
	var p schema.Problems
	if errors.As(err, &p) {
		out := make(schema.Problems, len(p))
		for i, m := range p {
			out[i] = who + ": " + m
		}
		return out
	}
	return fmt.Errorf("%s: %w", who, err)
}
