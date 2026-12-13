// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/impact"
	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/reconcile"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/telemetry"
)

// Reported failures: a monitoring system says what it sees down,
// and ngcdb holds it only so impact answers count it (the second node of a
// pair). No history, no change_log, no CI status.

// WithFailureLease sets how long a reported failure is held unless its
// source reports it again (store.DefaultFailureLease if d <= 0).
func WithFailureLease(d time.Duration) Option {
	return func(s *Server) { s.failureLease = d }
}

// WithFailureStorm sets how many new reports one source may make in a
// minute before POST /api/failures/{source} stops answering with the
// impact (n = 0 turns the guard off).
func WithFailureStorm(n int) Option {
	return func(s *Server) {
		if n <= 0 {
			n = -1
		}
		s.failureStorm = n
	}
}

// stormLimit is the reports per minute a source may make before its POSTs
// skip the impact answer; 0 means no limit.
func (s *Server) stormLimit() int {
	switch {
	case s.failureStorm == 0:
		return store.DefaultFailureStorm
	case s.failureStorm < 0:
		return 0
	}
	return s.failureStorm
}

func (s *Server) lease() time.Duration {
	if s.failureLease <= 0 {
		return store.DefaultFailureLease
	}
	return s.failureLease
}

func (s *Server) failureRoutes() {
	m := s.mux
	m.Handle("POST /api/failures/{source}", s.authorize(allowReport, s.postFailures))
	m.Handle("PUT /api/failures/{source}", s.authorize(allowReport, s.putFailures))
	m.Handle("GET /api/failures", s.authorize(allowReadOrReport, s.listFailures))
}

// allowReport lets write tokens report for any source, and a report token
// for its own.
func allowReport(tok store.Token, r *http.Request) string {
	if tok.HasScope(store.ScopeReport) && tok.Grant != nil {
		if src := r.PathValue("source"); src != tok.Grant.Source {
			return fmt.Sprintf("token may only report for source %q, not %q", tok.Grant.Source, src)
		}
		return ""
	}
	return allowReadWrite(tok, r)
}

// allowReadOrReport takes read tokens and report tokens (GET only).
func allowReadOrReport(tok store.Token, r *http.Request) string {
	if tok.HasScope(store.ScopeReport) && tok.Grant != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return ""
	}
	return allowReadWrite(tok, r)
}

// FailureEntry names one failed thing as the monitoring system knows it:
// a CI ID, or a name or address (with type and match), located as
// GET /api/impact locates a start; plus the NMS's own reference for the
// problem. In "up" a ref alone clears that problem whatever CI it named.
// With On, only the CI as it runs on that one is down: an application (by
// CI ID, or by name among those placed on the host) whose service stopped
// there. It counts as that member of its group.
type FailureEntry struct {
	Ref     string                     `json:"ref,omitempty"`
	CI      string                     `json:"ci,omitempty"`
	Name    string                     `json:"name,omitempty"`
	Address string                     `json:"address,omitempty"`
	Type    string                     `json:"type,omitempty"`
	Match   map[string]json.RawMessage `json:"match,omitempty"`
	On      *FailureOn                 `json:"on,omitempty"`
}

// FailureOn names the CI a failure is on, such as the host: a CI ID, or a
// name or address, narrowed by type.
type FailureOn struct {
	CI      string `json:"ci,omitempty"`
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
	Type    string `json:"type,omitempty"`
}

func (e FailureEntry) located() bool {
	return e.CI != "" || e.Name != "" || e.Address != "" || e.Type != "" || len(e.Match) > 0 || e.On != nil
}

// FailureRequest is the body of POST (down and up) and PUT (down only: the
// source's whole current set) /api/failures/{source}.
type FailureRequest struct {
	Down []FailureEntry `json:"down"`
	Up   []FailureEntry `json:"up,omitempty"`
}

