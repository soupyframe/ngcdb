// SPDX-License-Identifier: AGPL-3.0-only

// Form fields generated from one property's JSON Schema: enum → select (x-ngcdb-labels), boolean → select, integer and
// number → number input, string → text (email, url and date inputs for
// those formats), array of scalars → one item per line (checkboxes for an
// enum of items), an object with listed properties → a field per property,
// anything else → a JSON editor. An empty field means "no value".
//
// A field holds a draft (what is typed); read turns it into the value to
// store, or throws with a message when it can't be one. check looks at a
// value against the schema as the user types; the server still decides
// and its errors replace these. Nothing here knows a CI type.
import { scalarText } from '../format';
import { labelOf, resolve, type Schema } from '../schema';

export type Kind = 'enum' | 'bool' | 'number' | 'string' | 'list' | 'multi' | 'object' | 'json';

// A draft is a string for most widgets, the picked indexes for checkboxes
// and one draft per property for an object.
export type Draft = string | string[] | { [k: string]: Draft };

export interface Spec {
  key: string;
  root: Schema;
  prop: Schema;
  kind: Kind;
  // For an object: its properties' specs, in display order.
  children?: Spec[];
  // For an enum: a stored value the schema no longer allows (kept as
  // option "keep", so saving other fields doesn't drop it).
  keep?: unknown;
}

const isScalar = (v: unknown) => v === null || typeof v !== 'object';
const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v);

export function scalarType(p: Schema): string | undefined {
  let t = p.type as unknown;
  if (Array.isArray(t)) {
    const nonNull = t.filter((x) => x !== 'null');
    t = nonNull.length === 1 ? nonNull[0] : undefined;
  }
  return typeof t === 'string' ? t : undefined;
}

// branchFormats names the formats of a property's anyOf/oneOf branches
// ("ipv4 or ipv6"), or undefined.
export function branchFormats(root: Schema, p: Schema): string | undefined {
  const fmts = [...((p.anyOf as unknown[]) || []), ...((p.oneOf as unknown[]) || [])]
    .map((b) => resolve(root, b).format).filter((f): f is string => typeof f === 'string');
  return fmts.length ? [...new Set(fmts)].join(' or ') : undefined;
}

function enumOf(p: Schema): unknown[] {
  return Array.isArray(p.enum) ? (p.enum as unknown[]) : [p.const];
}

function kindOf(root: Schema, p: Schema, depth: number): Kind {
  if (Array.isArray(p.enum) && p.enum.length && p.enum.every(isScalar)) return 'enum';
  if (p.const !== undefined && isScalar(p.const)) return 'enum';
  const t = scalarType(p);
  // A typed scalar stays a plain input even with anyOf/oneOf/allOf (a
  // string that is ipv4 or ipv6): every branch must accept that type
  // anyway, and the server checks the rest.
  if ((p.oneOf || p.anyOf || p.allOf) && !['boolean', 'integer', 'number', 'string'].includes(t || '')) return 'json';
  if (t === 'boolean') return 'bool';
  if (t === 'integer' || t === 'number') return 'number';
  if (t === 'string') return 'string';
  if (t === 'array' && isObject(p.items)) {
    const it = resolve(root, p.items);
    if (Array.isArray(it.enum) && it.enum.length && it.enum.every(isScalar)) return 'multi';
    if (['string', 'integer', 'number'].includes(scalarType(it) || '')) return 'list';
  }
  // An object whose properties are all listed gets a field each, one level
  // deep, so a nested object reads like the rest of the form.
  if (t === 'object' && depth === 0 && isObject(p.properties) && Object.keys(p.properties).length
    && p.additionalProperties !== true && !isObject(p.additionalProperties) && !p.patternProperties) {
    const subs = Object.values(p.properties).map((s) => kindOf(root, resolve(root, s), depth + 1));
    if (subs.every((k) => k !== 'json' && k !== 'object')) return 'object';
  }
  return 'json';
}

