// SPDX-License-Identifier: AGPL-3.0-only

// Package graph traverses the relationship graph: impact of a
// failure or a change, and the shortest path between two CIs. It knows
// nothing about CI types or relationship types: impact follows each
// relationship type's impact rule (direction and mode), which is data. It
// reads edges level by level through a Source, so a traversal touches only
// the part of the graph it reaches; internal/store provides the Source
// from PostgreSQL, inside one read-only snapshot.
package graph

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/soupyframe/ngcdb/impact"
)

// Impact directions and modes, as on a relationship type.
const (
	DirNone   = "none"
	DirToFrom = "to_from" // a failure of the "to" CI affects the "from" CI
	DirFromTo = "from_to" // a failure of the "from" CI affects the "to" CI
	DirBoth   = "both"

	ModeFull      = "full"
	ModeDegraded  = "degraded"
	ModeRedundant = "redundant" // full once every member is affected, degraded before
	ModeNone      = "none"
)

// DefaultMaxDepth bounds a traversal when the caller sets no depth, and
// MaxDepth is the most a caller may ask for.
const (
	DefaultMaxDepth = 10
	MaxDepth        = 50
)

// Edge is one relationship between two CIs, merged over kinds and sources.
type Edge struct {
	Type        string // relationship type, read from → to
	InverseName string // the same relationship read to → from
	From, To    string // CI IDs
	Direction   string // impact direction
	Mode        string // impact mode
}

// Filter limits the edges a traversal follows. Empty fields allow all.
type Filter struct {
	Kinds  []string // intended, observed
	Layers []string // physical, virtual, …
}

// Source loads the edges that touch any of the given CIs and pass the
// filter. Edges to retired CIs are left out by the source.
type Source interface {
	EdgesTouching(ctx context.Context, ids []string, f Filter) ([]Edge, error)
}

// Via says how a CI was reached: across the named relationship (read from
// the reached CI) to the CI it was reached from. "vm-1 runs_on hv-07".
// It is part of the public impact answer.
type Via = impact.Via

// Affected is one CI that an impact traversal reached.
type Affected struct {
	CI     string `json:"ci"`
	Impact string `json:"impact"` // full or degraded
	Depth  int    `json:"depth"`  // hops from the nearest start CI
	Via    Via    `json:"via"`
	// Groups are the CI's redundant groups that the failure reached, by
	// relationship: how many members it has and how many are down.
	Groups []Group `json:"groups,omitempty"`
	// AlreadyDown: the assumed failures had already taken it down fully.
	AlreadyDown bool `json:"already_down,omitempty"`
}

// Group is one redundant group of a CI (its edges of a relationship type
// with mode redundant): Members CIs, of which Down are fully affected. The
// CI is fully affected through the group once Down equals Members. It is
// part of the public impact answer.
type Group = impact.Group

// Hop is one step of a path, read in the direction of travel.
type Hop struct {
	From         string `json:"from"`
	Relationship string `json:"relationship"`
	To           string `json:"to"`
}

// ErrTooDeep is returned for a depth above MaxDepth.
var ErrTooDeep = errors.New("depth is above the maximum")

func depthLimit(d int) (int, error) {
	switch {
	case d <= 0:
		return DefaultMaxDepth, nil
	case d > MaxDepth:
		return 0, ErrTooDeep
	}
	return d, nil
}

// Failure is one thing that failed: a whole CI, or (On set) a CI only as it
// runs On another, such as an application whose service stopped on one of
// its hosts. The latter takes neither CI down by itself: it counts as the
// member On being down in CI's redundant groups, so CI is degraded while
// other members are left. Where CI's edge to On is a full one instead, CI
// is down; where there is no edge to it, CI is down if Sole (it is placed
// nowhere, so this is all there is of it), else degraded.
type Failure struct {
	CI, On string
	Via    Via  // with On: how CI is said to be reached
	Sole   bool // with On: CI is placed nowhere
}

// point identifies a Failure.
type point struct{ ci, on string }