// FailureResult is what became of one entry: the CI it named, or why none.
// On is the CI it is on, set when that one was found (so a reason with On
// set is about the CI on it, and without, about the entry's "on").
type FailureResult struct {
	Index      int        `json:"index"`
	Ref        string     `json:"ref,omitempty"`
	CI         *impact.CI `json:"ci,omitempty"`
	On         *impact.CI `json:"on,omitempty"`
	Reason     string     `json:"reason,omitempty"` // no_ci, no_target or ambiguous: not held
	Candidates []string   `json:"candidates,omitempty"`
}

// FailureResponse answers POST and PUT /api/failures/{source}. Impact is
// the impact of the CIs reported down by a POST, counting every other
// failure held (it is null when none were reported down, for a PUT, and
// in a storm).
type FailureResponse struct {
	Source string              `json:"source"`
	Counts store.FailureCounts `json:"counts"`
	Down   []FailureResult     `json:"down"`
	Up     []FailureResult     `json:"up,omitempty"`
	Impact *impact.Response    `json:"impact"`
	Held   int                 `json:"held"` // failures this source now holds
	// Storm is set when the source opened more new reports in the last
	// minute than the server allows (NGCDB_FAILURE_STORM): the reports
	// are held as usual, but no impact is worked out for each one.
	Storm *FailureStorm `json:"storm,omitempty"`
}

// FailureStorm says why a POST carries no impact answer.
type FailureStorm struct {
	ReportsLastMinute int `json:"reports_last_minute"` // new reports from this source still held
	Limit             int `json:"limit"`
}

const maxFailureEntries = 10000

// checkSource validates the {source} path value.
func checkSource(r *http.Request) (string, schema.Problems) {
	src := r.PathValue("source")
	if !reconcile.SourcePattern.MatchString(src) {
		return "", schema.Problems{fmt.Sprintf("source %q must match %s", src, reconcile.SourcePattern)}
	}
	return src, nil
}

