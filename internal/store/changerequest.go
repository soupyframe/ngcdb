// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/soupyframe/ngcdb/internal/schema"
)

// Change requests: a record of work on production and why, the
// CIs it touches with the outage each expects, and its lifecycle. Not an
// ITSM workflow: only a CR whose risk or impact is high waits for the
// requester's manager to approve it; others are pre-approved when
// submitted. Edits never change the status, which
// moves only through TransitionChangeRequest. Never deleted; every write is
// in change_log (entity change_request), its ci_ids the CIs touched before
// and after.

// EntityChangeRequest is the change_log entity of change requests.
const EntityChangeRequest = "change_request"

// Change request statuses.
const (
	CRDraft      = "draft"
	CRSubmitted  = "submitted"
	CRApproved   = "approved"
	CRRejected   = "rejected"
	CRInProgress = "in_progress"
	CRSucceeded  = "succeeded"
	CRFailed     = "failed"
	CRCancelled  = "cancelled"
)

// ChangeRequestStatuses lists the statuses in lifecycle order.
var ChangeRequestStatuses = []string{CRDraft, CRSubmitted, CRApproved, CRRejected, CRInProgress, CRSucceeded, CRFailed, CRCancelled}

// ChangeRequestActive are the statuses of a change that is going to
// happen or is happening: what a CI's page lists and what conflicts.
var ChangeRequestActive = []string{CRSubmitted, CRApproved, CRInProgress}

// crTransitions are the moves each status allows. Back to draft withdraws
// a submitted CR, or reworks a rejected one, and clears the decision.
var crTransitions = map[string][]string{
	CRDraft:      {CRSubmitted, CRCancelled},
	CRSubmitted:  {CRApproved, CRRejected, CRDraft, CRCancelled},
	CRApproved:   {CRInProgress, CRCancelled},
	CRRejected:   {CRDraft, CRCancelled},
	CRInProgress: {CRSucceeded, CRFailed},
}

// CRLevels are the values of risk and impact.
var CRLevels = []string{"low", "medium", "high"}

// CROutages are what a change expects of each CI it touches.
var CROutages = []string{"none", "degraded", "outage"}

// SystemActor writes what ngcdb decides by itself, such as a pre-approval.
const SystemActor = "system"

// CRCI is a CI a change request touches, as written.
type CRCI struct {
	CIID   string `json:"ci_id"`
	Outage string `json:"outage"`
	// Via is the component it was picked as part of: another CI on the
	// same change request. Empty when picked on its own.
	Via string `json:"via,omitempty"`
}

