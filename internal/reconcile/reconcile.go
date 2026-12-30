// SPDX-License-Identifier: AGPL-3.0-only

// Package reconcile turns ingest requests into CI store writes:
// identification by ordered identity keys, observed attribute upserts per
// source, observed relationships (by identity, address or name), and stale
// detection for snapshots. Each source's values are stored side by side;
// which one is effective is decided when they are read, by the type's
// source precedence (x-ngcdb-sources, in internal/store). A stale CI is
// never retired here: a person retires it, and one observed again is
// active once more.
package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/soupyframe/ngcdb/ingest"
	"github.com/soupyframe/ngcdb/internal/schema"
	"github.com/soupyframe/ngcdb/internal/store"
	"github.com/soupyframe/ngcdb/internal/telemetry"
)

// SourcePattern is the shape of an ingest source name (the URL segment).
var SourcePattern = schema.SourcePattern

// DefaultStaleAfterRuns is how many consecutive snapshot runs for a
// (source, scope) must miss a CI before it is marked stale, unless the
// Processor sets another number. One missed run is often a hiccup (a node
// briefly unreachable), not a removed machine.
const DefaultStaleAfterRuns = 3

// DefaultQuietAfter is how long a source's last report of a CI keeps the CI
// from going stale when another source's snapshots miss it. After that the
// source has gone quiet and no longer counts: the agent on a removed host
// never sends the snapshot that would miss it. A day and a half, so a
// collector that runs once a day always counts.
const DefaultQuietAfter = 36 * time.Hour

// deadlockAttempts is how many times a run is tried when PostgreSQL rolls
// it back as the victim of a deadlock with another run.
const deadlockAttempts = 4

// Processor applies ingest requests to the store.
type Processor struct {
	Store *store.Store
	// StaleAfterRuns overrides DefaultStaleAfterRuns when positive.
	StaleAfterRuns int
	// QuietAfter overrides DefaultQuietAfter when not zero; negative means
	// a source that stopped sending counts forever.
	QuietAfter time.Duration
}

func (p *Processor) quietAfter() time.Duration {
	if p.QuietAfter != 0 {
		return p.QuietAfter
	}
	return DefaultQuietAfter
}

// StaleAfter is how many consecutive snapshots must miss a CI before it goes
// stale: StaleAfterRuns, or the default.
func (p *Processor) StaleAfter() int {
	if p.StaleAfterRuns > 0 {
		return p.StaleAfterRuns
	}
	return DefaultStaleAfterRuns
}

type itemState struct {
	ciID   string
	result string
}

// Process runs one ingest request as one transaction. actor.Source is the
// ingest source. Item failures are reported, not returned; a returned error
// means the request itself was bad (schema.Problems) or the store failed.
func (p *Processor) Process(ctx context.Context, actor store.Actor, req ingest.Request) (ingest.Response, error) {
	return p.process(ctx, actor, req, false)
}

// ProcessExclusive is Process for a token bound to one scope (a host's
// ingest token): an item matching a CI that another scope of the same
// source reports, with an active token of its own, fails instead of
// writing it. One host's token can't then rewrite another host's data
// (its observed values, packages and edges), whatever identity it sends.
func (p *Processor) ProcessExclusive(ctx context.Context, actor store.Actor, req ingest.Request) (ingest.Response, error) {
	return p.process(ctx, actor, req, true)
}

