// SPDX-License-Identifier: AGPL-3.0-only

// The CI page's data, as the API returns it, and the rules it is read by.
import { impactModeKey, type RelType } from '../schema';

export interface Stored { value: unknown; source: string; updated_at: string }
export interface AttrState { intended?: Stored; observed?: Stored; other_sources?: (Stored & { kind: string })[] }
export interface Drift { key: string; observed_key: string; intended: unknown; observed: unknown }

export interface CI {
  id: string;
  type: string;
  name: string;
  status: string;
  owner?: string;
  tags?: string[];
  created_at: string;
  updated_at: string;
  attributes?: Record<string, AttrState>;
  drift?: Drift[];
}

export interface CILink { id: string; type: string; name: string; status: string }

export interface Rel {
  id: string;
  type: string;
  from_ci: string;
  to_ci: string;
  kind: 'intended' | 'observed';
  source: string;
  attributes?: Record<string, unknown> | null;
  last_seen?: string;
}

export interface Compliance { policies: { policy: string; description?: string; severity?: string; compliant: boolean; failed: { require: string; value: unknown }[] }[] }
export interface EdgePair { from: CILink; to: CILink; rules?: string[]; guessed?: boolean }
export interface EdgeDrift { relationships: { relationship: string; undeclared: EdgePair[]; unseen: EdgePair[]; warnings: string[] }[] }

export interface Change {
  id: number;
  at: string;
  actor: string;
  source: string;
  entity: string;
  entity_id: string;
  op: string;
  ci_ids?: string[];
  diff: { field: string; kind?: string; source?: string; old?: unknown; new?: unknown }[];
}

// relLabel is a relationship as read from this CI: its name going out,
// its inverse name coming in.
export function relLabel(r: Rel, ciId: string, rt: RelType | undefined): string {
  if (r.from_ci === ciId) return r.type;
  return rt?.inverse_name || r.type + ' (inverse)';
}

export const words = (s: string) => s.replace(/_/g, ' ');

// edgeMode is the impact mode an edge spreads: its own impact-mode
// attribute if it sets one, else its type's.
export function edgeMode(r: Rel, rt: RelType | undefined): string {
  const key = impactModeKey(rt);
  const own = key && r.attributes ? r.attributes[key] : undefined;
  return typeof own === 'string' ? own : rt?.impact?.mode || 'none';
}

export type Band = 'up' | 'down' | 'none';

// bandsOf says which side of the CI an edge sits on, by its type's impact
// rule: up (a failure of the other end reaches this CI), down (a failure
// here reaches the other end), or none.
export function bandsOf(r: Rel, ciId: string, rt: RelType | undefined): Band[] {
  const out = r.from_ci === ciId;
  const imp = rt?.impact || {};
  const dir = imp.mode === 'none' ? 'none' : imp.direction || 'none';
  const up = dir === 'both' || (out ? dir === 'to_from' : dir === 'from_to');
  const down = dir === 'both' || (out ? dir === 'from_to' : dir === 'to_from');
  const b: Band[] = [];
  if (up) b.push('up');
  if (down) b.push('down');
  return b.length ? b : ['none'];
}

// effective is the value a CI has for a key: intended, else observed (the
// rule config matching and facts use).
export function effective(st: AttrState | undefined): unknown {
  if (!st) return undefined;
  if (st.intended) return st.intended.value;
  return st.observed?.value;
}

// lastObserved is when any collector last wrote an observed value.
export function lastObserved(ci: CI): string | undefined {
  let best: string | undefined;
  for (const st of Object.values(ci.attributes || {})) {
    const at = st.observed?.updated_at;
    if (at && (!best || at > best)) best = at;
  }
  return best;
}

// The ?at= section names of the plain-JS page, mapped to the tab that
// holds each now, so old links keep working.
export type Tab = 'overview' | 'relationships' | 'impact' | 'changes' | 'more';
export function tabOf(at: string | null): Tab {
  switch (at) {
    case 'relationships': case 'edge-drift': return 'relationships';
    case 'impact': return 'impact';
    case 'changes': case 'history': return 'changes';
    case 'config': case 'packages': return 'more';
    default: return 'overview';
  }
}

// The changes around a CI (GET /api/cis/{id}/changes): the CIs near it,
// each with how it was reached, and the change_log rows touching them.
export interface NearbyCI { ci: CILink; depth: number; upstream: boolean; via?: { relationship: string; ci: string } }
export interface NearbyChange extends Change { touches: string[] }
export interface ChangesAround {
  since: string;
  until?: string;
  cis: NearbyCI[];
  changes: NearbyChange[];
  truncated: boolean;
}

// nearbyOnly keeps the changes that touch a CI other than ciId: the ones
// touching only it are in its own history (a relationship between the
// two touches both, so it stays).
export function nearbyOnly<T extends { touches: string[] }>(changes: T[], ciId: string): T[] {
  return changes.filter((e) => e.touches.some((id) => id !== ciId));
}

// reachedText says how a nearby CI is reached: "upstream: runs on hv-01"
// (its failure or change can reach this CI by the impact rules) or
// "linked: …" (a direct neighbour, or any link with around=all).
export function reachedText(n: NearbyCI, names: Map<string, { name: string }>): string {
  if (n.depth === 0) return 'this CI';
  const from = n.via ? names.get(n.via.ci)?.name || 'another CI' : '';
  return (n.upstream ? 'upstream' : 'linked') + (n.via ? ': ' + words(n.via.relationship) + ' ' + from : '');
}
