// SPDX-License-Identifier: AGPL-3.0-only

// Change requests (GET /api/change-requests): a record of work
// on production and why, the CIs it touches with the outage each expects,
// and its lifecycle. Only a high risk or high impact change waits for the
// manager's approval; others are pre-approved when submitted. Never
// deleted: cancelled.

export type Status = 'draft' | 'submitted' | 'approved' | 'rejected' | 'in_progress' | 'succeeded' | 'failed' | 'cancelled';
export type Level = 'low' | 'medium' | 'high';
export type Outage = 'none' | 'degraded' | 'outage';

// via: the component it was picked as part of (another CI on the CR).
export interface CRCI { ci_id: string; outage: Outage; via?: string; type: string; name: string; status: string }

export interface Conflict {
  id: string;
  ref: string;
  title: string;
  status: Status;
  planned_start: string;
  planned_end: string;
  ci_ids: string[];
}

export interface ChangeRequest {
  id: string;
  ref: string; // CR-000123
  title: string;
  status: Status;
  description: string;
  requester: string;
  implementer: string;
  manager: string;
  risk: Level;
  impact: Level;
  backout_plan: string;
  planned_start: string | null;
  planned_end: string | null;
  decided_by: string;
  decided_at: string | null;
  decision_note: string;
  started_at: string | null;
  ended_at: string | null;
  outcome: string;
  cis: CRCI[];
  needs_approval: boolean;
  pre_approved: boolean;
  conflicts?: Conflict[];
  created_at: string;
  updated_at: string;
}

export const STATUSES: [Status, string][] = [
  ['draft', 'Draft'],
  ['submitted', 'Awaiting approval'],
  ['approved', 'Approved'],
  ['rejected', 'Rejected'],
  ['in_progress', 'In progress'],
  ['succeeded', 'Succeeded'],
  ['failed', 'Failed'],
  ['cancelled', 'Cancelled'],
];

export function statusLabel(s: string): string {
  return STATUSES.find(([v]) => v === s)?.[1] || s;
}

export const LEVELS: [Level, string][] = [['low', 'Low'], ['medium', 'Medium'], ['high', 'High']];

export const OUTAGES: [Outage, string][] = [['none', 'No outage'], ['degraded', 'Degraded'], ['outage', 'Outage']];

export function outageLabel(o: string): string {
  return OUTAGES.find(([v]) => v === o)?.[1] || o;
}

// A move along the lifecycle, as the preview offers it. note: whether it
// takes one ('required' for a failure).
export interface Move { to: Status; label: string; primary?: boolean; danger?: boolean; note?: 'optional' | 'required' }

export function movesOf(c: Pick<ChangeRequest, 'status' | 'needs_approval'>): Move[] {
  const cancel: Move = { to: 'cancelled', label: 'Cancel change', danger: true, note: 'optional' };
  switch (c.status) {
    case 'draft':
      return [{ to: 'submitted', label: c.needs_approval ? 'Submit for approval' : 'Submit', primary: true }, cancel];
    case 'submitted':
      return [
        { to: 'approved', label: 'Approve', primary: true, note: 'optional' },
        { to: 'rejected', label: 'Reject', note: 'optional' },
        { to: 'draft', label: 'Back to draft' },
        cancel,
      ];
    case 'approved':
      return [{ to: 'in_progress', label: 'Start work', primary: true }, cancel];
    case 'rejected':
      return [{ to: 'draft', label: 'Rework as draft', primary: true }, cancel];
    case 'in_progress':
      return [
        { to: 'succeeded', label: 'Succeeded', primary: true, note: 'optional' },
        { to: 'failed', label: 'Failed', danger: true, note: 'required' },
      ];
    default:
      return [];
  }
}

// Views of the list: open (not yet ended, the default), awaiting approval,
// ended, all.
export type View = 'open' | 'approval' | 'ended' | 'all';

export const VIEWS: [View, string][] = [['open', 'Open'], ['approval', 'Awaiting approval'], ['ended', 'Ended'], ['all', 'All']];

const VIEW_STATUS: Record<View, string> = {
  open: 'draft,submitted,approved,in_progress',
  approval: 'submitted',
  ended: 'rejected,succeeded,failed,cancelled',
  all: '',
};

export function viewOf(v: string | null): View {
  return VIEWS.some(([x]) => x === v) ? (v as View) : 'open';
}

export function inView(v: View, s: Status): boolean {
  return v === 'all' || VIEW_STATUS[v].split(',').includes(s);
}

export function listPath(view: View): string {
  const st = VIEW_STATUS[view];
  return '/change-requests?' + new URLSearchParams(st ? { status: st, limit: '1000' } : { limit: '1000' });
}

// toLocalInput turns an ISO time into a datetime-local value in the
// browser's time zone; fromLocalInput turns it back ('' stays '').
export function toLocalInput(iso: string | null): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  const p = (n: number) => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' + p(d.getHours()) + ':' + p(d.getMinutes());
}

export function fromLocalInput(v: string): string {
  if (!v) return '';
  const d = new Date(v);
  return isNaN(d.getTime()) ? '' : d.toISOString();
}

// windowText says when a change is planned, briefly.
export function windowText(start: string | null, end: string | null): string {
  if (!start || !end) return 'not planned yet';
  const s = new Date(start);
  const e = new Date(end);
  const day = (d: Date) => d.toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
  const time = (d: Date) => d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
  return day(s) + ' ' + time(s) + ' – ' + (day(s) === day(e) ? '' : day(e) + ' ') + time(e);
}

export const UI_SOURCE = 'ui';