// specOf picks the widget for key from its schema and the stored value.
export function specOf(root: Schema, key: string, prop: Schema, value: unknown, depth = 0): Spec {
  let kind = kindOf(root, prop, depth);
  // A stored value that no longer fits the widget (a string from before a
  // property became a list, an object with keys the schema doesn't list)
  // is shown as JSON instead, so it can be fixed by hand and isn't cleared.
  if ((kind === 'list' || kind === 'multi') && value !== undefined && !Array.isArray(value)) kind = 'json';
  if (kind === 'object' && value !== undefined) {
    const props = prop.properties as Record<string, unknown>;
    if (!isObject(value) || Object.keys(value).some((k) => !(k in props))) kind = 'json';
  }
  const spec: Spec = { key, root, prop, kind };
  if (kind === 'enum' && value !== undefined && !enumOf(prop).some((o) => o === value)) spec.keep = value;
  if (kind === 'object') {
    const props = prop.properties as Record<string, unknown>;
    const req = Array.isArray(prop.required) ? (prop.required as string[]) : [];
    const keys = Object.keys(props).sort((a, b) => Number(req.includes(b)) - Number(req.includes(a)) || a.localeCompare(b));
    spec.children = keys.map((k) => specOf(root, k, resolve(root, props[k]), isObject(value) ? value[k] : undefined, depth + 1));
  }
  return spec;
}

// draftOf is the draft that shows value (undefined: empty).
export function draftOf(spec: Spec, value: unknown): Draft {
  const { kind, prop, root } = spec;
  switch (kind) {
    case 'enum': {
      if (value === undefined) return '';
      const i = enumOf(prop).findIndex((o) => o === value);
      return i >= 0 ? String(i) : spec.keep !== undefined && JSON.stringify(spec.keep) === JSON.stringify(value) ? 'keep' : '';
    }
    case 'bool': return value === true ? 'true' : value === false ? 'false' : '';
    case 'number': return typeof value === 'number' ? String(value) : '';
    case 'string': return typeof value === 'string' ? value : value === undefined || value === null ? '' : String(value);
    case 'list': return value === undefined ? '' : (Array.isArray(value) ? value : [value]).map((x) => String(x)).join('\n');
    case 'multi': {
      const want = new Set((Array.isArray(value) ? value : value === undefined ? [] : [value]).map((x) => JSON.stringify(x)));
      const it = resolve(root, prop.items);
      return (it.enum as unknown[]).map((o, i) => (want.has(JSON.stringify(o)) ? String(i) : '')).filter(Boolean);
    }
    case 'object': {
      const out: { [k: string]: Draft } = {};
      for (const c of spec.children || []) out[c.key] = draftOf(c, isObject(value) ? value[c.key] : undefined);
      return out;
    }
    default: return value === undefined ? '' : JSON.stringify(value, null, 2);
  }
}