func (f Failure) point() point { return point{f.CI, f.On} }

// Whole makes failures of whole CIs.
func Whole(ids ...string) []Failure {
	out := make([]Failure, len(ids))
	for i, id := range ids {
		out[i] = Failure{CI: id}
	}
	return out
}

// split separates failures of whole CIs from those of a CI on another.
func split(fs []Failure) (whole []string, on []Failure) {
	for _, f := range fs {
		if f.On == "" {
			whole = append(whole, f.CI)
		} else {
			on = append(on, f)
		}
	}
	return whole, on
}

// down is what is already down before a failure: CIs, and members of one
// CI's groups (a point with on), each mapped to the assumed failure behind
// it. The zero value is nothing.
type down struct {
	cis     map[string]point
	members map[point]point
}

// member returns the assumed failure that has m down as a member of ci.
func (d down) member(ci, m string) (point, bool) {
	if p, ok := d.cis[m]; ok {
		return p, true
	}
	p, ok := d.members[point{ci, m}]
	return p, ok
}

// walker caches the edges of each CI it has loaded, so the two passes of
// Impact read each part of the graph once.
type walker struct {
	src    Source
	filter Filter
	edges  map[string][]Edge // CI ID → edges touching it
}

func newWalker(src Source, f Filter) *walker {
	return &walker{src: src, filter: f, edges: map[string][]Edge{}}
}

// load makes sure the edges of every CI in ids are cached.
func (w *walker) load(ctx context.Context, ids []string) error {
	var need []string
	needed := map[string]bool{}
	for _, id := range ids {
		if _, ok := w.edges[id]; !ok && !needed[id] {
			need = append(need, id)
			needed[id] = true
		}
	}
	if len(need) == 0 {
		return nil
	}
	es, err := w.src.EdgesTouching(ctx, need, w.filter)
	if err != nil {
		return err
	}
	for _, id := range need {
		w.edges[id] = []Edge{}
	}
	for _, e := range es {
		for _, end := range []string{e.From, e.To} {
			if needed[end] {
				w.edges[end] = append(w.edges[end], e)
			}
		}
	}
	return nil
}

// spread returns the CIs a failure of id affects across e, and how (the
// relationship as read from the affected CI), or "" if it does not spread.
func spread(e Edge, id string, modes []string) (other, rel string) {
	if !slices.Contains(modes, e.Mode) {
		return "", ""
	}
	if e.To == id && (e.Direction == DirToFrom || e.Direction == DirBoth) {
		return e.From, e.Type
	}
	if e.From == id && (e.Direction == DirFromTo || e.Direction == DirBoth) {
		return e.To, e.InverseName
	}
	return "", ""
}

// bfs walks from starts across edges whose impact rule spreads with one of
// modes, up to maxDepth hops, and returns every CI reached (starts
// excluded) with its depth and the edge it was first reached by. A failure
// on another CI reaches its own CI in one hop.
func (w *walker) bfs(ctx context.Context, failures []Failure, modes []string, maxDepth int) (map[string]Affected, error) {
	starts, on := split(failures)
	seen := map[string]bool{}
	for _, s := range starts {
		seen[s] = true
	}
	out := map[string]Affected{}
	frontier := slices.Clone(starts)
	for depth := 1; depth <= maxDepth && (len(frontier) > 0 || (depth == 1 && len(on) > 0)); depth++ {
		if err := w.load(ctx, frontier); err != nil {
			return nil, err
		}
		var next []string
		if depth == 1 {
			for _, f := range on {
				if !seen[f.CI] {
					seen[f.CI] = true
					out[f.CI] = Affected{CI: f.CI, Depth: 1, Via: f.Via}
					next = append(next, f.CI)
				}
			}
		}
		for _, id := range frontier {
			for _, e := range w.edges[id] {
				other, rel := spread(e, id, modes)
				if other == "" || seen[other] {
					continue
				}
				seen[other] = true
				out[other] = Affected{CI: other, Depth: depth, Via: Via{Relationship: rel, CI: id}}
				next = append(next, other)
			}
		}
		frontier = next
	}
	return out, nil
}