func (p *Processor) process(ctx context.Context, actor store.Actor, req ingest.Request, exclusive bool) (ingest.Response, error) {
	resp := ingest.Response{Source: actor.Source, Mode: req.Mode, Items: []ingest.ItemResult{}, Errors: []ingest.ItemError{}}
	if !SourcePattern.MatchString(actor.Source) {
		return resp, schema.Problems{fmt.Sprintf("source %q must match %s", actor.Source, SourcePattern)}
	}
	if req.Mode == "" {
		req.Mode, resp.Mode = ingest.ModeSnapshot, ingest.ModeSnapshot
	}
	if req.Mode != ingest.ModeSnapshot && req.Mode != ingest.ModeDelta {
		return resp, schema.Problems{fmt.Sprintf("mode must be %q or %q", ingest.ModeSnapshot, ingest.ModeDelta)}
	}
	if req.Mode == ingest.ModeSnapshot && len(req.Scope) == 0 {
		return resp, schema.Problems{"a snapshot needs a scope, so ngcdb knows what missing items mean"}
	}
	if req.Scope == nil {
		req.Scope = map[string]string{}
	}
	scopeJSON, _ := json.Marshal(req.Scope) // map keys marshal sorted: canonical
	scopeKey := string(scopeJSON)
	resp.Counts.Received = len(req.Items)

	// Record the run before its transaction, so a run that rolls back as a
	// whole still leaves a row (marked failed below).
	runID, err := p.Store.StartIngestRun(ctx, actor.Source, actor.Name, req.Mode, scopeKey, scopeJSON)
	if err != nil {
		return resp, err
	}
	resp.RunID = runID
	started := time.Now()
	defer func() { recordRun(ctx, actor.Source, req.Mode, scopeKey, started, resp, err) }()

	run := func(tx *store.Store) error {
		// One run per (source, scope) at a time, so a retry or an overlapping
		// run can't create the same new CI twice.
		if err := tx.LockIngestScope(ctx, actor.Source, scopeKey); err != nil {
			return err
		}

		// Pass 0: match items to existing CIs, and lock the identity values
		// of those that would create one, so another source's run can't
		// create the same CI meanwhile.
		matched, err := lockNewIdentities(ctx, tx, req.Items)
		if err != nil {
			return err
		}
		// Then the matched CIs themselves, all at once and in id order, so
		// two runs that report some of the same CIs can't each hold one the
		// other waits for.
		if err := tx.LockCIs(ctx, matched); err != nil {
			return err
		}

		// Pass 1: CIs and attributes. Pass 2: relationships, so an edge can
		// point at a CI created later in the same request.
		states := make([]itemState, len(req.Items))
		// The item that wrote each CI so far: a second item matching the
		// same CI fails instead of overwriting the first, so two sources
		// of one identity (a VM restored beside its original, keeping its
		// SMBIOS UUID and MAC) can't take turns writing the CI.
		claimed := map[string]int{}
		taken := claimedBy(claimed, req.Items)
		if exclusive {
			if taken, err = heldElsewhere(ctx, tx, actor.Source, scopeKey, matched, taken); err != nil {
				return err
			}
		}
		var qaddrs *addressResolver // for conditional items, looked up once when first needed
		for i, item := range req.Items {
			var st itemState
			var pkgs store.PackageChange
			err := tx.InTx(ctx, func(itx *store.Store) error {
				var err error
				if len(item.WhenLinked) > 0 {
					if qaddrs == nil {
						if qaddrs, err = newAddressResolver(ctx, itx, conditional(req.Items)); err != nil {
							return err
						}
					}
					ok, err := linked(ctx, itx, qaddrs, item)
					if err != nil {
						return err
					}
					if !ok {
						st = itemState{result: ingest.ResultSkipped}
						return nil
					}
				}
				st, err = applyItem(ctx, itx, actor, req.Mode, req.Scope, item, matched[i], taken, &resp.Counts)
				if err != nil {
					return err
				}
				// Absent or null packages leave the list alone, in both modes.
				if item.Packages != nil {
					if pkgs, err = itx.ReplacePackages(ctx, actor, st.ciID, packages(item.Packages)); err != nil {
						return err
					}
					if st.result == ingest.ResultUnchanged && pkgs.Added+pkgs.Removed > 0 {
						st.result = ingest.ResultUpdated
					}
				}
				return itx.MarkPresent(ctx, actor.Source, scopeKey, st.ciID, runID)
			})
			if err == nil {
				if st.ciID != "" {
					claimed[st.ciID] = i
				}
				resp.Counts.PackagesAdded += pkgs.Added
				resp.Counts.PackagesRemoved += pkgs.Removed
			}
			if err != nil {
				if !isItemError(err) {
					return err
				}
				st = itemState{result: ingest.ResultFailed}
				resp.Errors = append(resp.Errors, itemError(i, nil, err))
			}
			states[i] = st
		}
		// Edges given by address: look up every address once.
		addrs, err := newAddressResolver(ctx, tx, req.Items)
		if err != nil {
			return err
		}
		for i, item := range req.Items {
			if states[i].ciID == "" {
				continue
			}
			// A delta that doesn't mention edges leaves them alone.
			if req.Mode == ingest.ModeDelta && item.Relationships == nil {
				continue
			}
			if err := applyEdges(ctx, tx, actor, addrs, i, states[i].ciID, item, &resp); err != nil {
				return err
			}
		}
		for i, st := range states {
			switch st.result {
			case ingest.ResultCreated:
				resp.Counts.Created++
			case ingest.ResultUpdated:
				resp.Counts.Updated++
			case ingest.ResultUnchanged:
				resp.Counts.Unchanged++
			case ingest.ResultFailed:
				resp.Counts.Failed++
			case ingest.ResultSkipped:
				resp.Counts.Skipped++
			}
			resp.Items = append(resp.Items, ingest.ItemResult{Index: i, CIID: st.ciID, Result: st.result})
		}

		if req.Mode == ingest.ModeSnapshot {
			if resp.Counts.Failed > 0 {
				resp.StaleSkipped = true
			} else {
				ids, err := tx.Missing(ctx, actor.Source, scopeKey, runID, p.StaleAfter(), p.quietAfter())
				if err != nil {
					return err
				}
				stale := store.StatusStale
				for _, id := range ids {
					if _, err := tx.UpdateCI(ctx, actor, id, store.CIPatch{Status: &stale}); err != nil {
						return err
					}
				}
				resp.Counts.Stale = len(ids)
			}
		}
		return tx.FinishIngestRun(ctx, runID, resp.Counts, resp.Errors, resp.Unresolved)
	}

	// The locks above are taken in a fixed order, but a run can still meet
	// another in a deadlock (two runs that each mark a CI stale the other
	// reports, or write one_to_one edges to each other's CIs). PostgreSQL
	// then rolls one of them back; nothing of it was written, so run it
	// again from the start.
	before := resp
	for attempt := 1; ; attempt++ {
		resp = before
		resp.Items, resp.Errors = []ingest.ItemResult{}, []ingest.ItemError{}
		err = p.Store.InTx(ctx, run)
		if err == nil || !store.IsDeadlock(err) || attempt == deadlockAttempts {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt)*50*time.Millisecond + rand.N(100*time.Millisecond)):
		}
	}
	if err != nil {
		// Nothing was written, so only the number received is meaningful.
		// Record it even if the client has gone away.
		counts := ingest.Counts{Received: len(req.Items)}
		if ferr := p.Store.FailIngestRun(context.WithoutCancel(ctx), runID, counts, err); ferr != nil {
			err = errors.Join(err, fmt.Errorf("record failed ingest run: %w", ferr))
		}
	}
	return resp, err
}