// read turns a draft into the value to store: undefined for "no value".
// It throws with a message when the draft can't be a value at all.
export function read(spec: Spec, draft: Draft): unknown {
  const { kind, prop, root } = spec;
  const s = typeof draft === 'string' ? draft : '';
  switch (kind) {
    case 'enum': return s === '' ? undefined : s === 'keep' ? spec.keep : enumOf(prop)[Number(s)];
    case 'bool': return s === '' ? undefined : s === 'true';
    case 'number': {
      const t = s.trim();
      if (t === '') return undefined;
      const n = Number(t);
      if (!Number.isFinite(n)) throw new Error('not a number');
      if (scalarType(prop) === 'integer' && !Number.isInteger(n)) throw new Error('must be a whole number');
      return n;
    }
    case 'string': return s === '' ? undefined : s;
    case 'list': {
      const lines = s.split('\n').map((l) => l.trim()).filter((l) => l !== '');
      if (!lines.length) return undefined;
      const itemType = scalarType(resolve(root, prop.items));
      if (itemType === 'string') return lines;
      return lines.map((l, i) => {
        const n = Number(l);
        if (!Number.isFinite(n) || (itemType === 'integer' && !Number.isInteger(n))) {
          throw new Error('line ' + (i + 1) + ' ("' + l + '") is not ' + (itemType === 'integer' ? 'a whole number' : 'a number'));
        }
        return n;
      });
    }
    case 'multi': {
      const it = resolve(root, prop.items);
      const picked = new Set(Array.isArray(draft) ? draft : []);
      const vals = (it.enum as unknown[]).filter((_, i) => picked.has(String(i)));
      return vals.length ? vals : undefined;
    }
    case 'object': {
      const d = isObject(draft) ? (draft as { [k: string]: Draft }) : {};
      const out: Record<string, unknown> = {};
      const problems: string[] = [];
      for (const c of spec.children || []) {
        try {
          const v = read(c, d[c.key] ?? '');
          if (v !== undefined) out[c.key] = v;
        } catch (e) {
          problems.push(c.key + ': ' + (e as Error).message);
        }
      }
      if (problems.length) throw new Error(problems.join('; '));
      return Object.keys(out).length ? out : undefined;
    }
    default: {
      const t = s.trim();
      if (t === '') return undefined;
      try { return JSON.parse(t); } catch (e) { throw new Error('not valid JSON (' + (e as Error).message + ')'); }
    }
  }
}

// emptyDraft is the draft of a field with no value.
export function emptyDraft(spec: Spec): Draft {
  return draftOf(spec, undefined);
}

// typeSummary is the property's type in a few words ("array of string").
export function typeSummary(root: Schema, p: Schema): string {
  let t = Array.isArray(p.type) ? (p.type as string[]).join(' | ') : (p.type as string | undefined);
  if (!t && p.enum) t = 'enum';
  if (!t && p.const !== undefined) t = 'const';
  if (!t && (p.oneOf || p.anyOf)) t = branchFormats(root, p) ? 'string' : 'any';
  if (!t) t = 'any';
  if (t === 'array' && isObject(p.items)) t = 'array of ' + typeSummary(root, resolve(root, p.items));
  const fmt = (p.format as string | undefined) || branchFormats(root, p);
  if (fmt) t += ' (' + fmt + ')';
  return t;
}

// constraints lists the schema's limits on a value, for the field's "?".
export function constraints(root: Schema, p: Schema): [string, string][] {
  const out: [string, string][] = [];
  const text = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v));
  if (p.pattern) out.push(['pattern', text(p.pattern)]);
  for (const k of ['minimum', 'maximum', 'exclusiveMinimum', 'exclusiveMaximum', 'minLength', 'maxLength', 'minItems', 'maxItems']) {
    if (p[k] !== undefined) out.push([k.replace(/([A-Z])/g, ' $1').toLowerCase(), text(p[k])]);
  }
  if (p.uniqueItems) out.push(['unique items', 'yes']);
  if (p.default !== undefined) out.push(['default', text(p.default)]);
  if (isObject(p.items)) {
    const it = resolve(root, p.items);
    if (it.pattern) out.push(['items match', text(it.pattern)]);
  }
  return out;
}

// optionText is an enum value as an option: its label if the schema gives
// one (x-ngcdb-labels), else the value. The stored value stays out of
// sight.
export function optionText(p: Schema, o: unknown): string {
  const text = typeof o === 'string' ? o : JSON.stringify(o);
  return labelOf(p, o) || text;
}

// ---------------------------------------------------------------- checking as you type

const FORMATS: Record<string, (s: string) => boolean> = {
  ipv4: (s) => /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/.test(s),
  ipv6: isIPv6,
  email: (s) => /^[^\s@]+@[^\s@]+$/.test(s),
  date: (s) => /^\d{4}-\d{2}-\d{2}$/.test(s) && !Number.isNaN(Date.parse(s + 'T00:00:00Z')),
  'date-time': (s) => /^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$/.test(s) && !Number.isNaN(Date.parse(s)),
  uuid: (s) => /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/.test(s),
  hostname: (s) => s.length <= 253 && s.split('.').every((l) => /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/.test(l)),
  uri: (s) => { try { return !!new URL(s).protocol; } catch { return false; } },
};

