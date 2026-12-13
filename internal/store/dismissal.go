// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Dismissals: what a person told a review queue to stop proposing. A row
// per (queue, key), the key being the queue's own (QueuePlacement's is a
// proposal's key). Taken back by deleting it; every write is in change_log
// (entity dismissal), with the CI it is about, so the CI's history shows
// it.

// EntityDismissal is the change_log entity of dismissals.
const EntityDismissal = "dismissal"

// QueuePlacement is the queue of placement proposals (a host's service no
// component claims).
const QueuePlacement = "placement"

// QueueDependency is the queue of undeclared dependencies (a pair a
// relationship type's roll-up rules find with no intended edge). Its key is
// DependencyKey's.
const QueueDependency = "dependency"

// DependencyKey is a pair's key in QueueDependency:
// <relationship type>/<from CI id>/<to CI id>.
func DependencyKey(relationship, from, to string) string {
	return relationship + "/" + from + "/" + to
}

func checkDependencyKey(key string) []string {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || !schema.NamePattern.MatchString(parts[0]) || !uuidRE.MatchString(parts[1]) || !uuidRE.MatchString(parts[2]) {
		return []string{"key must be <relationship type>/<from CI id>/<to CI id>"}
	}
	return nil
}

// Dismissal is one dismissed proposal.
type Dismissal struct {
	ID        string    `json:"id"`
	Queue     string    `json:"queue"`
	Key       string    `json:"key"`
	Note      string    `json:"note"`
	CIID      *string   `json:"ci_id"`
	Actor     string    `json:"actor"`
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
}

// NewDismissal is the body of a dismissal.
type NewDismissal struct {
	Queue string  `json:"queue"`
	Key   string  `json:"key"`
	Note  string  `json:"note"`
	CIID  *string `json:"ci_id"`
}

const dismissalCols = `id, queue, key, note, ci_id::text, actor, source, created_at`

func scanDismissal(row pgx.Row) (Dismissal, error) {
	var d Dismissal
	err := row.Scan(&d.ID, &d.Queue, &d.Key, &d.Note, &d.CIID, &d.Actor, &d.Source, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (d Dismissal) fields() []field {
	var ci any
	if d.CIID != nil {
		ci = *d.CIID
	}
	return []field{{"queue", d.Queue}, {"key", d.Key}, {"note", d.Note}, {"ci_id", ci}}
}

func (d Dismissal) ciIDs() []string {
	if d.CIID == nil {
		return nil
	}
	return []string{*d.CIID}
}

// Dismiss records a dismissal. Dismissing what is already dismissed
// returns the existing row (created false) and writes nothing.
func (s *Store) Dismiss(ctx context.Context, a Actor, in NewDismissal) (Dismissal, bool, error) {
	in.Key = strings.TrimSpace(in.Key)
	in.Note = strings.TrimSpace(in.Note)
	var p schema.Problems
	if !schema.NamePattern.MatchString(in.Queue) {
		p = append(p, fmt.Sprintf("queue must match %s", schema.NamePattern))
	}
	if in.Key == "" || len(in.Key) > 1024 {
		p = append(p, "key is required, at most 1024 bytes")
	}
	if in.Queue == QueuePlacement && in.Key != "" {
		// Its keys are names in lower case, so a pattern matches ignoring case.
		in.Key = strings.ToLower(in.Key)
		p = append(p, checkPlacementKey(in.Key)...)
	}
	if in.Queue == QueueDependency && in.Key != "" {
		in.Key = strings.ToLower(in.Key)
		p = append(p, checkDependencyKey(in.Key)...)
	}
	if in.CIID != nil {
		id := strings.ToLower(strings.TrimSpace(*in.CIID))
		if !uuidRE.MatchString(id) {
			p = append(p, fmt.Sprintf("ci_id: %q is not a UUID", *in.CIID))
		}
		in.CIID = &id
	}
	if len(p) > 0 {
		return Dismissal{}, false, p
	}
	var d Dismissal
	created := false
	err := s.InTx(ctx, func(tx *Store) error {
		if in.CIID != nil {
			var n int
			if err := tx.db.QueryRow(ctx, `SELECT count(*) FROM ci WHERE id = $1`, *in.CIID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return schema.Problems{fmt.Sprintf("ci_id: CI %s does not exist", *in.CIID)}
			}
		}
		var err error
		d, err = scanDismissal(tx.db.QueryRow(ctx,
			`INSERT INTO dismissal (queue, key, note, ci_id, actor, source) VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (queue, key) DO NOTHING RETURNING `+dismissalCols,
			in.Queue, in.Key, in.Note, in.CIID, a.Name, a.Source))
		if errors.Is(err, ErrNotFound) { // already dismissed
			d, err = scanDismissal(tx.db.QueryRow(ctx, `SELECT `+dismissalCols+` FROM dismissal WHERE queue = $1 AND key = $2`, in.Queue, in.Key))
			return err
		}
		if err != nil {
			return mapPgError(err)
		}
		created = true
		return tx.logChange(ctx, a, EntityDismissal, d.ID, OpCreate, d.ciIDs(), recordDiff(nil, d.fields()))
	})
	return d, created, err
}

// ListDismissals returns a queue's dismissals (every queue's if queue is
// empty), newest first.
func (s *Store) ListDismissals(ctx context.Context, queue string) ([]Dismissal, error) {
	rows, err := s.db.Query(ctx,
		`SELECT `+dismissalCols+` FROM dismissal WHERE ($1 = '' OR queue = $1) ORDER BY created_at DESC, id`, queue)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanDismissal)
}

// Undismiss deletes a dismissal, so its queue proposes the thing again.
// The change_log row keeps what it was.
func (s *Store) Undismiss(ctx context.Context, a Actor, id string) error {
	if !uuidRE.MatchString(id) {
		return ErrNotFound
	}
	return s.InTx(ctx, func(tx *Store) error {
		d, err := scanDismissal(tx.db.QueryRow(ctx, `DELETE FROM dismissal WHERE id = $1 RETURNING `+dismissalCols, id))
		if err != nil {
			return err
		}
		return tx.logChange(ctx, a, EntityDismissal, d.ID, OpDelete, d.ciIDs(), recordDiff(d.fields(), nil))
	})
}
