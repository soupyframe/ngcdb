// SPDX-License-Identifier: AGPL-3.0-only

// The audit log as GET /api/audit-log returns it (internal/store.AuditPage),
// the filters of its page, and how its objects are named and linked.
import { words, type Change } from '../ci/model';
import { policyHref } from '../compliance/parts';
import { keyLabel } from '../schema';

export interface AuditObject {
  entity: string;
  id: string;
  name: string; // '' when nothing says any more
  type?: string;
  from?: string;
  to?: string;
  gone: boolean;
}

export interface AuditPage {
  changes: Change[];
  objects: AuditObject[];
  next: number | null;
  searched_to?: string;
  hidden: string[];
}

// Entities are what a change can be about, as change_log names them.
export interface Entity { id: string; one: string; many: string; admin?: boolean }
export const ENTITIES: Entity[] = [
  { id: 'ci', one: 'CI', many: 'CIs' },
  { id: 'relationship', one: 'relationship', many: 'Relationships' },
  { id: 'ci_type', one: 'CI type', many: 'CI types' },
  { id: 'relationship_type', one: 'relationship type', many: 'Relationship types' },
  { id: 'config_context', one: 'config context', many: 'Config contexts' },
  { id: 'policy', one: 'policy', many: 'Policies' },
  { id: 'vlan', one: 'VLAN', many: 'VLANs' },
  { id: 'ip_prefix', one: 'prefix', many: 'Prefixes' },
  { id: 'ip_address', one: 'address record', many: 'Address records' },
  { id: 'ip_range', one: 'address range', many: 'Address ranges' },
  { id: 'change_request', one: 'change request', many: 'Change requests' },
  { id: 'known_error', one: 'known error', many: 'Known errors' },
  { id: 'dismissal', one: 'dismissal', many: 'Dismissals' },
  { id: 'seen_address', one: 'seen address', many: 'Seen addresses' },
  { id: 'api_token', one: 'token', many: 'Tokens', admin: true },
  { id: 'app_user', one: 'person', many: 'People', admin: true },
  { id: 'session', one: 'session', many: 'Sessions', admin: true },
];

export function entityLabel(id: string): string {
  return ENTITIES.find((e) => e.id === id)?.one || words(id);
}

export const OPS: [string, string][] = [['', 'any'], ['create', 'created'], ['update', 'changed'], ['delete', 'deleted']];

// opText is what happened to the object. A token is never deleted and a
// session is only logged when it ends: both show as revoked.
export function opText(c: Change): string {
  if (c.diff.some((d) => d.field === 'revoked_at' && d.new)) return 'Revoked';
  if (c.op === 'delete') return 'Deleted';
  return c.op === 'create' ? 'Created' : 'Changed';
}

export const key = (entity: string, id: string) => entity + '/' + id;
export type Objects = Map<string, AuditObject>;

// objectName names an object; a relationship by its ends.
export function objectName(o: AuditObject | undefined, objects: Objects): string {
  if (!o) return '';
  if (o.entity === 'relationship') {
    const end = (id?: string) => (id ? objects.get(key('ci', id))?.name : '') || 'a CI';
    return o.type ? end(o.from) + ' ' + words(o.type) + ' ' + end(o.to) : '';
  }
  return o.name;
}

// dismissalHref is the page listing a queue's dismissals; the audit log
// names one "<queue>: <key>".
function dismissalHref(name: string): string {
  if (name.startsWith('dependency: ')) return '#/dependencies?view=dismissed';
  if (name.startsWith('unseen: ')) return '#/ipam/unseen?view=kept';
  return '#/proposals?view=dismissed';
}

// objectHref is the object's page, or its row in a list; '' for one with
// no page (a gone one, a relationship type, a session).
export function objectHref(o: AuditObject | undefined): string {
  if (!o) return '';
  if (o.entity === 'relationship') return o.from ? '#/cis/' + o.from + '?at=relationships' : '';
  if (o.gone) return '';
  const sel = encodeURIComponent(o.id);
  switch (o.entity) {
    case 'ci': return '#/cis/' + o.id;
    case 'ci_type': return '#/types/' + encodeURIComponent(o.name);
    case 'config_context': return '#/contexts/' + encodeURIComponent(o.name);
    case 'policy': return policyHref(o.name);
    case 'vlan': return '#/ipam/vlans?sel=' + sel;
    case 'ip_prefix': return '#/ipam/prefixes?sel=' + sel;
    case 'ip_address': return '#/ipam/addresses?sel=' + sel;
    case 'ip_range': return '#/ipam/ranges?sel=' + sel;
    case 'change_request': return '#/change-requests?view=all&sel=' + sel;
    case 'known_error': return '#/known-errors?view=all&sel=' + sel;
    case 'dismissal': return dismissalHref(o.name);
    case 'api_token': return '#/tokens?status=any&sel=' + sel;
    case 'app_user': return '#/people?sel=' + sel;
    default: return '';
  }
}

