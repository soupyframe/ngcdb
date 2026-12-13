// SPDX-License-Identifier: AGPL-3.0-only

// Known errors (GET /api/known-errors): a problem whose cause,
// workaround or solution is known, and the CIs it affects: the team's
// knowledge base. Never deleted: retired.

export interface CIRef { id: string; type: string; name: string; status: string }

export interface KnownError {
  id: string;
  ref: string; // KE-000012
  title: string;
  status: Status;
  symptoms: string;
  cause: string;
  workaround: string;
  solution: string;
  problem_ref: string;
  fix_ref: string;
  ci_ids: string[];
  cis: CIRef[];
  created_at: string;
  updated_at: string;
}

export type Status = 'open' | 'workaround' | 'fixed' | 'retired';

export const STATUSES: [Status, string][] = [
  ['open', 'Open'],
  ['workaround', 'Workaround'],
  ['fixed', 'Fixed'],
  ['retired', 'Retired'],
];

export const STATUS_HELP: Record<Status, string> = {
  open: 'Cause or workaround still being found.',
  workaround: 'A workaround is known; the fix is not in yet.',
  fixed: 'The solution is in. Kept for reference.',
  retired: 'No longer relevant.',
};

export function statusLabel(s: string): string {
  return STATUSES.find(([v]) => v === s)?.[1] || s;
}

// Views of the list: current (all but retired, the default: a knowledge
// base keeps fixed ones), unresolved (open or workaround), retired, all.
export type View = 'current' | 'unresolved' | 'retired' | 'all';

export const VIEWS: [View, string][] = [['current', 'Current'], ['unresolved', 'Unresolved'], ['retired', 'Retired'], ['all', 'All']];

const VIEW_STATUS: Record<View, string> = { current: 'open,workaround,fixed', unresolved: 'open,workaround', retired: 'retired', all: '' };

export function viewOf(v: string | null): View {
  return VIEWS.some(([x]) => x === v) ? (v as View) : 'current';
}

export function listPath(view: View): string {
  const st = VIEW_STATUS[view];
  return '/known-errors?' + new URLSearchParams(st ? { status: st, limit: '1000' } : { limit: '1000' });
}

export const UI_SOURCE = 'ui';