// ChangeRequestCI is a CI a change request touches, named.
type ChangeRequestCI struct {
	CIID   string `json:"ci_id"`
	Outage string `json:"outage"`
	Via    string `json:"via,omitempty"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// CRConflict is another active change request with a CI in common and a
// planned window that overlaps.
type CRConflict struct {
	ID           string    `json:"id"`
	Ref          string    `json:"ref"`
	Title        string    `json:"title"`
	Status       string    `json:"status"`
	PlannedStart time.Time `json:"planned_start"`
	PlannedEnd   time.Time `json:"planned_end"`
	CIIDs        []string  `json:"ci_ids"` // the CIs in common
}

// ChangeRequest is one change request. Ref ("CR-000123") is how people
// name it; ID is the API's key.
type ChangeRequest struct {
	ID           string            `json:"id"`
	Ref          string            `json:"ref"`
	Title        string            `json:"title"`
	Status       string            `json:"status"`
	Description  string            `json:"description"`
	Requester    string            `json:"requester"`
	Implementer  string            `json:"implementer"`
	Manager      string            `json:"manager"`
	Risk         string            `json:"risk"`
	Impact       string            `json:"impact"`
	BackoutPlan  string            `json:"backout_plan"`
	PlannedStart *time.Time        `json:"planned_start"`
	PlannedEnd   *time.Time        `json:"planned_end"`
	DecidedBy    string            `json:"decided_by"`
	DecidedAt    *time.Time        `json:"decided_at"`
	DecisionNote string            `json:"decision_note"`
	StartedAt    *time.Time        `json:"started_at"`
	EndedAt      *time.Time        `json:"ended_at"`
	Outcome      string            `json:"outcome"`
	CIs          []ChangeRequestCI `json:"cis"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`

	// Derived: whether its risk or impact is high, and whether ngcdb
	// approved it by itself.
	NeedsApproval bool `json:"needs_approval"`
	PreApproved   bool `json:"pre_approved"`
	// Only on a single change request (GetChangeRequest).
	Conflicts []CRConflict `json:"conflicts,omitempty"`
}

// ChangeRequestInput creates a change request (title required) or patches
// one (nil fields are left alone; CIs replaces the whole list; a planned
// time of "" clears it). The status is not here: see
// TransitionChangeRequest.
type ChangeRequestInput struct {
	Title        *string `json:"title"`
	Description  *string `json:"description"`
	Requester    *string `json:"requester"`
	Implementer  *string `json:"implementer"`
	Manager      *string `json:"manager"`
	Risk         *string `json:"risk"`
	Impact       *string `json:"impact"`
	BackoutPlan  *string `json:"backout_plan"`
	PlannedStart *string `json:"planned_start"`
	PlannedEnd   *string `json:"planned_end"`
	Outcome      *string `json:"outcome"`
	CIs          *[]CRCI `json:"cis"`
}

// CRTransition moves a change request to another status. Note is the
// decision's reason (approved, rejected) or the outcome (succeeded,
// failed, cancelled); a failure needs one.
type CRTransition struct {
	To   string `json:"to"`
	Note string `json:"note"`
}

// ChangeRequestFilter narrows ListChangeRequests; zero values mean no
// filter.
type ChangeRequestFilter struct {
	Statuses []string
	CIID     string    // touches this CI
	Query    string    // in the ref, a text field or a person, ignoring case
	From, To time.Time // planned window overlaps [From, To)
	Limit    int       // default 200, at most 1000
}

func changeRequestRef(n int64) string { return fmt.Sprintf("CR-%06d", n) }

func (c *ChangeRequest) derive() {
	c.NeedsApproval = c.Risk == "high" || c.Impact == "high"
	c.PreApproved = c.DecidedBy == SystemActor && c.DecidedAt != nil
}

func (c ChangeRequest) crcis() []CRCI {
	out := make([]CRCI, len(c.CIs))
	for i, x := range c.CIs {
		out[i] = CRCI{x.CIID, x.Outage, x.Via}
	}
	slices.SortFunc(out, func(a, b CRCI) int { return strings.Compare(a.CIID, b.CIID) })
	return out
}

func (c ChangeRequest) ciIDs() []string {
	out := make([]string, len(c.CIs))
	for i, x := range c.CIs {
		out[i] = x.CIID
	}
	slices.Sort(out)
	return out
}

func (c ChangeRequest) fields() []field {
	return []field{{"title", c.Title}, {"status", c.Status}, {"description", c.Description}, {"requester", c.Requester},
		{"implementer", c.Implementer}, {"manager", c.Manager}, {"risk", c.Risk}, {"impact", c.Impact},
		{"backout_plan", c.BackoutPlan}, {"planned_start", c.PlannedStart}, {"planned_end", c.PlannedEnd},
		{"decided_by", c.DecidedBy}, {"decided_at", c.DecidedAt}, {"decision_note", c.DecisionNote},
		{"started_at", c.StartedAt}, {"ended_at", c.EndedAt}, {"outcome", c.Outcome}, {"cis", c.crcis()}}
}

const changeRequestCols = `id, number, title, status, description, requester, implementer, manager, risk, impact, backout_plan,
	planned_start, planned_end, decided_by, decided_at, decision_note, started_at, ended_at, outcome, created_at, updated_at`

// utc keeps times in UTC to the microsecond, as PostgreSQL stores them, so
// a value read back diffs equal to the one written.
func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC().Truncate(time.Microsecond)
	return &u
}

func scanChangeRequest(row pgx.Row) (ChangeRequest, error) {
	var c ChangeRequest
	var n int64
	err := row.Scan(&c.ID, &n, &c.Title, &c.Status, &c.Description, &c.Requester, &c.Implementer, &c.Manager, &c.Risk,
		&c.Impact, &c.BackoutPlan, &c.PlannedStart, &c.PlannedEnd, &c.DecidedBy, &c.DecidedAt, &c.DecisionNote,
		&c.StartedAt, &c.EndedAt, &c.Outcome, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	c.Ref = changeRequestRef(n)
	c.PlannedStart, c.PlannedEnd, c.DecidedAt = utc(c.PlannedStart), utc(c.PlannedEnd), utc(c.DecidedAt)
	c.StartedAt, c.EndedAt = utc(c.StartedAt), utc(c.EndedAt)
	c.CIs = []ChangeRequestCI{}
	c.derive()
	return c, err
}

// parsePlanned reads a planned time: RFC 3339 or a date; "" clears it.
func parsePlanned(what string, s *string, dst **time.Time, p *schema.Problems) {
	if s == nil {
		return
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		*dst = nil
		return
	}
	t, ok := parseTime(v)
	if !ok {
		*p = append(*p, fmt.Sprintf("%s: %q is not a time (RFC 3339, for example 2026-12-01T22:00:00Z)", what, v))
		return
	}
	*dst = utc(&t)
}

// applyChangeRequest lays in over c and checks the result. CIs must exist
// (any status) and appear once; the list is kept in id order, so the same
// set never shows as a change.
func (s *Store) applyChangeRequest(ctx context.Context, c *ChangeRequest, in ChangeRequestInput) error {
	set(&c.Title, in.Title)
	set(&c.Description, in.Description)
	set(&c.Requester, in.Requester)
	set(&c.Implementer, in.Implementer)
	set(&c.Manager, in.Manager)
	set(&c.Risk, in.Risk)
	set(&c.Impact, in.Impact)
	set(&c.BackoutPlan, in.BackoutPlan)
	set(&c.Outcome, in.Outcome)
	c.Title = strings.TrimSpace(c.Title)
	c.Requester = strings.TrimSpace(c.Requester)
	c.Implementer = strings.TrimSpace(c.Implementer)
	c.Manager = strings.TrimSpace(c.Manager)
	var p schema.Problems
	if c.Title == "" {
		p = append(p, "title is required")
	}
	if !slices.Contains(CRLevels, c.Risk) {
		p = append(p, fmt.Sprintf("risk must be one of %v", CRLevels))
	}
	if !slices.Contains(CRLevels, c.Impact) {
		p = append(p, fmt.Sprintf("impact must be one of %v", CRLevels))
	}
	if c.Manager != "" && (strings.ContainsAny(c.Manager, " \t\n,;") || !strings.Contains(c.Manager[1:], "@")) {
		p = append(p, fmt.Sprintf("manager: %q is not an email address", c.Manager))
	}
	parsePlanned("planned_start", in.PlannedStart, &c.PlannedStart, &p)
	parsePlanned("planned_end", in.PlannedEnd, &c.PlannedEnd, &p)
	if c.PlannedStart != nil && c.PlannedEnd != nil && !c.PlannedEnd.After(*c.PlannedStart) {
		p = append(p, "planned_end must be after planned_start")
	}
	if in.CIs != nil {
		cis := make([]ChangeRequestCI, 0, len(*in.CIs))
		seen := map[string]bool{}
		for _, x := range *in.CIs {
			id := strings.ToLower(strings.TrimSpace(x.CIID))
			if !uuidRE.MatchString(id) {
				p = append(p, fmt.Sprintf("cis: %q is not a UUID", x.CIID))
				continue
			}
			if seen[id] {
				p = append(p, fmt.Sprintf("cis: CI %s is listed twice", id))
				continue
			}
			seen[id] = true
			if x.Outage == "" {
				x.Outage = "none"
			}
			if !slices.Contains(CROutages, x.Outage) {
				p = append(p, fmt.Sprintf("cis: outage of CI %s must be one of %v", id, CROutages))
			}
			cis = append(cis, ChangeRequestCI{CIID: id, Outage: x.Outage, Via: strings.ToLower(strings.TrimSpace(x.Via))})
		}
		for _, x := range cis {
			if x.Via != "" && (x.Via == x.CIID || !seen[x.Via]) {
				p = append(p, fmt.Sprintf("cis: CI %s is added through %q, which is not another CI on this change request", x.CIID, x.Via))
			}
		}
		slices.SortFunc(cis, func(a, b ChangeRequestCI) int { return strings.Compare(a.CIID, b.CIID) })
		if len(p) == 0 && len(cis) > 0 {
			ids := make([]string, len(cis))
			for i, x := range cis {
				ids[i] = x.CIID
			}
			rows, err := s.db.Query(ctx, `SELECT id::text FROM ci WHERE id = ANY ($1::uuid[])`, ids)
			if err != nil {
				return err
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, id := range ids {
				if !slices.Contains(found, id) {
					p = append(p, fmt.Sprintf("cis: CI %s does not exist", id))
				}
			}
		}
		c.CIs = cis
	}
	c.derive()
	if len(p) > 0 {
		return p
	}
	return nil
}

// actorPerson is the person or token behind an actor, without its prefix.
func actorPerson(a Actor) string {
	if h, ok := strings.CutPrefix(a.Name, UserActorPrefix); ok {
		return h
	}
	if h, ok := strings.CutPrefix(a.Name, TokenActorPrefix); ok {
		return h
	}
	return a.Name
}

// CreateChangeRequest creates a draft change request. The requester
// defaults to the person (or token) writing it.
func (s *Store) CreateChangeRequest(ctx context.Context, a Actor, in ChangeRequestInput) (ChangeRequest, error) {
	c := ChangeRequest{Status: CRDraft, Risk: "low", Impact: "low", CIs: []ChangeRequestCI{}}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.applyChangeRequest(ctx, &c, in); err != nil {
			return err
		}
		if c.Requester == "" {
			c.Requester = actorPerson(a)
		}
		cis := c.CIs
		var err error
		c, err = scanChangeRequest(tx.db.QueryRow(ctx,
			`INSERT INTO change_request (title, description, requester, implementer, manager, risk, impact, backout_plan,
			                             planned_start, planned_end, outcome)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING `+changeRequestCols,
			c.Title, c.Description, c.Requester, c.Implementer, c.Manager, c.Risk, c.Impact, c.BackoutPlan,
			c.PlannedStart, c.PlannedEnd, c.Outcome))
		if err != nil {
			return mapPgError(err)
		}
		c.CIs = cis
		if err := tx.writeChangeRequestCIs(ctx, c.ID, cis); err != nil {
			return err
		}
		diff := append([]FieldDiff{{Field: "ref", New: jsonValue(c.Ref)}}, recordDiff(nil, c.fields())...)
		return tx.logChange(ctx, a, EntityChangeRequest, c.ID, OpCreate, c.ciIDs(), diff)
	})
	if err != nil {
		return ChangeRequest{}, err
	}
	return s.GetChangeRequest(ctx, c.ID)
}

func (s *Store) writeChangeRequestCIs(ctx context.Context, id string, cis []ChangeRequestCI) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM change_request_ci WHERE change_request_id = $1`, id); err != nil {
		return err
	}
	if len(cis) == 0 {
		return nil
	}
	ids, outages, vias := make([]string, len(cis)), make([]string, len(cis)), make([]*string, len(cis))
	for i, x := range cis {
		ids[i], outages[i] = x.CIID, x.Outage
		if x.Via != "" {
			vias[i] = &x.Via
		}
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO change_request_ci (change_request_id, ci_id, outage, via_ci)
		 SELECT $1, unnest($2::uuid[]), unnest($3::text[]), unnest($4::uuid[])`, id, ids, outages, vias)
	return mapPgError(err)
}

// GetChangeRequest returns one change request with its conflicts.
func (s *Store) GetChangeRequest(ctx context.Context, id string) (ChangeRequest, error) {
	if !uuidRE.MatchString(id) {
		return ChangeRequest{}, ErrNotFound
	}
	c, err := scanChangeRequest(s.db.QueryRow(ctx, `SELECT `+changeRequestCols+` FROM change_request WHERE id = $1`, id))
	if err != nil {
		return c, err
	}
	if err := s.nameChangeRequestCIs(ctx, []*ChangeRequest{&c}); err != nil {
		return c, err
	}
	if c.PlannedStart != nil && c.PlannedEnd != nil && len(c.CIs) > 0 &&
		!slices.Contains([]string{CRRejected, CRSucceeded, CRFailed, CRCancelled}, c.Status) {
		c.Conflicts, err = s.ChangeRequestConflicts(ctx, c.ID, c.ciIDs(), *c.PlannedStart, *c.PlannedEnd)
	}
	return c, err
}

// ChangeRequestConflicts lists the active change requests other than
// exclude (an id, or "") touching any of ciIDs in a planned window that
// overlaps [start, end), earliest first, each with the CIs in common.
func (s *Store) ChangeRequestConflicts(ctx context.Context, exclude string, ciIDs []string, start, end time.Time) ([]CRConflict, error) {
	var ex *string
	if exclude != "" {
		if !uuidRE.MatchString(exclude) {
			return nil, schema.Problems{fmt.Sprintf("exclude %q is not a UUID", exclude)}
		}
		ex = &exclude
	}
	for _, id := range ciIDs {
		if !uuidRE.MatchString(id) {
			return nil, schema.Problems{fmt.Sprintf("ci %q is not a UUID", id)}
		}
	}
	if !end.After(start) {
		return nil, schema.Problems{"end must be after start"}
	}
	rows, err := s.db.Query(ctx,
		`SELECT cr.id::text, cr.number, cr.title, cr.status, cr.planned_start, cr.planned_end,
		        array_agg(c.ci_id::text ORDER BY c.ci_id)
		   FROM change_request cr JOIN change_request_ci c ON c.change_request_id = cr.id
		  WHERE cr.status = ANY ($1) AND c.ci_id = ANY ($2::uuid[]) AND ($3::uuid IS NULL OR cr.id <> $3)
		    AND cr.planned_start < $5 AND cr.planned_end > $4
		  GROUP BY cr.id ORDER BY cr.planned_start, cr.number`,
		ChangeRequestActive, ciIDs, ex, start, end)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(r pgx.Row) (CRConflict, error) {
		var c CRConflict
		var n int64
		err := r.Scan(&c.ID, &n, &c.Title, &c.Status, &c.PlannedStart, &c.PlannedEnd, &c.CIIDs)
		c.Ref = changeRequestRef(n)
		c.PlannedStart, c.PlannedEnd = c.PlannedStart.UTC(), c.PlannedEnd.UTC()
		return c, err
	})
}

// ListChangeRequests returns change requests, newest first.
func (s *Store) ListChangeRequests(ctx context.Context, f ChangeRequestFilter) ([]ChangeRequest, error) {
	for _, st := range f.Statuses {
		if !slices.Contains(ChangeRequestStatuses, st) {
			return nil, schema.Problems{fmt.Sprintf("status must be one of %v", ChangeRequestStatuses)}
		}
	}
	if f.CIID != "" && !uuidRE.MatchString(f.CIID) {
		return nil, schema.Problems{fmt.Sprintf("ci %q is not a UUID", f.CIID)}
	}
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 200
	}
	var ci *string
	if f.CIID != "" {
		ci = &f.CIID
	}
	var from, to *time.Time
	if !f.From.IsZero() {
		from = &f.From
	}
	if !f.To.IsZero() {
		to = &f.To
	}
	if f.Statuses == nil {
		f.Statuses = []string{}
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+changeRequestCols+` FROM change_request cr
		  WHERE (cardinality($1::text[]) = 0 OR status = ANY ($1))
		    AND ($2::uuid IS NULL OR EXISTS (SELECT 1 FROM change_request_ci c WHERE c.change_request_id = cr.id AND c.ci_id = $2))
		    AND ($3 = '' OR concat_ws(chr(10), 'CR-' || lpad(number::text, 6, '0'), title, description, requester, implementer,
		                              manager, backout_plan, decision_note, outcome) ILIKE '%' || $3 || '%')
		    AND ($4::timestamptz IS NULL OR planned_end > $4)
		    AND ($5::timestamptz IS NULL OR planned_start < $5)
		  ORDER BY number DESC LIMIT $6`,
		f.Statuses, ci, likeEscape(strings.TrimSpace(f.Query)), from, to, f.Limit)
	if err != nil {
		return nil, err
	}
	out, err := collect(rows, scanChangeRequest)
	if err != nil {
		return nil, err
	}
	ptrs := make([]*ChangeRequest, len(out))
	for i := range out {
		ptrs[i] = &out[i]
	}
	return out, s.nameChangeRequestCIs(ctx, ptrs)
}

// lockChangeRequest reads a change request for update, with its CIs.
func (s *Store) lockChangeRequest(ctx context.Context, id string) (ChangeRequest, error) {
	if !uuidRE.MatchString(id) {
		return ChangeRequest{}, ErrNotFound
	}
	c, err := scanChangeRequest(s.db.QueryRow(ctx, `SELECT `+changeRequestCols+` FROM change_request WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return c, err
	}
	return c, s.nameChangeRequestCIs(ctx, []*ChangeRequest{&c})
}