// lockNewIdentities identifies each item against the CIs that exist now and
// returns the matches by index ("" for none). For the items that matched
// nothing it locks every identity value they carry, in one call, so a
// concurrent run from another source that would create the same CI waits
// for this one (or this one for it). Pass 1 identifies those items again
// after the locks, and so sees a CI the other run committed.
//
// An item that can't be identified (unknown type, bad identity) is skipped
// here; applyItem reports it.
func lockNewIdentities(ctx context.Context, tx *store.Store, items []ingest.Item) ([]string, error) {
	matched := make([]string, len(items))
	types := map[string]schema.CIType{}
	var locks []store.IdentityLock
	for i, item := range items {
		ct, ok := types[item.Type]
		if !ok {
			var err error
			ct, err = tx.GetCIType(ctx, item.Type)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			types[item.Type] = ct
		}
		id, err := identify(ctx, tx, ct, item.Identity, item.Name)
		switch {
		case err == nil:
			matched[i] = id
		case errors.Is(err, store.ErrNotFound):
			locks = append(locks, identityLocks(ct, item)...)
		case !isItemError(err):
			return nil, err
		}
	}
	return matched, tx.LockIdentities(ctx, locks)
}

// identityLocks lists the identity values identify would look an item up by.
func identityLocks(ct schema.CIType, item ingest.Item) []store.IdentityLock {
	if len(ct.IdentityKeys) == 0 {
		if v, ok := item.Identity[schema.IdentityName]; ok {
			return []store.IdentityLock{{Type: ct.Name, Key: schema.IdentityName, Value: v}}
		}
		if item.Name == "" {
			return nil
		}
		return []store.IdentityLock{{Type: ct.Name, Key: schema.IdentityName, Value: mustJSON(item.Name)}}
	}
	var locks []store.IdentityLock
	for _, k := range ct.IdentityKeys {
		if v, ok := item.Identity[k]; ok {
			locks = append(locks, store.IdentityLock{Type: ct.Name, Key: k, Value: v})
		}
	}
	return locks
}

