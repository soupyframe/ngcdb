// SPDX-License-Identifier: AGPL-3.0-only

// The data the shell shares between pages: the menu's counts, the search
// box and the CI list all read the same snapshot of every CI (one request,
// the API's largest page), kept for a minute and dropped after any write
// made here (Host.changed) or a change of who is signed in.
import { api } from './api';
import type { CI } from '../ci/model';
import type { CIType } from '../schema';
import type { Context } from '../contexts/model';
import type { Me } from '../account/model';
import type { Drift } from '../dependencies/model';

export const CI_LIMIT = 5000; // the API's maximum page size
const CACHE_MS = 60000;

export interface Cached<T> {
  (): Promise<T>;
  clear(): void;
}

export function cache<T>(load: () => Promise<T>, ms = CACHE_MS): Cached<T> {
  let entry: { at: number; promise: Promise<T> } | null = null;
  const get = (() => {
    if (entry && Date.now() - entry.at < ms) return entry.promise;
    const mine = { at: Date.now(), promise: load() };
    entry = mine;
    mine.promise.catch(() => {
      if (entry === mine) entry = null;
    });
    return mine.promise;
  }) as Cached<T>;
  get.clear = () => {
    entry = null;
  };
  return get;
}

export interface Snapshot {
  cis: CI[];
  truncated: boolean;
  byID: Map<string, CI>;
  hay: Map<string, string> | null; // search text per CI id, built on first search
}

export interface ComplianceReport {
  policies?: { failures?: { ci: { id: string } }[] }[];
}

export const allTypes = cache(() => api<CIType[]>('/types').then((ts) => ts.sort((a, b) => a.name.localeCompare(b.name))));
export const allContexts = cache(() => api<Context[]>('/config-contexts'));
export const allCIs = cache(() =>
  api<CI[]>('/cis?limit=' + CI_LIMIT).then((cis): Snapshot => ({
    cis,
    truncated: cis.length >= CI_LIMIT,
    byID: new Map(cis.map((c) => [c.id, c])),
    hay: null,
  })),
);
// Every policy evaluated now; the menu counts the CIs that fail one.
export const allCompliance = cache(() => api<ComplianceReport>('/compliance'));
// Services hosts report that no component claims (placement proposals).
export const allProposals = cache(() => api<{ proposals?: unknown[] }>('/proposals'));
// Dependencies the roll-up rules find that no intended edge declares.
export const allEdgeDrift = cache(() => api<Drift>('/edge-drift'));

// The token or person this tab is signed in as: what they may do decides
// what the shell offers (the server checks every request anyway).
export const whoAmI = cache(() => api<Me>('/me'));

export function clearCaches(): void {
  for (const c of [allTypes, allContexts, allCIs, allCompliance, allProposals, allEdgeDrift, whoAmI]) c.clear();
}

// failingCIs is how many distinct CIs fail at least one policy.
export function failingCIs(report: ComplianceReport): number {
  const ids = new Set<string>();
  for (const p of report.policies || []) for (const f of p.failures || []) ids.add(f.ci.id);
  return ids.size;
}