// fullBFS is bfs over full edges, plus redundant groups: a CI that edges
// of a redundant type reach is fully affected once every CI it reaches
// through edges of that type (its members) is, at one hop more than the
// deepest of them. A group is checked again whenever the walk runs out,
// since its last member may be reached by a longer chain. A failure on
// another CI counts as that member of its CI being down (see Failure).
//
// before holds what is already fully down before this failure (reported
// failures and what they take down): a member in it counts as down, and
// the reported failures that made a difference to a group are added to
// used. origin maps each CI down to the failure behind it.
func (w *walker) fullBFS(ctx context.Context, failures []Failure, maxDepth int, before down, used map[point]bool) (out map[string]Affected, groupsOf map[string][]Group, origin map[string]point, err error) {
	starts, on := split(failures)
	depth := map[string]int{}
	origin = map[string]point{}
	for _, s := range starts {
		depth[s] = 0
		origin[s] = point{s, ""}
	}
	out = map[string]Affected{}
	type group struct{ ci, typ string }
	pending := map[group]bool{}
	seen := map[group]bool{}
	frontier := slices.Clone(starts)
	failedOn := map[point]Failure{}
	onCIs := make([]string, len(on))
	for i, f := range on {
		failedOn[f.point()] = f
		onCIs[i] = f.CI
	}
	if err := w.load(ctx, onCIs); err != nil {
		return nil, nil, nil, err
	}
	for _, f := range on {
		linked, full := false, false
		for _, e := range w.edges[f.CI] {
			if e.From != f.On && e.To != f.On {
				continue
			}
			linked = true
			if other, _ := spread(e, f.On, []string{ModeRedundant}); other == f.CI {
				pending[group{f.CI, e.Type}] = true
				seen[group{f.CI, e.Type}] = true
			}
			if other, _ := spread(e, f.On, []string{ModeFull}); other == f.CI {
				full = true
			}
		}
		if _, done := depth[f.CI]; !done && (full || (!linked && f.Sole)) {
			depth[f.CI] = 1
			origin[f.CI] = f.point()
			out[f.CI] = Affected{CI: f.CI, Depth: 1, Via: f.Via}
			frontier = append(frontier, f.CI)
		}
	}
	// One pass at least: a failure on another CI may leave only groups to
	// check.
	for pass := 0; pass == 0 || len(frontier) > 0; pass++ {
		for len(frontier) > 0 {
			if err := w.load(ctx, frontier); err != nil {
				return nil, nil, nil, err
			}
			var next []string
			for _, id := range frontier {
				if depth[id] >= maxDepth {
					continue
				}
				for _, e := range w.edges[id] {
					if other, _ := spread(e, id, []string{ModeRedundant}); other != "" {
						if _, done := depth[other]; !done {
							pending[group{other, e.Type}] = true
						}
						seen[group{other, e.Type}] = true
						continue
					}
					other, rel := spread(e, id, []string{ModeFull})
					if _, done := depth[other]; other == "" || done {
						continue
					}
					depth[other] = depth[id] + 1
					origin[other] = origin[id]
					out[other] = Affected{CI: other, Depth: depth[other], Via: Via{Relationship: rel, CI: id}}
					next = append(next, other)
				}
			}
			slices.Sort(next)
			frontier = next
		}
		// Groups whose members are now all affected.
		groups := make([]group, 0, len(pending))
		for g := range pending {
			groups = append(groups, g)
		}
		slices.SortFunc(groups, func(a, b group) int { return cmp.Or(cmp.Compare(a.ci, b.ci), cmp.Compare(a.typ, b.typ)) })
		if err := w.load(ctx, func() []string {
			ids := make([]string, len(groups))
			for i, g := range groups {
				ids[i] = g.ci
			}
			return ids
		}()); err != nil {
			return nil, nil, nil, err
		}
		for _, g := range groups {
			if _, done := depth[g.ci]; done {
				delete(pending, g)
				continue
			}
			deepest, via, from, all := -1, Via{}, point{}, true
			var assumed []point
			for _, m := range w.members(g.ci, g.typ) {
				d, isDown := depth[m.ci]
				f, isOn := failedOn[point{g.ci, m.ci}]
				was, wasDown := before.member(g.ci, m.ci)
				switch {
				case isDown:
					if d > deepest || (d == deepest && m.ci < via.CI) {
						deepest, via, from = d, Via{Relationship: m.rel, CI: m.ci}, origin[m.ci]
					}
				case isOn:
					if deepest < 0 {
						deepest, via, from = 0, f.Via, f.point()
					}
				case wasDown:
					assumed = append(assumed, was)
				default:
					all = false
				}
			}
			if !all || deepest < 0 || deepest+1 > maxDepth {
				continue
			}
			for _, a := range assumed {
				used[a] = true
			}
			delete(pending, g)
			depth[g.ci] = deepest + 1
			origin[g.ci] = from
			out[g.ci] = Affected{CI: g.ci, Depth: deepest + 1, Via: via}
			frontier = append(frontier, g.ci)
		}
		slices.Sort(frontier)
	}
	groupsOf = map[string][]Group{}
	for g := range seen {
		ms := w.members(g.ci, g.typ)
		if len(ms) == 0 {
			continue
		}
		gr := Group{Relationship: ms[0].rel, Members: len(ms)}
		for _, m := range ms {
			_, isDown := depth[m.ci]
			_, isOn := failedOn[point{g.ci, m.ci}]
			if was, wasDown := before.member(g.ci, m.ci); isDown || isOn {
				gr.Down++
			} else if wasDown {
				gr.Down++
				used[was] = true
			}
		}
		groupsOf[g.ci] = append(groupsOf[g.ci], gr)
	}
	for _, gs := range groupsOf {
		slices.SortFunc(gs, func(a, b Group) int { return cmp.Compare(a.Relationship, b.Relationship) })
	}
	return out, groupsOf, origin, nil
}