// applyItem identifies or creates the CI for one item and writes its
// observed values. In a snapshot the item is everything this source sees of
// the CI, so the source's observed values for keys the item no longer
// reports are removed. matched is the CI lockNewIdentities found for the item,
// if any; an item it found nothing for is identified again, since another
// item or run may have created its CI since.
//
// taken reports whether an earlier item of the request already wrote a CI;
// an item matching one fails before writing anything.
func applyItem(ctx context.Context, tx *store.Store, actor store.Actor, mode string, scope map[string]string, item ingest.Item, matched string, taken func(ciID string) error, counts *ingest.Counts) (itemState, error) {
	if want, ok := scope["ci_type"]; ok && item.Type != want {
		return itemState{}, schema.Problems{fmt.Sprintf("item type %q is outside scope ci_type %q", item.Type, want)}
	}
	for _, k := range item.Keep {
		if !schema.NamePattern.MatchString(k) {
			return itemState{}, schema.Problems{fmt.Sprintf("keep: %q is not an attribute key", k)}
		}
	}
	ct, err := tx.GetCIType(ctx, item.Type)
	if errors.Is(err, store.ErrNotFound) {
		return itemState{}, schema.Problems{fmt.Sprintf("unknown CI type %q", item.Type)}
	}
	if err != nil {
		return itemState{}, err
	}

	ciID := matched
	if ciID == "" {
		ciID, err = identify(ctx, tx, ct, item.Identity, item.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return itemState{}, err
		}
	}
	if ciID != "" {
		if err := taken(ciID); err != nil {
			return itemState{}, err
		}
	}

	// Identity values are observations too (except the name pseudo-key).
	observed := make(map[string]json.RawMessage, len(item.Observed)+len(item.Identity))
	for k, v := range item.Identity {
		if k != schema.IdentityName {
			observed[k] = v
		}
	}
	for k, v := range item.Observed {
		observed[k] = v
	}
	// The sender's version, where the type keeps it (x-ngcdb-client-version)
	// and the item doesn't send it itself.
	for key, product := range schema.ClientVersionKeys(ct.AttributeSchema) {
		if _, sent := observed[key]; !sent {
			if v := schema.ClientVersion(actor.Client, product); v != "" {
				observed[key] = mustJSON(v)
			}
		}
	}

	if ciID == "" {
		name := item.Name
		if name == "" {
			name = firstStringIdentity(ct.IdentityKeys, item.Identity)
		}
		if name == "" {
			return itemState{}, schema.Problems{"item needs a name or a string identity value to create a CI"}
		}
		c, err := tx.CreateCI(ctx, actor, store.NewCI{Type: item.Type, Name: name, Observed: observed})
		if err != nil {
			return itemState{}, err
		}
		return itemState{ciID: c.ID, result: ingest.ResultCreated}, nil
	}

	var changed []string
	if mode == ingest.ModeSnapshot {
		changed, err = tx.ReplaceAttributes(ctx, actor, ciID, schema.Observed, observed, item.Keep)
	} else {
		changed, err = tx.SetAttributes(ctx, actor, ciID, schema.Observed, observed)
	}
	if err != nil {
		return itemState{}, err
	}
	result := ingest.ResultUnchanged
	if len(changed) > 0 {
		result = ingest.ResultUpdated
	}
	cur, err := tx.GetCI(ctx, ciID)
	if err != nil {
		return itemState{}, err
	}
	// Observed again: a stale or retired CI exists after all. Leaving it
	// retired would hide a live machine from the inventory. A planned CI
	// observed for the first time has been built: it is live now, so it
	// goes active too (not counted as revived; it was never gone).
	switch cur.Status {
	case store.StatusStale, store.StatusRetired, store.StatusPlanned:
		active := store.StatusActive
		if _, err := tx.UpdateCI(ctx, actor, ciID, store.CIPatch{Status: &active}); err != nil {
			return itemState{}, err
		}
		if cur.Status != store.StatusPlanned {
			counts.Revived++
		}
		result = ingest.ResultUpdated
	}
	return itemState{ciID: ciID, result: result}, nil
}

