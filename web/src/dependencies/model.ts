// SPDX-License-Identifier: AGPL-3.0-only

// Edge drift (GET /api/edge-drift) as the dependency review reads it: the
// pairs each relationship type's roll-up rules find with no intended edge
// (undeclared), those a person dismissed (dismissal queue "dependency"),
// and intended edges nothing confirms (unseen). Nothing here knows a
// relationship or CI type: the rules and the types are the server's data.
import type { CILink } from '../ci/model';
import type { Dismissal } from '../proposals/model';

export const QUEUE = 'dependency';

export interface Hop { from: CILink; relationship: string; to: CILink }

export interface Pair {
  key: string; // the pair's key in the dismissal queue
  from: CILink;
  to: CILink;
  rules: string[];
  // the sources reporting the edge itself (rule "observed")
  sources?: string[];
  // what named the CI the rule attributed the traffic to (a process)
  matched?: string[];
  // nothing reported names it, so the rule took every candidate
  guessed?: boolean;
  path: Hop[];
}

// An observed edge whose values name no CI it could be attributed to.
export interface Unmatched { from: CILink; to: CILink; attribute: string; values: string[] }

// OBSERVED is the rule name of an edge a collector reports directly.
export const OBSERVED = 'observed';

// foundBy says how the rules found a pair: "found by the application rule", or,
// for an edge reported as it is, which sources report it.
export function foundBy(p: Pair): string[] {
  return p.rules.map((r) => r === OBSERVED
    ? 'reported directly by ' + (p.sources?.length ? p.sources.join(' and ') : 'a collector')
    : 'found by the ' + r + ' rule');
}

export interface DismissedPair extends Pair { dismissal: Dismissal }

export interface DriftSet {
  relationship: string;
  undeclared: Pair[];
  dismissed?: DismissedPair[]; // absent from a server older than the queue
  unseen: { from: CILink; to: CILink }[];
  unmatched?: Unmatched[]; // absent from an older server
  warnings: string[];
}

export interface Drift { relationships: DriftSet[] }

// A pair with the relationship type it would be declared as.
export interface Row extends Pair { relationship: string }
export interface DismissedRow extends DismissedPair { relationship: string }
export interface UnseenRow { key: string; relationship: string; from: CILink; to: CILink }

export function dependencyKey(relationship: string, from: string, to: string): string {
  return relationship + '/' + from + '/' + to;
}

// parseKey reads a dismissal's key back; null if it isn't a pair's.
export function parseKey(key: string): { relationship: string; from: string; to: string } | null {
  const p = key.split('/');
  return p.length === 3 ? { relationship: p[0], from: p[1], to: p[2] } : null;
}

// Rules named like the infra pack's broadest ends come first: a dependency
// between services matters more than one between applications, and both
// more than one only observed directly. Any other rule sorts by name after.
const RULE_ORDER = ['service', 'application', 'observed'];

export function ruleRank(rules: string[]): number {
  const ranks = rules.map((r) => RULE_ORDER.indexOf(r)).filter((i) => i >= 0);
  return ranks.length ? Math.min(...ranks) : RULE_ORDER.length;
}

function byRank(a: { rules: string[]; relationship: string; from: CILink; to: CILink }, b: typeof a): number {
  return ruleRank(a.rules) - ruleRank(b.rules)
    || a.relationship.localeCompare(b.relationship)
    || a.from.name.localeCompare(b.from.name)
    || a.to.name.localeCompare(b.to.name);
}

export function undeclaredRows(d: Drift | null): Row[] {
  return (d?.relationships || []).flatMap((s) => s.undeclared.map((p) => ({ ...p, relationship: s.relationship }))).sort(byRank);
}

export function dismissedRows(d: Drift | null): DismissedRow[] {
  return (d?.relationships || []).flatMap((s) => (s.dismissed || []).map((p) => ({ ...p, relationship: s.relationship }))).sort(byRank);
}

export function unseenRows(d: Drift | null): UnseenRow[] {
  return (d?.relationships || []).flatMap((s) => s.unseen.map((u) => ({
    ...u, relationship: s.relationship, key: dependencyKey(s.relationship, u.from.id, u.to.id),
  }))).sort((a, b) => byRank({ ...a, rules: [] }, { ...b, rules: [] }));
}

// unmatchedRows lists each unmatched edge once, whatever rules read it.
export function unmatchedRows(d: Drift | null): Unmatched[] {
  const byEdge = new Map<string, Unmatched>();
  for (const s of d?.relationships || []) for (const u of s.unmatched || []) byEdge.set(u.from.id + '/' + u.to.id, u);
  return [...byEdge.values()].sort((a, b) => a.from.name.localeCompare(b.from.name) || a.to.name.localeCompare(b.to.name));
}

// undeclaredCount is the menu's count.
export function undeclaredCount(d: Drift | null): number {
  return (d?.relationships || []).reduce((n, s) => n + s.undeclared.length, 0);
}

// leftover lists the queue's dismissals whose pair the rules no longer
// find (nothing to hide now; a pair seen again stays hidden).
export function leftover(all: Dismissal[], d: Drift | null): Dismissal[] {
  const shown = new Set(dismissedRows(d).map((r) => r.dismissal.id));
  return all.filter((x) => !shown.has(x.id));
}
