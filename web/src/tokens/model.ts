// SPDX-License-Identifier: AGPL-3.0-only

// API tokens as GET /api/tokens lists them (internal/store.TokenInfo), and
// the kinds of access a token can have, as the Tokens pages name them.
export const UI_SOURCE = 'ui';
export const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export interface Grant {
  source: string;
  more_sources?: string[]; // a collector's other sources
  scope?: Record<string, string>;
  types?: string[] | null;
}

export interface Token {
  id: string;
  name: string;
  scopes: string[];
  created_at: string;
  expires_at?: string;
  last_used_at?: string;
  revoked_at?: string;
  grant?: Grant;
}

export type Access = 'read' | 'write' | 'admin' | 'collect' | 'ingest' | 'enrol' | 'report' | 'scan';

export const ACCESS: { id: Access; label: string; help: string; scopes: string[] }[] = [
  { id: 'read', label: 'Read only', help: 'Sees everything, changes nothing.', scopes: ['read'] },
  { id: 'write', label: 'Read and write', help: 'Sees and edits everything except tokens, including the variables Ansible gets for every host.', scopes: ['read', 'write'] },
  { id: 'admin', label: 'Administrator', help: 'Read and write, and manages tokens.', scopes: ['admin'] },
  { id: 'collect', label: 'Collector', help: 'Sends what one collector sees, for every cluster or subscription, nothing else.', scopes: ['collect'] },
  { id: 'enrol', label: 'Enrol hosts', help: 'Trades itself for one narrow token per host, nothing else.', scopes: ['enrol'] },
  { id: 'ingest', label: 'One ingest scope', help: 'Sends one source and scope (one host, one cluster), nothing else.', scopes: ['ingest'] },
  { id: 'report', label: 'Report failures', help: 'For a monitoring system: reports what is down and asks for its impact, nothing else.', scopes: ['report'] },
  { id: 'scan', label: 'Report a network scan', help: 'For a network scanner: lists the prefixes flagged for scanning and reports the addresses responding in them, nothing else.', scopes: ['scan'] },
];

export function accessOf(t: Token): Access {
  for (const a of ['admin', 'collect', 'ingest', 'enrol', 'report', 'scan', 'write'] as const) if (t.scopes.includes(a)) return a;
  return 'read';
}

export function accessLabel(t: Token): string {
  const a = accessOf(t);
  if (a === 'write' && !t.scopes.includes('read')) return 'Write only';
  return ACCESS.find((x) => x.id === a)!.label;
}

export type Status = 'active' | 'expired' | 'revoked';

export function statusOf(t: Token, now = Date.now()): Status {
  if (t.revoked_at) return 'revoked';
  if (t.expires_at && new Date(t.expires_at).getTime() <= now) return 'expired';
  return 'active';
}

// sourcesOf lists the sources a narrow token may send.
export function sourcesOf(g: Grant): string[] {
  return [g.source, ...(g.more_sources || [])];
}

export function scopeText(g: Grant | undefined): string {
  return Object.entries(g?.scope || {}).map(([k, v]) => k + '=' + v).join(', ');
}

// grantText is what a narrow token may send, on one line.
export function grantText(g: Grant | undefined): string {
  if (!g) return '';
  return [sourcesOf(g).join(', '), scopeText(g), (g.types || []).join(', ')].filter(Boolean).join(' · ');
}

// parseScope reads "key=value" pairs, one per line or comma-separated;
// null when one isn't a pair.
export function parseScope(s: string): Record<string, string> | null {
  const out: Record<string, string> = {};
  for (const part of s.split(/[\n,]/).map((x) => x.trim()).filter(Boolean)) {
    const i = part.indexOf('=');
    const k = part.slice(0, i).trim();
    const v = part.slice(i + 1).trim();
    if (i < 1 || !k || !v) return null;
    out[k] = v;
  }
  return out;
}

export const DAY = 86400000;

// EXPIRY is how long a new token may last, in days; 0 never expires.
export const EXPIRY: [number, string][] = [
  [1, '1 day'], [7, '7 days'], [30, '30 days'], [90, '90 days'], [365, '1 year'], [0, 'Never'],
];

// defaultDays is a kind's usual lifetime: people's tokens and enrolment
// secrets expire, a machine's own doesn't.
export function defaultDays(a: Access): number {
  if (a === 'enrol') return 1;
  return a === 'collect' || a === 'ingest' || a === 'report' || a === 'scan' ? 0 : 90;
}

// expiryOptions leaves out Never for an admin token (the server refuses it).
export function expiryOptions(a: Access): [number, string][] {
  return a === 'admin' ? EXPIRY.filter(([d]) => d > 0) : EXPIRY;
}