function isIPv6(s: string): boolean {
  if (!/^[0-9a-fA-F:.]+$/.test(s) || s.split('::').length > 2) return false;
  let parts = s.split(':');
  if (parts.length > 0 && parts[parts.length - 1].includes('.')) {
    if (!FORMATS.ipv4(parts[parts.length - 1])) return false;
    parts = [...parts.slice(0, -1), '0', '0'];
  }
  const groups = parts.filter((p) => p !== '');
  if (!groups.every((g) => /^[0-9a-fA-F]{1,4}$/.test(g))) return false;
  return s.includes('::') ? groups.length < 8 : parts.length === 8;
}

function typeOk(t: string, v: unknown): boolean {
  switch (t) {
    case 'null': return v === null;
    case 'boolean': return typeof v === 'boolean';
    case 'integer': return typeof v === 'number' && Number.isInteger(v);
    case 'number': return typeof v === 'number';
    case 'string': return typeof v === 'string';
    case 'array': return Array.isArray(v);
    case 'object': return isObject(v);
    default: return true;
  }
}

// check lists what is wrong with v under schema p, in the server's
// "path: message" shape ("/1: …" for a list item). It knows the common
// keywords only; anything else is left to the server.
export function check(root: Schema, p0: unknown, v: unknown, path = ''): string[] {
  const p = resolve(root, p0);
  const at = (m: string) => (path ? path + ': ' : '') + m;
  if (!p || typeof p !== 'object') return [];
  const types = Array.isArray(p.type) ? (p.type as string[]) : typeof p.type === 'string' ? [p.type] : [];
  if (types.length && !types.some((t) => typeOk(t, v))) return [at('must be ' + types.join(' or '))];
  const out: string[] = [];
  if (Array.isArray(p.enum) && !p.enum.some((o) => JSON.stringify(o) === JSON.stringify(v))) {
    out.push(at('must be one of ' + (p.enum as unknown[]).map((o) => optionText(p, o)).join(', ')));
  }
  if (p.const !== undefined && JSON.stringify(p.const) !== JSON.stringify(v)) out.push(at('must be ' + scalarText(p.const)));
  if (typeof v === 'string') {
    if (typeof p.minLength === 'number' && [...v].length < p.minLength) out.push(at('at least ' + p.minLength + ' characters'));
    if (typeof p.maxLength === 'number' && [...v].length > p.maxLength) out.push(at('at most ' + p.maxLength + ' characters'));
    if (typeof p.pattern === 'string') {
      try {
        if (!new RegExp(p.pattern, 'u').test(v)) out.push(at('does not match ' + p.pattern));
      } catch { /* a pattern JavaScript can't read: the server decides */ }
    }
    const fmt = typeof p.format === 'string' ? FORMATS[p.format] : undefined;
    if (fmt && !fmt(v)) out.push(at('not a valid ' + p.format));
  }
  if (typeof v === 'number') {
    if (typeof p.minimum === 'number' && v < p.minimum) out.push(at('at least ' + p.minimum));
    if (typeof p.maximum === 'number' && v > p.maximum) out.push(at('at most ' + p.maximum));
    if (typeof p.exclusiveMinimum === 'number' && v <= p.exclusiveMinimum) out.push(at('more than ' + p.exclusiveMinimum));
    if (typeof p.exclusiveMaximum === 'number' && v >= p.exclusiveMaximum) out.push(at('less than ' + p.exclusiveMaximum));
    if (typeof p.multipleOf === 'number' && p.multipleOf > 0 && Math.abs(v / p.multipleOf - Math.round(v / p.multipleOf)) > 1e-9) out.push(at('a multiple of ' + p.multipleOf));
  }
  if (Array.isArray(v)) {
    if (typeof p.minItems === 'number' && v.length < p.minItems) out.push(at('at least ' + p.minItems + ' items'));
    if (typeof p.maxItems === 'number' && v.length > p.maxItems) out.push(at('at most ' + p.maxItems + ' items'));
    if (p.uniqueItems) {
      const seen = new Set<string>();
      v.forEach((x, i) => {
        const k = JSON.stringify(x);
        if (seen.has(k)) out.push(path + '/' + i + ': repeats an earlier item');
        seen.add(k);
      });
    }
    if (isObject(p.items)) v.forEach((x, i) => out.push(...check(root, p.items, x, path + '/' + i)));
  }
  if (isObject(v)) {
    const props = isObject(p.properties) ? p.properties : {};
    for (const r of Array.isArray(p.required) ? (p.required as string[]) : []) if (!(r in v)) out.push((path ? path + '/' : '') + r + ': required');
    for (const [k, x] of Object.entries(v)) {
      if (k in props) out.push(...check(root, props[k], x, path + '/' + k));
      else if (p.additionalProperties === false) out.push((path ? path + '/' : '') + k + ': not allowed here');
      else if (isObject(p.additionalProperties)) out.push(...check(root, p.additionalProperties, x, path + '/' + k));
    }
  }
  for (const s of (p.allOf as unknown[]) || []) out.push(...check(root, s, v, path));
  const alts = ((p.anyOf || p.oneOf) as unknown[] | undefined) || [];
  if (alts.length && !alts.some((s) => check(root, s, v, path).length === 0)) {
    const fmts = branchFormats(root, p);
    out.push(at(fmts ? 'not a valid ' + fmts : 'matches none of the allowed forms'));
  }
  return out;
}