// locateEntries finds the CI of each entry. Entries naming no CI, or
// several, are results with a reason and no CI. A malformed entry is a
// problem for the whole request.
func (s *Server) locateEntries(r *http.Request, entries []FailureEntry, upOnly bool) ([]FailureResult, schema.Problems, error) {
	var probs schema.Problems
	out := make([]FailureResult, len(entries))
	for i, e := range entries {
		out[i] = FailureResult{Index: i, Ref: e.Ref}
		if len(e.Ref) > 255 {
			probs = append(probs, fmt.Sprintf("entry %d: ref is longer than 255 characters", i))
			continue
		}
		switch {
		case !e.located() && upOnly && e.Ref != "":
			continue // up by ref alone
		case !e.located():
			probs = append(probs, fmt.Sprintf("entry %d: give ci, or a name or address", i))
			continue
		}
		ci, on, un, err := s.locateFailure(r.Context(), e)
		if p, ok := err.(schema.Problems); ok {
			for _, x := range p {
				probs = append(probs, fmt.Sprintf("entry %d: %s", i, x))
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		out[i].On = on
		if un != nil {
			out[i].Reason, out[i].Candidates = un.Reason, un.Candidates
			continue
		}
		out[i].CI = ci
	}
	return out, probs, nil
}

// locateFailure finds the CI an entry names and, with On, the one it is
// on. When there is no one such CI it says why; on is set if that CI was
// found all the same.
func (s *Server) locateFailure(ctx context.Context, e FailureEntry) (ci, on *impact.CI, un *ingest.Unresolved, err error) {
	if e.On == nil {
		c, un, err := s.locateCI(ctx, e.CI, reconcile.Locator{Type: e.Type, Name: e.Name, Address: e.Address, Match: e.Match})
		if err != nil || un != nil {
			return nil, nil, un, err
		}
		return graphCI(c), nil, nil, nil
	}
	switch {
	case e.Address != "" || len(e.Match) > 0:
		return nil, nil, nil, schema.Problems{"on goes with ci, or a name (with type), not an address or match"}
	case e.CI == "" && e.Name == "":
		return nil, nil, nil, schema.Problems{"on: also give the ci or name that failed there"}
	}
	host, un, err := s.locateCI(ctx, e.On.CI, reconcile.Locator{Type: e.On.Type, Name: e.On.Name, Address: e.On.Address})
	if p, ok := err.(schema.Problems); ok {
		for i := range p {
			p[i] = "on: " + p[i]
		}
		return nil, nil, nil, p
	}
	if err != nil || un != nil {
		return nil, nil, un, err
	}
	on = graphCI(host)
	var c store.CI
	if e.CI != "" {
		if c, un, err = s.locateCI(ctx, e.CI, reconcile.Locator{Type: e.Type, Name: e.Name}); err == nil && un == nil {
			un, err = reconcile.CheckOn(ctx, s.store, c, host.ID)
		}
	} else {
		var id string
		if id, un, err = reconcile.LocateOn(ctx, s.store, e.Name, e.Type, host.ID); err == nil && un == nil {
			c, err = s.store.GetCI(ctx, id)
		}
	}
	if err != nil || un != nil {
		return nil, on, un, err
	}
	return graphCI(c), on, nil, nil
}

// locateCI finds a CI by its ID, else by the locator; not both.
func (s *Server) locateCI(ctx context.Context, id string, l reconcile.Locator) (store.CI, *ingest.Unresolved, error) {
	byID := id != ""
	switch {
	case byID && (l.Name != "" || l.Address != "" || l.Type != "" || len(l.Match) > 0):
		return store.CI{}, nil, schema.Problems{"give ci, or name or address (with type and match), not both"}
	case byID && !uuidPattern.MatchString(id):
		return store.CI{}, nil, schema.Problems{fmt.Sprintf("ci %q is not a UUID", id)}
	case byID:
		id = strings.ToLower(id)
	default:
		var un *ingest.Unresolved
		var err error
		if id, un, err = reconcile.Locate(ctx, s.store, l); err != nil || un != nil {
			return store.CI{}, un, err
		}
	}
	c, err := s.store.GetCI(ctx, id)
	if byID && errors.Is(err, store.ErrNotFound) {
		return store.CI{}, &ingest.Unresolved{Reason: ingest.UnresolvedNoCI}, nil
	}
	return c, nil, err
}

func graphCI(c store.CI) *impact.CI {
	return &impact.CI{ID: c.ID, Type: c.Type, Name: c.Name, Status: c.Status, Owner: c.Owner}
}

// point is what a result says failed.
func (r FailureResult) point() store.FailurePoint {
	p := store.FailurePoint{CI: r.CI.ID}
	if r.On != nil {
		p.On = r.On.ID
	}
	return p
}

func reports(results []FailureResult) []store.FailureReport {
	var out []store.FailureReport
	for _, r := range results {
		if r.CI != nil {
			p := r.point()
			out = append(out, store.FailureReport{CI: p.CI, On: p.On, Ref: r.Ref})
		}
	}
	return out
}

// postFailures is POST /api/failures/{source}: hold the "down" failures
// (refreshing ones already held), clear the "up" ones, and answer with the
// impact of the CIs reported down, counting every other failure held. In a
// storm (more new reports from the source in the last minute than
// stormLimit) it holds them but leaves the impact out, so a flood of
// alerts doesn't each walk the graph. It takes GET /api/impact's depth,
// kind, layer and details parameters.
func (s *Server) postFailures(w http.ResponseWriter, r *http.Request) {
	src, probs := checkSource(r)
	q, qp := graphQuery(r, "failures", "details")
	probs = append(probs, qp...)
	var req FailureRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Down)+len(req.Up) > maxFailureEntries {
		probs = append(probs, fmt.Sprintf("at most %d entries", maxFailureEntries))
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	down, dp, err := s.locateEntries(r, req.Down, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	up, up2, err := s.locateEntries(r, req.Up, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if probs = append(dp, up2...); len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	var clears []store.FailureClear
	for i, u := range up {
		switch {
		case u.CI != nil:
			p := u.point()
			clears = append(clears, store.FailureClear{CI: p.CI, On: p.On, Ref: u.Ref})
		case u.Reason == "" && req.Up[i].Ref != "":
			clears = append(clears, store.FailureClear{Ref: u.Ref})
		}
	}
	counts, err := s.store.ReportFailures(r.Context(), src, reports(down), clears, s.lease())
	if err != nil {
		s.fail(w, err)
		return
	}
	resp := FailureResponse{Source: src, Counts: counts, Down: down, Up: up}
	var starts []store.FailurePoint
	for _, d := range down {
		if d.CI != nil && !slices.Contains(starts, d.point()) {
			starts = append(starts, d.point())
		}
	}
	if limit := s.stormLimit(); limit > 0 && len(starts) > 0 {
		n, err := s.store.RecentFailureReports(r.Context(), src, time.Minute)
		if err != nil {
			s.fail(w, err)
			return
		}
		if n > limit {
			resp.Storm = &FailureStorm{ReportsLastMinute: n, Limit: limit}
			starts = nil
		}
	}
	if len(starts) > 0 {
		res, err := s.store.Impact(r.Context(), starts, q)
		if err != nil {
			s.fail(w, err)
			return
		}
		resp.Impact = &res
	}
	telemetry.RecordFailureReports(r.Context(), src, counts.Added, counts.Refreshed, counts.Cleared, resp.Storm != nil)
	if resp.Held, err = s.heldCount(r, src); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// putFailures is PUT /api/failures/{source}: "down" is everything the
// source reports failed now; failures it held before and left out are
// cleared, the rest held for a fresh lease. An NMS sends it on a timer, so
// a missed recovery doesn't linger. No impact answer.
func (s *Server) putFailures(w http.ResponseWriter, r *http.Request) {
	src, probs := checkSource(r)
	for k := range r.URL.Query() {
		probs = append(probs, fmt.Sprintf("unknown parameter %s", k))
	}
	var req FailureRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Up != nil {
		probs = append(probs, `up: a resync lists only what is down; leave "up" out`)
	}
	if req.Down == nil {
		probs = append(probs, `down: give the full list of what is down ([] for nothing)`)
	}
	if len(req.Down) > maxFailureEntries {
		probs = append(probs, fmt.Sprintf("at most %d entries", maxFailureEntries))
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	down, dp, err := s.locateEntries(r, req.Down, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(dp) > 0 {
		s.fail(w, dp)
		return
	}
	counts, err := s.store.ResyncFailures(r.Context(), src, reports(down), s.lease())
	if err != nil {
		s.fail(w, err)
		return
	}
	telemetry.RecordFailureReports(r.Context(), src, counts.Added, counts.Refreshed, counts.Cleared, false)
	resp := FailureResponse{Source: src, Counts: counts, Down: down}
	if resp.Held, err = s.heldCount(r, src); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) heldCount(r *http.Request, src string) (int, error) {
	held, err := s.store.ListFailures(r.Context(), src)
	return len(held), err
}

// listFailures is GET /api/failures[?source=]: the failures held now,
// oldest report first. For checking what an NMS has told ngcdb; nothing
// is kept once a failure is cleared or expires.
func (s *Server) listFailures(w http.ResponseWriter, r *http.Request) {
	var probs schema.Problems
	for k := range r.URL.Query() {
		if k != "source" {
			probs = append(probs, fmt.Sprintf("unknown parameter %s; known: source", k))
		}
	}
	if len(probs) > 0 {
		s.fail(w, probs)
		return
	}
	held, err := s.store.ListFailures(r.Context(), r.URL.Query().Get("source"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if held == nil {
		held = []store.HeldFailure{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"failures": held})
}
