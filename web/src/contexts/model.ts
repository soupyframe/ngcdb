// SPDX-License-Identifier: AGPL-3.0-only

// Config contexts as the API returns them, and the rules the pages read
// them by. Matching and merging happen on the server only; the pages show
// GET /api/cis/{id}/config as it comes.
import { itemsOf, labelOf, propsOf, resolve, schemaOf, type CIType } from '../schema';

export interface Context {
  id?: string;
  name: string;
  description?: string;
  scope_kind: string;
  scope_key?: string;
  scope_value: string;
  weight: number;
  data: Record<string, unknown>;
  created_at?: string;
  updated_at?: string;
}

// Merge order, broad → specific.
export const SCOPE_KINDS = ['global', 'environment', 'site', 'role', 'attribute', 'tag', 'instance'];

export const SCOPE_LABELS: Record<string, string> = {
  global: 'Global', environment: 'Environment', site: 'Site', role: 'Role',
  attribute: 'Attribute', tag: 'Tag', instance: 'Instance (one CI)',
};

export const SCOPE_HELP: Record<string, string> = {
  global: 'Applies to every CI.',
  environment: 'Applies to CIs whose environment (intended, else observed) is this value, or a list holding it.',
  site: 'Applies to CIs whose site (intended, else observed) is this value, or a list holding it.',
  role: 'Applies to CIs whose role (intended, else observed) is this value, or a list holding it.',
  attribute: 'Applies to CIs whose chosen attribute (intended, else observed) is this value, or a list holding it.',
  tag: 'Applies to CIs with this tag.',
  instance: 'Applies to one CI, like Ansible host_vars. For a value its type has an attribute for, set the intended value instead.',
};

export const WEIGHT_HELP = 'Among contexts of the same scope kind, the higher weight wins.';

// "ci" is the old name of "instance" and is still accepted in links.
export const scopeKindOf = (k: string | null): string => (k === 'ci' ? 'instance' : k || '');

export const CTX_NAME_RE = /^[a-z0-9][a-z0-9_.-]{0,127}$/;

export function ctxHref(name: string): string {
  return '#/contexts/' + encodeURIComponent(name);
}

// scopeText is a scope as one line of text: kind, then key=value.
export function scopeText(c: Pick<Context, 'scope_kind' | 'scope_key' | 'scope_value'>): string {
  if (c.scope_kind === 'attribute') return 'attribute ' + c.scope_key + '=' + c.scope_value;
  return c.scope_kind + (c.scope_value ? '=' + c.scope_value : '');
}

export function varKeys(data: unknown): string[] {
  return data && typeof data === 'object' && !Array.isArray(data) ? Object.keys(data).sort() : [];
}

export interface Choice { values: string[]; labels: Record<string, string> }

// attributeChoices maps every attribute key any type declares to the enum
// values it allows across types (with labels), for scope suggestions. A key
// that some type leaves free gets no values.
export function attributeChoices(types: CIType[]): Map<string, Choice> {
  const out = new Map<string, Choice & { free: boolean }>();
  for (const t of types) {
    for (const [k, p0] of Object.entries(propsOf(t))) {
      const it = itemsOf(p0);
      const p = p0.type === 'array' && it ? resolve(schemaOf(t), it) : p0;
      const cur = out.get(k) || { values: [], labels: {}, free: false };
      if (Array.isArray(p.enum)) {
        for (const v of p.enum) {
          const s = typeof v === 'string' ? v : JSON.stringify(v);
          if (!cur.values.includes(s)) cur.values.push(s);
          const label = labelOf(p, v);
          if (label) cur.labels[s] = label;
        }
      } else cur.free = true;
      out.set(k, cur);
    }
  }
  const res = new Map<string, Choice>();
  for (const [k, c] of out) res.set(k, { values: c.free ? [] : c.values, labels: c.labels });
  return res;
}

// The rendered config of one CI (GET /api/cis/{id}/config).
export interface RenderedConfig {
  ci: { id: string; name: string; type: string };
  contexts: Context[];
  vars: Record<string, unknown>;
  provenance: Record<string, string>;
}

export function pointerTokens(ptr: string): string[] {
  return ptr.split('/').slice(1).map((t) => t.replace(/~1/g, '/').replace(/~0/g, '~'));
}

export function atPointer(obj: unknown, ptr: string): unknown {
  return pointerTokens(ptr).reduce<unknown>((o, k) => (o && typeof o === 'object' ? (o as Record<string, unknown>)[k] : undefined), obj);
}