// claimedBy returns applyItem's check against the CIs earlier items of the
// request wrote (claimed: CI ID → item index).
func claimedBy(claimed map[string]int, items []ingest.Item) func(string) error {
	return func(ciID string) error {
		j, ok := claimed[ciID]
		if !ok {
			return nil
		}
		return fmt.Errorf("%w: identity matches the same CI as item %d (%s %q), already written by this request: "+
			"the two items share an identity value", store.ErrConflict, j, items[j].Type, items[j].Name)
	}
}

// heldElsewhere extends taken: a CI that another scope of source reports
// (store.HeldElsewhere) is refused too. The CIs matched before the run's
// locks are looked up at once; one an item identifies only later (created
// meanwhile by another run) on its own.
func heldElsewhere(ctx context.Context, tx *store.Store, source, scopeKey string, matched []string, taken func(string) error) (func(string) error, error) {
	ids := make([]string, 0, len(matched))
	for _, id := range matched {
		if id != "" {
			ids = append(ids, id)
		}
	}
	held, err := tx.HeldElsewhere(ctx, source, scopeKey, ids)
	if err != nil {
		return nil, err
	}
	checked := make(map[string]bool, len(ids))
	for _, id := range ids {
		checked[id] = true
	}
	return func(ciID string) error {
		if err := taken(ciID); err != nil {
			return err
		}
		if !checked[ciID] {
			more, err := tx.HeldElsewhere(ctx, source, scopeKey, []string{ciID})
			if err != nil {
				return err
			}
			held[ciID], checked[ciID] = more[ciID], true
		}
		if other := held[ciID]; other != "" {
			return fmt.Errorf("%w: the CI is reported by scope %s of source %q, whose token is active: "+
				"this token may not write it (revoke that token if the host was renamed)", store.ErrConflict, other, source)
		}
		return nil
	}, nil
}