// problemsOf is what a field shows while typing: why the draft can't be
// read, else what check finds in the value. Nothing for an empty field.
export function problemsOf(spec: Spec, draft: Draft): string[] {
  let v: unknown;
  try { v = read(spec, draft); } catch (e) { return [(e as Error).message]; }
  if (v === undefined || (spec.keep !== undefined && v === spec.keep)) return [];
  return check(spec.root, spec.prop, v).map(itemWords);
}

// itemWords rewords a "/1: …" path into a list value as "item 2: …", and
// "/sub: …" into an object as "sub: …".
export function itemWords(m: string): string {
  return m.replace(/^\/(\d+)(\/[^:]*)?: /, (_, i: string, rest?: string) => 'item ' + (Number(i) + 1) + (rest || '') + ': ')
    .replace(/^\/([a-z][a-z0-9_]*): /, '$1: ');
}

// ---------------------------------------------------------------- errors

// splitProblems sorts a list of problems by the field each names ("key:
// message", as the API words schema errors); the rest are general.
export function splitProblems(problems: string[], keys: Set<string>): { general: string[]; byKey: Map<string, string[]> } {
  const general: string[] = [];
  const byKey = new Map<string, string[]>();
  for (const p of problems) {
    const m = /^([a-z][a-z0-9_]{0,62}): (.*)$/s.exec(p);
    if (m && keys.has(m[1])) byKey.set(m[1], [...(byKey.get(m[1]) || []), itemWords(m[2])]);
    else general.push(p);
  }
  return { general, byKey };
}

// problemsOfError is an API error as a list: its details, else its message.
export function problemsOfError(e: unknown): string[] {
  const x = e as { message?: string; details?: unknown };
  return Array.isArray(x?.details) && x.details.length ? (x.details as unknown[]).map(String) : [x?.message || String(e)];
}

// ---------------------------------------------------------------- small helpers

export function deepEqual(a: unknown, b: unknown): boolean {
  return JSON.stringify(canonical(a)) === JSON.stringify(canonical(b));
}

function canonical(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(canonical);
  if (isObject(v)) return Object.fromEntries(Object.keys(v).sort().map((k) => [k, canonical(v[k])]));
  return v;
}

export function parseTags(s: string): string[] {
  return [...new Set(s.split(/[\s,]+/).map((t) => t.trim()).filter(Boolean))];
}