// The page's filters, as they are in its URL.
export interface Filters {
  entity: string;
  entityID: string; // one object; only with entity
  op: string;
  actor: string;
  source: string;
  since: string; // '', a duration ("7d") or a time
  until: string; // '' or a time
}

export function filtersFrom(q: URLSearchParams): Filters {
  const g = (k: string) => q.get(k) || '';
  const entity = ENTITIES.some((e) => e.id === g('entity')) ? g('entity') : '';
  return {
    entity,
    entityID: entity ? g('entity_id') : '',
    op: OPS.some(([o]) => o === g('op')) ? g('op') : '',
    actor: g('actor'),
    source: g('source'),
    since: g('since'),
    until: g('until'),
  };
}

// urlParams is the filters as the page's URL keeps them.
export function urlParams(f: Filters): Record<string, string> {
  return { entity: f.entity, entity_id: f.entityID, op: f.op, actor: f.actor, source: f.source, since: f.since, until: f.until };
}

// actorsFor is the actors a typed name stands for: "user:alice" and
// "token:alice" are one each, as are "cli" and "system"; a bare "alice" may
// be the person or the token.
export function actorsFor(text: string): string[] {
  const t = text.trim();
  if (!t) return [];
  if (/^(user|token):./.test(t) || t === 'cli' || t === 'system') return [t];
  return ['user:' + t, 'token:' + t];
}

// apiQuery is the request for a page of the log.
export function apiQuery(f: Filters, before: number | null): string {
  const q = new URLSearchParams();
  const set = (k: string, v: string) => { if (v) q.append(k, v); };
  set('entity', f.entity);
  set('entity_id', f.entityID);
  set('op', f.op);
  for (const a of actorsFor(f.actor)) set('actor', a);
  set('source', f.source.trim());
  set('since', f.since);
  set('until', f.until);
  if (before !== null) set('before', String(before));
  const s = q.toString();
  return '/audit-log' + (s ? '?' + s : '');
}

// The time choices: none, a length back from now, or a window.
export const WINDOWS: [string, string][] = [['', 'any'], ['1h', 'hour'], ['24h', 'day'], ['7d', 'week'], ['30d', '30 days']];
export const HOURS: Record<string, number> = { '1h': 1, '24h': 24, '7d': 168, '30d': 720 };
export type When = string; // a WINDOWS value, or 'between'

export function whenOf(f: Filters): When {
  if (f.until) return 'between';
  return WINDOWS.some(([w]) => w === f.since) ? f.since : 'between';
}

// localTime is an ISO time as a datetime-local field holds it ('' for
// anything else, such as a duration); isoTime is the way back.
export function localTime(iso: string): string {
  const d = new Date(iso);
  if (!/^\d{4}-/.test(iso) || Number.isNaN(d.getTime())) return '';
  const two = (n: number) => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + two(d.getMonth() + 1) + '-' + two(d.getDate()) + 'T' + two(d.getHours()) + ':' + two(d.getMinutes());
}

export function isoTime(local: string): string {
  const d = new Date(local);
  return local && !Number.isNaN(d.getTime()) ? d.toISOString().replace(/\.000Z$/, 'Z') : '';
}

// fieldLabel reads a change_log field: "attributes.memory_mb" → "memory MB".
const FIELDS: Record<string, string> = {
  ci_id: 'CI', vlan_id: 'VLAN', dns_name: 'DNS name', vid: 'VID', from_ci: 'from', to_ci: 'to', revoked_at: 'revoked', expires_at: 'expires',
};
export function fieldLabel(f: string): string {
  return FIELDS[f] || keyLabel(f.replace(/^attributes\./, ''));
}

// fieldsText names the fields an update touched, three at most.
export function fieldsText(c: Change): string {
  if (c.op !== 'update') return '';
  const fs = [...new Set(c.diff.map((d) => fieldLabel(d.field)))];
  return fs.slice(0, 3).join(', ') + (fs.length > 3 ? ' and ' + (fs.length - 3) + ' more' : '');
}