// member is one member of a redundant group: a CI whose failure spreads
// to the group's CI across an edge of the group's type, and that
// relationship as read from the group's CI.
type member struct{ ci, rel string }

// members lists the members of ci's redundant group of type typ, by CI
// ID. ci's edges must be loaded.
func (w *walker) members(ci, typ string) []member {
	var out []member
	for _, e := range w.edges[ci] {
		if e.Type != typ {
			continue
		}
		for _, m := range []string{e.From, e.To} {
			if m == ci || slices.ContainsFunc(out, func(x member) bool { return x.ci == m }) {
				continue
			}
			if other, rel := spread(e, m, []string{ModeRedundant}); other == ci {
				out = append(out, member{m, rel})
			}
		}
	}
	slices.SortFunc(out, func(a, b member) int { return cmp.Compare(a.ci, b.ci) })
	return out
}

// Impact lists the CIs a failure (or a change) of the start CIs affects.
// A CI is affected fully when a chain of edges with mode full reaches it,
// where a redundant edge counts as full once every member it groups is
// fully affected (every node of a cluster); otherwise it is degraded when
// some chain reaches it at all, through degraded edges or a redundant
// group with members left. Edges with mode none or direction none never
// spread. maxDepth 0 means DefaultMaxDepth. The result is by depth, then
// CI ID.
func Impact(ctx context.Context, src Source, starts []string, f Filter, maxDepth int) ([]Affected, error) {
	out, _, err := ImpactAssuming(ctx, src, Whole(starts...), nil, f, maxDepth)
	return out, err
}