// identify applies the type's ordered identity keys: the first key present
// in identity that matches an existing CI wins. Returns store.ErrNotFound
// when nothing matches.
//
// An item's name is only a label for a new CI, not an identity: a type that
// lists "name" among its identity keys matches on it only when the sender put
// "name" in identity. Otherwise two different machines that happen to share a
// name (one per cluster, say) would be merged into one CI. Only a type with no
// identity keys at all falls back to the item's name.
func identify(ctx context.Context, tx *store.Store, ct schema.CIType, identity map[string]json.RawMessage, name string) (string, error) {
	keys := ct.IdentityKeys
	nameFallback := len(keys) == 0
	if nameFallback {
		keys = []string{schema.IdentityName}
	}
	tried := false
	for _, k := range keys {
		v, ok := identity[k]
		if !ok && nameFallback && name != "" {
			v, ok = json.RawMessage(mustJSON(name)), true
		}
		if !ok {
			continue
		}
		tried = true
		id, err := tx.FindCIByIdentity(ctx, ct.Name, k, v)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	if !tried {
		return "", schema.Problems{fmt.Sprintf("identity must include at least one of %v", keys)}
	}
	return "", store.ErrNotFound
}

// applyEdges makes this source's observed edges from ciID match the item's
// edges, and its observed edges into ciID of the item's Incoming types match
// the item's edges with From: edges no longer reported are deleted, the
// rest upserted. An edge given by address or name that finds no single
// target is listed in resp.Unresolved and written nowhere, so an edge it
// found before is deleted like any other.
func applyEdges(ctx context.Context, tx *store.Store, actor store.Actor, addrs *addressResolver, index int, ciID string, item ingest.Item, resp *ingest.Response) error {
	edges := item.Relationships
	for _, t := range item.Incoming {
		if !schema.NamePattern.MatchString(t) {
			resp.Errors = append(resp.Errors, itemError(index, nil, schema.Problems{fmt.Sprintf("incoming: %q is not a relationship type name", t)}))
			return nil
		}
	}
	type target struct {
		edge     int
		from, to string
	}
	if err := addrs.prefetch(ctx, tx, edges); err != nil {
		return err
	}
	var targets, ins []target // edges from the item, and into it
	want := map[string]bool{}
	var near []string
	for _, j := range edgeOrder(edges) {
		e := edges[j]
		if !refZero(e.From) {
			fromID, u, err := resolveFrom(ctx, tx, e, item.Incoming, ciID)
			switch {
			case u != nil:
				u.Index, u.Edge = index, j
				resp.Unresolved = append(resp.Unresolved, *u)
				resp.Counts.RelationshipsUnresolved++
			case err != nil:
				if !isItemError(err) {
					return err
				}
				resp.Errors = append(resp.Errors, itemError(index, &j, err))
			case fromID != "":
				ins = append(ins, target{edge: j, from: fromID, to: ciID})
				want["in\x00"+e.Type+"\x00"+fromID] = true
			}
			continue
		}
		toID, u, err := resolveEdge(ctx, tx, addrs, e, near)
		if u != nil {
			u.Index, u.Edge = index, j
			resp.Unresolved = append(resp.Unresolved, *u)
			resp.Counts.RelationshipsUnresolved++
			continue
		}
		if err == nil && toID == "" {
			continue // a name no CI has
		}
		if err != nil {
			if !isItemError(err) {
				return err
			}
			resp.Errors = append(resp.Errors, itemError(index, &j, err))
			continue
		}
		targets = append(targets, target{edge: j, from: ciID, to: toID})
		want[e.Type+"\x00"+toID] = true
		if len(e.To.Identity) > 0 {
			near = append(near, toID) // only identity edges place an item (its host)
		}
	}

	existing, err := tx.SourceEdges(ctx, schema.Observed, actor.Source, ciID, "", nil)
	if err != nil {
		return err
	}
	var stale []string
	for _, r := range existing {
		if !want[r.Type+"\x00"+r.ToCI] {
			stale = append(stale, r.ID)
		}
	}
	if len(item.Incoming) > 0 {
		in, err := tx.SourceEdges(ctx, schema.Observed, actor.Source, "", ciID, item.Incoming)
		if err != nil {
			return err
		}
		for _, r := range in {
			if !want["in\x00"+r.Type+"\x00"+r.FromCI] {
				stale = append(stale, r.ID)
			}
		}
	}
	deleted, err := tx.DeleteRelationships(ctx, actor, stale)
	if err != nil {
		return err
	}
	resp.Counts.RelationshipsDeleted += deleted

	// Edges into the item lock their from CI (an application other hosts'
	// runs write to as well): write them in id order, so two runs can't
	// each hold one the other waits for.
	slices.SortStableFunc(ins, func(a, b target) int { return strings.Compare(a.from, b.from) })
	for _, list := range [][]target{targets, ins} {
		puts := make([]store.NewRelationship, len(list))
		for i, t := range list {
			e := edges[t.edge]
			puts[i] = store.NewRelationship{Type: e.Type, FromCI: t.from, ToCI: t.to, Kind: schema.Observed,
				Attributes: e.Attributes, Confidence: e.Confidence}
		}
		results, err := tx.PutRelationships(ctx, actor, puts)
		if err != nil {
			return err
		}
		for i, r := range results {
			switch {
			case r.Err != nil:
				resp.Errors = append(resp.Errors, itemError(index, &list[i].edge, r.Err))
			case r.Result == store.Created:
				resp.Counts.RelationshipsCreated++
			case r.Result == store.Updated:
				resp.Counts.RelationshipsUpdated++
			}
		}
	}
	return nil
}

// isItemError reports whether err is the item's fault (bad data, conflict)
// rather than a store failure that should abort the run.
func isItemError(err error) bool {
	_, ok := schema.AsProblems(err)
	return ok || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound)
}

func itemError(index int, edge *int, err error) ingest.ItemError {
	ie := ingest.ItemError{Index: index, Error: err.Error()}
	if edge != nil {
		e := *edge
		ie.Edge = &e
	}
	if p, ok := schema.AsProblems(err); ok {
		ie.Error = "validation failed"
		ie.Details = p
	}
	return ie
}