// saveChangeRequest writes c over old and logs the diff; nothing if
// nothing changed.
func (s *Store) saveChangeRequest(ctx context.Context, a Actor, old, c ChangeRequest) error {
	diff := recordDiff(old.fields(), c.fields())
	if len(diff) == 0 {
		return nil
	}
	if _, err := s.db.Exec(ctx,
		`UPDATE change_request SET title = $2, status = $3, description = $4, requester = $5, implementer = $6, manager = $7,
		        risk = $8, impact = $9, backout_plan = $10, planned_start = $11, planned_end = $12, decided_by = $13,
		        decided_at = $14, decision_note = $15, started_at = $16, ended_at = $17, outcome = $18, updated_at = now()
		  WHERE id = $1`,
		c.ID, c.Title, c.Status, c.Description, c.Requester, c.Implementer, c.Manager, c.Risk, c.Impact, c.BackoutPlan,
		c.PlannedStart, c.PlannedEnd, c.DecidedBy, c.DecidedAt, c.DecisionNote, c.StartedAt, c.EndedAt, c.Outcome); err != nil {
		return mapPgError(err)
	}
	if !slices.Equal(old.crcis(), c.crcis()) {
		if err := s.writeChangeRequestCIs(ctx, c.ID, c.CIs); err != nil {
			return err
		}
	}
	touched := slices.Concat(old.ciIDs(), c.ciIDs())
	slices.Sort(touched)
	return s.logChange(ctx, a, EntityChangeRequest, c.ID, OpUpdate, slices.Compact(touched), diff)
}