// ImpactAssuming is Impact with other failures already there (an NMS
// reported them): what they take down fully counts as down when
// a redundant group is checked, so the second node of a pair failing takes
// the pair down. A CI they had already taken down is marked AlreadyDown.
// used lists the assumed failures that changed the answer (a group member
// counted down because of them), by CI and On. Starts are never assumed.
// The CI of a start on another CI is in the result: degraded, or fully
// affected when that was its last member.
func ImpactAssuming(ctx context.Context, src Source, starts, assumed []Failure, f Filter, maxDepth int) (out []Affected, used []Failure, err error) {
	maxDepth, err = depthLimit(maxDepth)
	if err != nil {
		return nil, nil, err
	}
	w := newWalker(src, f)
	before, err := w.downBefore(ctx, starts, assumed, maxDepth)
	if err != nil {
		return nil, nil, err
	}
	usedSet := map[point]bool{}
	full, groups, _, err := w.fullBFS(ctx, starts, maxDepth, before, usedSet)
	if err != nil {
		return nil, nil, err
	}
	reached, err := w.bfs(ctx, starts, []string{ModeFull, ModeDegraded, ModeRedundant}, maxDepth)
	if err != nil {
		return nil, nil, err
	}
	out = make([]Affected, 0, len(reached))
	for id, a := range reached {
		if fa, ok := full[id]; ok {
			a = fa
			a.Impact = ModeFull
		} else {
			a.Impact = ModeDegraded
		}
		a.Groups = groups[id]
		_, a.AlreadyDown = before.cis[id]
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b Affected) int { return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(a.CI, b.CI)) })
	for _, a := range assumed {
		if usedSet[a.point()] {
			delete(usedSet, a.point())
			used = append(used, a)
		}
	}
	slices.SortFunc(used, func(a, b Failure) int { return cmp.Or(cmp.Compare(a.CI, b.CI), cmp.Compare(a.On, b.On)) })
	return out, used, nil
}

// downBefore works out what the assumed failures take down fully (the
// assumed ones included, starts left out), each with the assumed failure
// behind it.
func (w *walker) downBefore(ctx context.Context, starts, assumed []Failure, maxDepth int) (down, error) {
	var held []Failure
	seen := map[point]bool{}
	for _, s := range starts {
		seen[s.point()] = true
	}
	for _, a := range assumed {
		if !seen[a.point()] {
			seen[a.point()] = true
			held = append(held, a)
		}
	}
	if len(held) == 0 {
		return down{}, nil
	}
	slices.SortFunc(held, func(a, b Failure) int { return cmp.Or(cmp.Compare(a.CI, b.CI), cmp.Compare(a.On, b.On)) })
	_, _, origin, err := w.fullBFS(ctx, held, maxDepth, down{}, map[point]bool{})
	if err != nil {
		return down{}, err
	}
	out := down{cis: origin, members: map[point]point{}}
	for _, h := range held {
		if h.On != "" {
			out.members[h.point()] = h.point()
		}
	}
	return out, nil
}

// Path finds a shortest chain of relationships between two CIs, following
// edges either way regardless of impact rules, up to maxDepth hops (0
// means DefaultMaxDepth). It returns nil when there is none within reach,
// and an empty path when from and to are the same CI.
func Path(ctx context.Context, src Source, from, to string, f Filter, maxDepth int) ([]Hop, error) {
	maxDepth, err := depthLimit(maxDepth)
	if err != nil {
		return nil, err
	}
	if from == to {
		return []Hop{}, nil
	}
	w := newWalker(src, f)
	prev := map[string]Hop{from: {}}
	frontier := []string{from}
	for depth := 1; depth <= maxDepth && len(frontier) > 0; depth++ {
		if err := w.load(ctx, frontier); err != nil {
			return nil, err
		}
		var next []string
		for _, id := range frontier {
			// Edges in a fixed order, so the same graph gives the same path.
			es := slices.Clone(w.edges[id])
			slices.SortFunc(es, func(a, b Edge) int {
				return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
			})
			for _, e := range es {
				h := Hop{From: id, Relationship: e.Type, To: e.To}
				if e.To == id {
					h = Hop{From: id, Relationship: e.InverseName, To: e.From}
				}
				if _, ok := prev[h.To]; ok {
					continue
				}
				prev[h.To] = h
				if h.To == to {
					return unwind(prev, from, to), nil
				}
				next = append(next, h.To)
			}
		}
		slices.Sort(next)
		frontier = next
	}
	return nil, nil
}

