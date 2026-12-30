// SPDX-License-Identifier: AGPL-3.0-only

// Schema helpers shared by the pages. Nothing
// here knows a CI type; everything comes from each type's attribute_schema.

export type Schema = Record<string, unknown>;

export interface CIType {
  name: string;
  display_name?: string;
  description?: string;
  version?: number;
  identity_keys?: string[];
  attribute_schema?: Schema;
  created_at?: string;
  updated_at?: string;
}

export interface RelType {
  name: string;
  inverse_name?: string;
  description?: string;
  from_types?: string[];
  to_types?: string[];
  cardinality?: string;
  impact?: { direction?: string; mode?: string };
  attribute_schema?: { properties?: Record<string, Schema> };
}

export function schemaOf(t: CIType | undefined): Schema {
  const s = t?.attribute_schema;
  return s && typeof s === 'object' ? s : { type: 'object', properties: {} };
}

// resolve follows local $ref pointers within the type's schema, laying the
// referencing node's own keywords over the target.
export function resolve(root: Schema, node: unknown, depth = 0): Schema {
  if (!node || typeof node !== 'object' || depth > 10) return (node as Schema) || {};
  const n = node as Schema;
  const ref = n.$ref;
  if (typeof ref === 'string' && ref.startsWith('#/')) {
    let target: unknown = root;
    for (const seg of ref.slice(2).split('/')) {
      const key = seg.replace(/~1/g, '/').replace(/~0/g, '~');
      target = target && typeof target === 'object' ? (target as Schema)[key] : undefined;
    }
    const rest = { ...n };
    delete rest.$ref;
    return { ...resolve(root, target, depth + 1), ...rest };
  }
  return n;
}

export function propsOf(t: CIType | undefined): Record<string, Schema> {
  const s = schemaOf(t);
  const out: Record<string, Schema> = {};
  for (const [k, v] of Object.entries((s.properties as Record<string, unknown>) || {})) out[k] = resolve(s, v);
  return out;
}

// orderedKeys puts identity keys first (in identity order), then the rest
// alphabetically: jsonb does not keep the YAML's key order.
export function orderedKeys(t: CIType | undefined, keys: string[]): string[] {
  const ident = t?.identity_keys || [];
  const set = new Set(keys);
  const first = ident.filter((k) => set.has(k));
  return [...first, ...[...set].filter((k) => !ident.includes(k)).sort()];
}

export function kindsOf(p: Schema | undefined): string[] {
  const k = p?.['x-ngcdb-kinds'];
  return Array.isArray(k) && k.length ? (k as string[]) : ['intended', 'observed'];
}

export function typeLabel(t: CIType | undefined, fallback = ''): string {
  return t ? t.display_name || t.name : fallback;
}

// inSentence is a label as it reads mid-sentence: the first letter in
// lower case, unless it starts an acronym ("TLS certificate" stays).
export function inSentence(label: string): string {
  return /^[A-Z]{2}/.test(label) ? label : label.charAt(0).toLowerCase() + label.slice(1);
}

// labelOf is the display name x-ngcdb-labels gives an enum value, or null.
export function labelOf(p: Schema | undefined, v: unknown): string | null {
  const m = p?.['x-ngcdb-labels'];
  if (!m || typeof m !== 'object' || typeof v !== 'string') return null;
  const l = (m as Record<string, unknown>)[v];
  return typeof l === 'string' ? l : null;
}

export function itemsOf(p: Schema | undefined): Schema | undefined {
  const it = p?.items;
  return it && typeof it === 'object' && !Array.isArray(it) ? (it as Schema) : undefined;
}

// keyLabel is how an attribute key reads as a label: its title, else the
// key with underscores as spaces ("memory_mb" → "memory mb").
export function keyLabel(key: string, p?: Schema): string {
  const t = p?.title;
  if (typeof t === 'string' && t) return t;
  return key.split('_').map((w) => (ACRONYMS.has(w) ? w.toUpperCase() : w)).join(' ');
}

// Words that read as acronyms in a label (ip_addresses → "IP addresses").
const ACRONYMS = new Set(['ip', 'ips', 'os', 'fqdn', 'mac', 'dns', 'url', 'uri', 'id', 'cpu', 'ha', 'vm', 'dmi', 'smbios', 'uuid', 'tls', 'vlan', 'mb', 'gb']);

export function typeSummary(root: Schema, p: Schema | undefined): string {
  if (!p || typeof p !== 'object') return 'any';
  let t = Array.isArray(p.type) ? (p.type as string[]).join(' | ') : (p.type as string | undefined);
  if (!t && p.enum) t = 'enum';
  if (!t && p.const !== undefined) t = 'const';
  const alts = (p.oneOf || p.anyOf) as unknown[] | undefined;
  if (!t && alts) t = (p.oneOf ? 'one of ' : 'any of ') + alts.length + ' schemas';
  if (!t) t = 'any';
  if (t === 'array' && p.items) t = 'array of ' + typeSummary(root, resolve(root, p.items));
  if (p.format) t += ' (' + String(p.format) + ')';
  return t;
}

// impactModeKey is the property of a relationship type's attribute schema
// marked x-ngcdb-impact-mode (depends_on's impact), or null.
export function impactModeKey(rt: RelType | undefined): string | null {
  for (const [k, p] of Object.entries(rt?.attribute_schema?.properties || {})) {
    if (p['x-ngcdb-impact-mode'] === true && Array.isArray(p.enum)) return k;
  }
  return null;
}

// listColumnsOf are the attributes the type's list shows by default (its
// top-level x-ngcdb-columns), or null when it doesn't say.
export function listColumnsOf(t: CIType | undefined): string[] | null {
  const c = schemaOf(t)['x-ngcdb-columns'];
  if (!Array.isArray(c)) return null;
  const props = propsOf(t);
  return (c as unknown[]).filter((k): k is string => typeof k === 'string' && k in props);
}

// Facts on a CI page: the type's x-ngcdb-facts, else these.
export const DEFAULT_FACTS = ['environment', 'placement', 'observed'];

export function factsOf(t: CIType | undefined): string[] {
  const f = schemaOf(t)['x-ngcdb-facts'];
  return Array.isArray(f) && f.every((x) => typeof x === 'string') ? (f as string[]).slice(0, 6) : DEFAULT_FACTS;
}