// UpdateChangeRequest patches a change request in any status. An approved
// one stays approved: change_log shows what changed
// after approval.
func (s *Store) UpdateChangeRequest(ctx context.Context, a Actor, id string, in ChangeRequestInput) (ChangeRequest, error) {
	err := s.InTx(ctx, func(tx *Store) error {
		old, err := tx.lockChangeRequest(ctx, id)
		if err != nil {
			return err
		}
		c := old
		c.CIs = slices.Clone(old.CIs)
		if err := tx.applyChangeRequest(ctx, &c, in); err != nil {
			return err
		}
		return tx.saveChangeRequest(ctx, a, old, c)
	})
	if err != nil {
		return ChangeRequest{}, err
	}
	return s.GetChangeRequest(ctx, id)
}

// TransitionChangeRequest moves a change request along its lifecycle.
// Submitting needs a planned window and at least one CI, and a manager if
// it needs approval; one that doesn't is approved at once by SystemActor
// (pre-approved, its own change_log row). Approving or rejecting records
// who and when; starting and ending record the time.
func (s *Store) TransitionChangeRequest(ctx context.Context, a Actor, id string, t CRTransition) (ChangeRequest, error) {
	err := s.InTx(ctx, func(tx *Store) error {
		old, err := tx.lockChangeRequest(ctx, id)
		if err != nil {
			return err
		}
		if !slices.Contains(ChangeRequestStatuses, t.To) {
			return schema.Problems{fmt.Sprintf("to must be one of %v", ChangeRequestStatuses)}
		}
		if !slices.Contains(crTransitions[old.Status], t.To) {
			allowed := crTransitions[old.Status]
			if len(allowed) == 0 {
				return conflictf("%s is %s, which is final", old.Ref, old.Status)
			}
			return conflictf("%s is %s: it can go to %s, not %s", old.Ref, old.Status, strings.Join(allowed, ", "), t.To)
		}
		note := strings.TrimSpace(t.Note)
		now := time.Now()
		c := old
		c.Status = t.To
		switch t.To {
		case CRSubmitted:
			var p schema.Problems
			if c.PlannedStart == nil || c.PlannedEnd == nil {
				p = append(p, "planned_start and planned_end are needed to submit")
			}
			if len(c.CIs) == 0 {
				p = append(p, "cis: name at least one CI the change touches to submit")
			}
			if c.NeedsApproval && c.Manager == "" {
				p = append(p, "manager: a high risk or high impact change needs the manager's email to submit")
			}
			if len(p) > 0 {
				return p
			}
		case CRApproved, CRRejected:
			c.DecidedBy, c.DecidedAt, c.DecisionNote = a.Name, utc(&now), note
		case CRDraft:
			c.DecidedBy, c.DecidedAt, c.DecisionNote = "", nil, ""
		case CRInProgress:
			c.StartedAt = utc(&now)
		case CRFailed:
			if note == "" {
				return schema.Problems{"note: say what went wrong"}
			}
			fallthrough
		case CRSucceeded, CRCancelled:
			c.EndedAt = utc(&now)
			if note != "" {
				c.Outcome = note
			}
		}
		if err := tx.saveChangeRequest(ctx, a, old, c); err != nil {
			return err
		}
		if t.To != CRSubmitted || c.NeedsApproval {
			return nil
		}
		pre := c
		pre.Status = CRApproved
		pre.DecidedBy, pre.DecidedAt = SystemActor, utc(&now)
		pre.DecisionNote = "Pre-approved: risk and impact are below high."
		return tx.saveChangeRequest(ctx, Actor{Name: SystemActor, Source: a.Source}, c, pre)
	})
	if err != nil {
		return ChangeRequest{}, err
	}
	return s.GetChangeRequest(ctx, id)
}