func unwind(prev map[string]Hop, from, to string) []Hop {
	var out []Hop
	for id := to; id != from; id = prev[id].From {
		out = append(out, prev[id])
	}
	slices.Reverse(out)
	return out
}

// Nearby is one CI that Around reached. Upstream says a failure or change
// of it reaches a start CI by the impact rules (so it may have caused what
// is seen there); the others are direct neighbours, or (with all) reached
// by any edge.
type Nearby struct {
	CI       string `json:"ci"`
	Depth    int    `json:"depth"`
	Via      Via    `json:"via"`
	Upstream bool   `json:"upstream"`
}

// cause returns the CI across e whose failure would affect id, and the
// relationship as read from that CI, or "" if a failure doesn't spread
// that way. The reverse of spread.
func cause(e Edge, id string) (other, rel string) {
	if e.Mode != ModeFull && e.Mode != ModeDegraded && e.Mode != ModeRedundant {
		return "", ""
	}
	if e.From == id && (e.Direction == DirToFrom || e.Direction == DirBoth) {
		return e.To, e.InverseName
	}
	if e.To == id && (e.Direction == DirFromTo || e.Direction == DirBoth) {
		return e.From, e.Type
	}
	return "", ""
}

// Around lists the CIs near the start CIs whose changes may explain what is
// seen there: every CI whose
// failure or change reaches a start CI by the impact rules, up to maxDepth
// hops (the hypervisor of a VM, the database an application depends on),
// plus the start CIs' direct neighbours (what runs on a host). With all,
// every CI within maxDepth hops along any edge either way instead. maxDepth
// 0 means DefaultMaxDepth. The result is by depth, then CI ID; starts are
// left out.
func Around(ctx context.Context, src Source, starts []string, f Filter, maxDepth int, all bool) ([]Nearby, error) {
	maxDepth, err := depthLimit(maxDepth)
	if err != nil {
		return nil, err
	}
	w := newWalker(src, f)
	seen := map[string]bool{}
	for _, s := range starts {
		seen[s] = true
	}
	out := map[string]Nearby{}
	frontier := slices.Clone(starts)
	for depth := 1; depth <= maxDepth && len(frontier) > 0; depth++ {
		if err := w.load(ctx, frontier); err != nil {
			return nil, err
		}
		var next []string
		for _, id := range frontier {
			for _, e := range w.edges[id] {
				other, rel := cause(e, id)
				upstream := other != ""
				if !upstream && all {
					other, rel = e.To, e.InverseName
					if e.To == id {
						other, rel = e.From, e.Type
					}
				}
				if other == "" || seen[other] {
					continue
				}
				seen[other] = true
				out[other] = Nearby{CI: other, Depth: depth, Via: Via{Relationship: rel, CI: id}, Upstream: upstream}
				next = append(next, other)
			}
		}
		slices.Sort(next)
		frontier = next
	}
	// Direct neighbours that are not upstream: what runs on or links to a
	// start CI. Not followed further.
	if !all {
		for _, id := range starts {
			for _, e := range w.edges[id] {
				other, rel := e.To, e.InverseName
				if e.To == id {
					other, rel = e.From, e.Type
				}
				if seen[other] {
					continue
				}
				seen[other] = true
				out[other] = Nearby{CI: other, Depth: 1, Via: Via{Relationship: rel, CI: id}}
			}
		}
	}
	list := make([]Nearby, 0, len(out))
	for _, n := range out {
		list = append(list, n)
	}
	slices.SortFunc(list, func(a, b Nearby) int { return cmp.Or(cmp.Compare(a.Depth, b.Depth), cmp.Compare(a.CI, b.CI)) })
	return list, nil
}