func firstStringIdentity(keys []string, identity map[string]json.RawMessage) string {
	for _, k := range keys {
		var s string
		if v, ok := identity[k]; ok && json.Unmarshal(v, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// packages converts wire packages to the store's.
func packages(in []ingest.Package) []store.Package {
	out := make([]store.Package, len(in))
	for i, p := range in {
		out[i] = store.Package{Name: p.Name, Version: p.Version, Arch: p.Arch, Repo: p.Repo}
	}
	return out
}

// edgeOrder is the order an item's edges are resolved in: edges by name
// last, since they prefer a target placed on a CI the item's other edges
// point to (its host, say).
func edgeOrder(edges []ingest.Edge) []int {
	order := make([]int, 0, len(edges))
	for _, byName := range []bool{false, true} {
		for j, e := range edges {
			if (e.To.Name != "") == byName {
				order = append(order, j)
			}
		}
	}
	return order
}

// resolveEdge finds an edge's target: by name, by address or by identity.
// It returns the target, or why there is no single one (unresolved), or
// neither (a name no CI has, which is skipped silently). near holds the
// targets of the item's edges resolved so far.
func resolveEdge(ctx context.Context, tx *store.Store, addrs *addressResolver, e ingest.Edge, near []string) (string, *ingest.Unresolved, error) {
	if refZero(e.To) {
		return "", nil, schema.Problems{"an edge has to or from"}
	}
	switch {
	case e.To.Name != "":
		return resolveName(ctx, tx, e.Type, e.To, near)
	case e.To.Address != "" || len(e.To.Match) > 0:
		return addrs.resolve(ctx, tx, e.Type, e.To)
	}
	ct, err := addrs.ciType(ctx, tx, e.To.Type)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, schema.Problems{fmt.Sprintf("unknown CI type %q", e.To.Type)}
	}
	if err != nil {
		return "", nil, err
	}
	toID, err := identify(ctx, tx, ct, e.To.Identity, "")
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, schema.Problems{fmt.Sprintf("no %s CI matches the target identity", e.To.Type)}
	}
	return toID, nil, err
}

// linked reports whether a conditional item (WhenLinked) is to be written:
// whether one of its edges of those relationship types resolves to an
// existing CI. Its other edges are resolved first only to place targets
// by name (an endpoint's host); their errors are left for applyEdges. A
// problem with a qualifying edge itself (an unknown type) fails the item.
func linked(ctx context.Context, tx *store.Store, addrs *addressResolver, item ingest.Item) (bool, error) {
	for _, t := range item.WhenLinked {
		if !schema.NamePattern.MatchString(t) {
			return false, schema.Problems{fmt.Sprintf("when_linked: %q is not a relationship type name", t)}
		}
	}
	var near []string
	for _, j := range edgeOrder(item.Relationships) {
		e := item.Relationships[j]
		if !refZero(e.From) {
			continue // edges into the item don't make it worth writing
		}
		qualifies := slices.Contains(item.WhenLinked, e.Type)
		toID, _, err := resolveEdge(ctx, tx, addrs, e, near)
		if err != nil {
			if !isItemError(err) || qualifies {
				return false, err
			}
			continue
		}
		if toID == "" {
			continue
		}
		if qualifies {
			return true, nil
		}
		if len(e.To.Identity) > 0 {
			near = append(near, toID)
		}
	}
	return false, nil
}

// conditional returns the items with WhenLinked, whose edges' addresses
// are looked up before any of them is written.
func conditional(items []ingest.Item) []ingest.Item {
	var out []ingest.Item
	for _, it := range items {
		if len(it.WhenLinked) > 0 {
			out = append(out, it)
		}
	}
	return out
}

// recordRun adds a finished run to the server's metrics, and its source,
// scope, run and counts to the request's span.
func recordRun(ctx context.Context, source, mode, scopeKey string, started time.Time, resp ingest.Response, err error) {
	status := store.RunSucceeded
	switch {
	case err != nil:
		status = store.RunFailed
	case len(resp.Errors) > 0:
		status = store.RunPartial
	}
	c := resp.Counts
	telemetry.RecordIngestRun(ctx, source, mode, status, time.Since(started), telemetry.IngestCounts{
		Created: c.Created, Updated: c.Updated, Unchanged: c.Unchanged, Skipped: c.Skipped, Failed: c.Failed,
	})
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("ngcdb.ingest.source", source),
		attribute.String("ngcdb.ingest.mode", mode),
		attribute.String("ngcdb.ingest.scope", scopeKey),
		attribute.String("ngcdb.ingest.run_id", resp.RunID),
		attribute.String("ngcdb.ingest.status", status),
		attribute.Int("ngcdb.ingest.items", c.Received),
		attribute.Int("ngcdb.ingest.created", c.Created),
		attribute.Int("ngcdb.ingest.updated", c.Updated),
		attribute.Int("ngcdb.ingest.failed", c.Failed),
		attribute.Int("ngcdb.ingest.stale", c.Stale),
	)
}