// nameChangeRequestCIs fills in each change request's CIs (type, name,
// status, outage), in name order, with one query.
func (s *Store) nameChangeRequestCIs(ctx context.Context, crs []*ChangeRequest) error {
	if len(crs) == 0 {
		return nil
	}
	ids := make([]string, len(crs))
	byID := map[string]*ChangeRequest{}
	for i, c := range crs {
		ids[i] = c.ID
		byID[c.ID] = c
		c.CIs = []ChangeRequestCI{}
	}
	rows, err := s.db.Query(ctx,
		`SELECT x.change_request_id::text, x.ci_id::text, x.outage, coalesce(x.via_ci::text, ''), c.type, c.name, c.status
		   FROM change_request_ci x JOIN ci c ON c.id = x.ci_id
		  WHERE x.change_request_id = ANY ($1::uuid[])
		  ORDER BY lower(c.name), c.type, c.id`, ids)
	if err != nil {
		return err
	}
	_, err = collect(rows, func(r pgx.Row) (struct{}, error) {
		var crID string
		var x ChangeRequestCI
		if err := r.Scan(&crID, &x.CIID, &x.Outage, &x.Via, &x.Type, &x.Name, &x.Status); err != nil {
			return struct{}{}, err
		}
		byID[crID].CIs = append(byID[crID].CIs, x)
		return struct{}{}, nil
	})
	return err
}
