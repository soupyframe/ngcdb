// SPDX-License-Identifier: AGPL-3.0-only

// Compliance policies as the API speaks them, and the rules of the policy
// editor: a filter in the GET /api/cis filter language
// ([kind.]key:op[:value], [kind.]rel.name:op[:value], pkg.name:op[:version],
// seen.source:op[:time]) as a row, worded for its subject's schema; the plain-words summary; the
// YAML `ngcdbctl policy export` prints. Nothing here knows a CI type.
import { itemsOf, kindsOf, labelOf, propsOf, resolve, schemaOf, type CIType, type RelType, type Schema } from '../schema';
import { scalarType } from '../ciform/fields';

// ---------------------------------------------------------------- wire types

export interface Link {
  id: string;
  type: string;
  name: string;
  status: string;
}

// FailedRequirement is a require filter a CI fails, with the value
// compared; for a require_any group, require is its filters joined by
// " or " and any_of lists each with its value.
export interface FailedRequirement {
  require: string;
  value: unknown;
  any_of?: FailedRequirement[];
}

export interface PolicyFailure {
  ci: Link;
  failed: FailedRequirement[];
}

// PolicyResult is one policy evaluated (GET /api/compliance, and the
// preview's result).
export interface PolicyResult {
  policy: string;
  description?: string;
  severity?: string;
  type?: string;
  types?: string[];
  checked: number;
  passed: number;
  failed: number;
  failures?: PolicyFailure[];
}

export interface ComplianceReport {
  evaluated_at: string;
  policies: PolicyResult[] | null;
}

export interface Policy {
  id?: string;
  name: string;
  description?: string;
  severity?: string;
  type?: string;
  types?: string[]; // two or more; one type is in type
  statuses?: string[];
  selector?: string[];
  require?: string[];
  require_any?: string[][]; // groups: one filter of each must hold
  created_at?: string;
  updated_at?: string;
}

// DeletedPolicy is GET /api/policies?deleted=true's row: the definition a
// deleted policy had, whose name is free again.
export interface DeletedPolicy {
  definition: Policy;
  deleted_at: string;
  actor: string;
  source: string;
}

export interface Preview {
  evaluated_at: string;
  result: PolicyResult;
}

// ---------------------------------------------------------------- filters

export const POLICY_NAME_RE = /^[a-z0-9][a-z0-9_.-]{0,127}$/;
export const POLICY_STATUSES = ['planned', 'active', 'stale'];
const FILTER_RE = /^(?:(intended|observed)\.)?(rel\.)?([a-z][a-z0-9_]{0,62}):(eq|ne|lt|le|gt|ge|contains|exists|missing)(?::([\s\S]*))?$/;
const PKG_FILTER_RE = /^pkg\.([^:]+):(eq|ne|lt|le|gt|ge|contains|exists|missing)(?::([\s\S]*))?$/;
// SEEN_FILTER_RE is seen.<source>: when an ingest source last reported the
// CI. The source is a name as ingest takes it.
const SEEN_FILTER_RE = /^seen\.([a-z0-9][a-z0-9_.-]{0,62}):(lt|le|gt|ge|exists|missing)(?::([\s\S]*))?$/;
export const SOURCE_RE = /^[a-z0-9][a-z0-9_.-]{0,62}$/;
export const NO_VALUE_OPS = ['exists', 'missing'];
export const REL_TIME_RE = /^now(?:([+-])(\d+)([mhd]))?$/;
export const TIME_UNITS: [string, string][] = [['m', 'minutes'], ['h', 'hours'], ['d', 'days']];
// REQ_RE finds the attribute a require filter compares, to render its value.
const REQ_RE = /^(?:(intended|observed)\.)?([a-z][a-z0-9_]{0,62}):/;

// OP_WORDS are the comparisons offered per kind of subject, in order,
// worded for it. A filter read from a stored policy that uses another op
// still shows (with the op's generic name).
export type SubjectClass = 'time' | 'number' | 'enum' | 'bool' | 'array' | 'string' | 'pkg' | 'rel' | 'seen';
export const OP_WORDS: Record<SubjectClass, [string, string][]> = {
  time: [['ge', 'is at or after'], ['gt', 'is after'], ['le', 'is at or before'], ['lt', 'is before'], ['exists', 'is set'], ['missing', 'is not set']],
  number: [['eq', 'equals'], ['ne', 'is not'], ['ge', 'is at least'], ['gt', 'is more than'], ['le', 'is at most'], ['lt', 'is less than'], ['exists', 'is set'], ['missing', 'is not set']],
  enum: [['eq', 'is'], ['ne', 'is not'], ['exists', 'is set'], ['missing', 'is not set']],
  bool: [['eq', 'is'], ['ne', 'is not'], ['exists', 'is set'], ['missing', 'is not set']],
  array: [['contains', 'includes'], ['exists', 'is set'], ['missing', 'is not set']],
  string: [['eq', 'is'], ['ne', 'is not'], ['contains', 'contains the text'], ['exists', 'is set'], ['missing', 'is not set']],
  pkg: [['exists', 'is installed'], ['missing', 'is not installed'], ['ge', 'version is at least'], ['lt', 'version is below'], ['eq', 'version is'], ['ne', 'version is not']],
  seen: [['ge', 'reported it since'], ['lt', 'last reported it before'], ['exists', 'has reported it'], ['missing', 'has never reported it']],
  rel: [['exists', 'has at least one'], ['missing', 'has none'], ['contains', 'includes the CI named'], ['ge', 'count is at least'], ['le', 'count is at most'], ['eq', 'count is exactly']],
};
const OP_NAMES: Record<string, string> = { eq: 'equals', ne: 'is not', lt: 'is less than', le: 'is at most', gt: 'is more than', ge: 'is at least', contains: 'contains', exists: 'is set', missing: 'is not set' };

// Row is one condition of the editor. raw is set while it is edited as
// filter text (or when a stored filter can't be shown as a row).
export interface Row {
  id: number;
  kind: string; // '', intended, observed
  rel: boolean;
  pkg: boolean;
  seen: boolean; // key is an ingest source (seen.<source>)
  key: string;
  op: string;
  value: string;
  raw?: string;
}

export type RowFields = Omit<Row, 'id'>;

export function parseFilter(s: string): RowFields | null {
  const sm = SEEN_FILTER_RE.exec(s);
  if (sm) return { kind: '', rel: false, pkg: false, seen: true, key: sm[1], op: sm[2], value: sm[3] ?? '' };
  const pm = PKG_FILTER_RE.exec(s);
  if (pm) return { kind: '', rel: false, pkg: true, seen: false, key: pm[1].trim(), op: pm[2], value: pm[3] ?? '' };
  const m = FILTER_RE.exec(s);
  if (!m) return null;
  return { kind: m[1] || '', rel: !!m[2], pkg: false, seen: false, key: m[3], op: m[4], value: m[5] ?? '' };
}

export function filterText(r: RowFields): string {
  if (r.raw !== undefined) return r.raw.trim();
  if (!r.key) return '';
  const tail = NO_VALUE_OPS.includes(r.op) ? '' : ':' + r.value;
  if (r.pkg) return 'pkg.' + r.key + ':' + r.op + tail;
  if (r.seen) return 'seen.' + r.key + ':' + r.op + tail;
  return (r.kind ? r.kind + '.' : '') + (r.rel ? 'rel.' : '') + r.key + ':' + r.op + tail;
}

// ---------------------------------------------------------------- subjects

export interface AttrSubject {
  key: string;
  root: Schema;
  prop: Schema;
  types: string[];
}

export interface Subjects {
  attrs: Map<string, AttrSubject>;
  rels: Map<string, { key: string; text: string }>;
}

const isScalar = (v: unknown) => v === null || typeof v !== 'object';

export interface Classified {
  cls: SubjectClass;
  values?: unknown[] | null;
  prop?: Schema;
}

// subjectClass says how a property is compared: as a time, number, enum
// (with its values), boolean, list (contains) or free text.
export function subjectClass(root: Schema, prop: Schema | undefined): Classified {
  if (!prop) return { cls: 'string' };
  if (prop.type === 'array' || (Array.isArray(prop.type) && prop.type.includes('array'))) {
    const it = itemsOf(prop) ? resolve(root, itemsOf(prop)) : undefined;
    return { cls: 'array', values: it && Array.isArray(it.enum) && it.enum.every(isScalar) ? (it.enum as unknown[]) : null, prop: it };
  }
  if (Array.isArray(prop.enum) && prop.enum.length && prop.enum.every(isScalar)) return { cls: 'enum', values: prop.enum as unknown[], prop };
  if (prop.format === 'date-time' || prop.format === 'date') return { cls: 'time', prop };
  const t = scalarType(prop);
  if (t === 'boolean') return { cls: 'bool', values: [true, false], prop };
  if (t === 'integer' || t === 'number') return { cls: 'number', prop };
  return { cls: 'string', prop };
}

// coveredTypes is the CI types a policy covers (type, or types); empty
// means every type.
export function coveredTypes(p: { type?: string; types?: string[] }): string[] {
  return p.type ? [p.type] : p.types || [];
}

// typesBody is a list of types as a definition holds it: one in type, two
// or more (sorted) in types, as the server keeps them.
export function typesBody(list: string[]): { type: string; types?: string[] } {
  const t = [...new Set(list)].sort();
  return t.length > 1 ? { type: '', types: t } : { type: t[0] || '' };
}

// policySubjects lists what a policy on the covered types (every type,
// when none) can test: each attribute with its schema, and each
// relationship name one of the types can have (outgoing types, incoming
// inverse names).
export function policySubjects(types: CIType[], relTypes: RelType[], covered: string | string[]): Subjects {
  const want = (Array.isArray(covered) ? covered : [covered]).filter(Boolean);
  const scope = want.length ? types.filter((t) => want.includes(t.name)) : types;
  const attrs = new Map<string, AttrSubject>();
  for (const t of scope) {
    const root = schemaOf(t);
    for (const [k, p] of Object.entries(propsOf(t))) {
      if (!attrs.has(k)) attrs.set(k, { key: k, root, prop: p, types: [] });
      attrs.get(k)!.types.push(t.name);
    }
  }
  const fits = (ends?: string[]) => !want.length || !ends || !ends.length || ends.some((e) => want.includes(e));
  const rels = new Map<string, { key: string; text: string }>();
  for (const rt of relTypes) {
    if (fits(rt.from_types) && !rels.has(rt.name)) rels.set(rt.name, { key: rt.name, text: rt.name + ' →' });
    if (rt.inverse_name && fits(rt.to_types) && !rels.has(rt.inverse_name)) {
      rels.set(rt.inverse_name, { key: rt.inverse_name, text: rt.inverse_name + ' ← (' + rt.name + ')' });
    }
  }
  const sorted = <V>(m: Map<string, V>) => new Map([...m.entries()].sort(([a], [b]) => a.localeCompare(b)));
  return { attrs: sorted(attrs), rels: sorted(rels) };
}

export function classOf(r: RowFields, subj: Subjects): Classified {
  if (r.pkg) return { cls: 'pkg' };
  if (r.seen) return { cls: 'seen' };
  if (r.rel) return { cls: 'rel' };
  const s = subj.attrs.get(r.key);
  return s ? subjectClass(s.root, s.prop) : { cls: 'string' };
}

// opsFor is the comparisons a row offers, with its own op added when the
// list lacks it (a stored filter).
export function opsFor(r: RowFields, subj: Subjects): [string, string][] {
  const ops = [...OP_WORDS[classOf(r, subj).cls]];
  if (r.op && !ops.some(([o]) => o === r.op)) ops.push([r.op, OP_NAMES[r.op] || r.op]);
  return ops;
}

export const valueText = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v));

// defaultValue is what a row's value starts as for its subject and op:
// the first allowed value, one link, 24 hours ago, else empty.
export function defaultValue(r: RowFields, subj: Subjects): string {
  if (NO_VALUE_OPS.includes(r.op) || !r.key) return '';
  if (r.pkg) return '';
  if (r.seen) return 'now-24h';
  if (r.rel) return r.op === 'contains' ? '' : '1';
  const c = classOf(r, subj);
  const values = c.cls === 'array' && r.op !== 'contains' ? null : c.values;
  if (values && values.length) return valueText(values[0]);
  if (c.cls === 'time') return 'now-24h';
  return '';
}

// withSubject changes a row's subject ("attr:key", "rel:name", "pkg:",
// "seen:"):
// a new subject starts with its first comparison and default value, and
// the kind the attribute allows if it allows one.
export function withSubject(r: Row, choice: string, subj: Subjects): Row {
  const i = choice.indexOf(':');
  const what = choice.slice(0, i);
  const rel = what === 'rel';
  const pkg = what === 'pkg';
  const seen = what === 'seen';
  const key = pkg ? (r.pkg ? r.key : '') : seen ? (r.seen ? r.key : 'agent') : choice.slice(i + 1);
  if (rel === r.rel && pkg === r.pkg && seen === r.seen && key === r.key) return r;
  const s = !rel && !pkg && !seen ? subj.attrs.get(key) : undefined;
  const kinds = s ? kindsOf(s.prop) : [];
  const next: Row = { ...r, rel, pkg, seen, key, kind: kinds.length === 1 ? kinds[0] : '', op: '', value: '' };
  next.op = opsFor(next, subj)[0][0];
  next.value = defaultValue(next, subj);
  return next;
}

// withOp changes a row's comparison, keeping the value while it still fits.
export function withOp(r: Row, op: string, subj: Subjects): Row {
  const keep = !NO_VALUE_OPS.includes(r.op) && !NO_VALUE_OPS.includes(op) && (r.op === 'contains') === (op === 'contains');
  const next = { ...r, op };
  if (!keep) next.value = defaultValue(next, subj);
  return next;
}


// ---------------------------------------------------------------- words

// timeWords is a relative time ("now-26h") in words, or null.
export function timeWords(v: string): string | null {
  const m = REL_TIME_RE.exec(v);
  if (!m) return null;
  if (!m[1]) return 'now';
  const unit = TIME_UNITS.find(([u]) => u === m[3])![1];
  const n = Number(m[2]);
  return n + ' ' + (n === 1 ? unit.slice(0, -1) : unit) + (m[1] === '-' ? ' ago' : ' from now');
}

// rowWords is one condition in plain words, for the policy summary.
export function rowWords(r: RowFields, subj: Subjects): string {
  if (r.raw !== undefined) return r.raw.trim();
  if (!r.key) return '';
  const kind = r.kind ? ' (' + r.kind + ')' : '';
  const tail = NO_VALUE_OPS.includes(r.op) ? '' : ' ';
  if (r.pkg) {
    const op = (OP_WORDS.pkg.find(([o]) => o === r.op) || [r.op, OP_NAMES[r.op]])[1];
    return 'package ' + r.key + ' ' + op + (tail && tail + r.value);
  }
  if (r.seen) {
    const when = timeWords(r.value) || r.value;
    switch (r.op) {
      case 'exists': return r.key + ' has reported it';
      case 'missing': return r.key + ' has never reported it';
      case 'ge': return r.key + ' reported it since ' + when;
      case 'gt': return r.key + ' reported it after ' + when;
      case 'lt': return r.key + ' last reported it before ' + when;
      case 'le': return r.key + ' last reported it at or before ' + when;
      default: return 'seen by ' + r.key + ' ' + OP_NAMES[r.op] + ' ' + r.value;
    }
  }
  if (r.rel) {
    const link = r.key + ' link' + kind;
    switch (r.op) {
      case 'exists': return 'it has a ' + link;
      case 'missing': return 'it has no ' + link;
      case 'contains': return 'it has a ' + link + ' to ' + r.value;
      case 'ge': return 'it has at least ' + r.value + ' ' + link + 's';
      case 'le': return 'it has at most ' + r.value + ' ' + link + 's';
      case 'eq': return 'it has exactly ' + r.value + ' ' + link + 's';
      default: return r.key + kind + ' count ' + OP_NAMES[r.op] + ' ' + r.value;
    }
  }
  const c = classOf(r, subj);
  const op = (OP_WORDS[c.cls].find(([o]) => o === r.op) || [r.op, OP_NAMES[r.op]])[1];
  let value = r.value;
  if (c.cls === 'time') value = timeWords(r.value) || r.value;
  else if (c.prop && labelOf(c.prop, r.value)) value = labelOf(c.prop, r.value)!;
  return r.key + kind + ' ' + op + (tail && tail + value);
}

// filterWords is a stored filter in plain words (the filter itself when
// it isn't one a row can show).
export function filterWords(f: string, subj: Subjects): string {
  const p = parseFilter(f);
  return p ? rowWords(p, subj) : f;
}

// requireProp is the schema of the attribute a require filter compares,
// to render the value a failing CI had.
export function requireProp(require: string, props: Record<string, Schema>): Schema | undefined {
  if (require.startsWith('pkg.') || require.startsWith('seen.') || /^(?:(?:intended|observed)\.)?rel\./.test(require)) return undefined;
  const m = REQ_RE.exec(require);
  return m ? props[m[2]] : undefined;
}

// ---------------------------------------------------------------- YAML

// SEVERITIES rank how much a policy's failures matter, most first
// (policy.Severities); a policy without one is medium.
export const SEVERITIES = ['critical', 'high', 'medium', 'low'] as const;
export const DEFAULT_SEVERITY = 'medium';

// severityRank orders severities, most severe first; unknown ones last.
export function severityRank(s: string | undefined): number {
  const i = (SEVERITIES as readonly string[]).indexOf(s || DEFAULT_SEVERITY);
  return i < 0 ? SEVERITIES.length : i;
}

// bySeverity sorts policies most severe first, then by name.
export function bySeverity<T extends { policy: string; severity?: string }>(a: T, b: T): number {
  return severityRank(a.severity) - severityRank(b.severity) || a.policy.localeCompare(b.policy);
}

// yamlScalar quotes a string unless YAML reads it back as the same plain string.
function yamlScalar(s: string): string {
  const plain = /^[A-Za-z0-9][A-Za-z0-9 _.,:/()+=<>'-]*$/.test(s) && !/: | #|:$| $/.test(s)
    && !/^(true|false|null|yes|no|on|off|y|n|~|[-+]?[0-9][0-9._]*([eE][-+]?[0-9]+)?)$/i.test(s);
  return plain ? s : JSON.stringify(s);
}

// flowScalar is a string inside a one-line list ([a, b]): plain when it
// can be, else single-quoted, as `ngcdbctl policy export` writes it.
function flowScalar(s: string): string {
  return /^[A-Za-z0-9][A-Za-z0-9_./-]*$/.test(s) && !/^(true|false|null|yes|no|on|off|y|n|[-+]?[0-9][0-9._]*)$/i.test(s)
    ? s : "'" + s.replace(/'/g, "''") + "'";
}

// policyYAML renders a definition in the shape `ngcdbctl policy export`
// prints and `policy apply` reads.
export function policyYAML(p: Required<Pick<Policy, 'name' | 'selector' | 'require'>> & Policy): string {
  const out = ['kind: policy', 'name: ' + yamlScalar(p.name || 'unnamed')];
  const groups = p.require_any || [];
  if (p.description) out.push('description: ' + yamlScalar(p.description));
  if (p.severity && p.severity !== DEFAULT_SEVERITY) out.push('severity: ' + p.severity);
  if (p.type) out.push('type: ' + p.type);
  if (p.types && p.types.length) out.push('types: [' + p.types.join(', ') + ']');
  if (p.statuses && p.statuses.length) out.push('statuses: [' + p.statuses.join(', ') + ']');
  if (p.selector.length) out.push('selector:', ...p.selector.map((f) => '  - ' + yamlScalar(f)));
  if (p.require.length) out.push('require:', ...p.require.map((f) => '  - ' + yamlScalar(f)));
  if (groups.length) out.push('require_any:', ...groups.map((g) => '  - [' + g.map(flowScalar).join(', ') + ']'));
  if (!p.require.length && !groups.length) out.push('require: []');
  return out.join('\n') + '\n';
}

// ---------------------------------------------------------------- server errors

// routeProblems sorts the API's details for a policy: "selector: "<filter>":
// …", "require: …" and "require_any: …" go on the row holding that filter
// (else on the list; require_any's on require's, as the editor shows both
// as one list), "name: …" and the like on their field, the rest are
// general.
export function routeProblems(problems: string[], lists: { selector: Row[]; require: Row[] }, fields: string[]): {
  rows: Map<number, string>;
  lists: Map<string, string>;
  fields: Map<string, string>;
  general: string[];
} {
  const rows = new Map<number, string>();
  const listErr = new Map<string, string>();
  const fieldErr = new Map<string, string>();
  const general: string[] = [];
  const add = (m: Map<string | number, string>, k: string | number, v: string) => m.set(k, m.has(k) ? m.get(k) + '; ' + v : v);
  for (const p of problems) {
    const m = /^([a-z][a-z0-9_]{0,62}): ([\s\S]*)$/.exec(p);
    if (m && (m[1] === 'selector' || m[1] === 'require' || m[1] === 'require_any')) {
      const list = m[1] === 'selector' ? 'selector' : 'require';
      const rest = m[2];
      // The filter is the first Go-quoted string: `"…": msg` or `filter "…" …`.
      const q = /^(?:filter )?("(?:[^"\\]|\\.)*")/.exec(rest);
      let raw: string | null = null;
      if (q) { try { raw = JSON.parse(q[1]); } catch { raw = null; } }
      const row = raw === null ? undefined : lists[list].find((r) => filterText(r) === raw);
      if (row) add(rows as Map<string | number, string>, row.id, rest.replace(/^"(?:[^"\\]|\\.)*": /, ''));
      else add(listErr as Map<string | number, string>, list, rest);
    } else if (m && fields.includes(m[1])) {
      add(fieldErr as Map<string | number, string>, m[1], m[2]);
    } else {
      general.push(p);
    }
  }
  return { rows, lists: listErr, fields: fieldErr, general };
}

// ---------------------------------------------------------------- requirements

// Requirement is one entry of the editor's "What must each one have?": a
// group of rows of which one must hold. A group of one row is a plain
// require filter; two or more are a require_any group ("or…").
export interface Requirement {
  id: number;
  rows: Row[];
}

// requireBody splits the editor's requirements into the definition's
// require filters and require_any groups. Empty rows and repeats in a
// group don't count, so a group left with one filter is a plain one.
export function requireBody(reqs: Requirement[]): { require: string[]; require_any?: string[][] } {
  const require: string[] = [];
  const groups: string[][] = [];
  for (const q of reqs) {
    const fs = [...new Set(q.rows.map(filterText).filter(Boolean))];
    if (fs.length === 1) require.push(fs[0]);
    else if (fs.length > 1) groups.push(fs);
  }
  return groups.length ? { require, require_any: groups } : { require };
}

// requirementWords is a requirement in plain words: "A", or "either A or
// B", "one of A, B or C".
export function requirementWords(q: Requirement, subj: Subjects): string[] {
  return q.rows.map((r) => rowWords(r, subj)).filter(Boolean);
}

// PackageName is GET /api/package-names's row: a package name installed on
// some CIs, with how many.
export interface PackageName {
  name: string;
  cis: number;
}

// PackageLookup asks for the package names containing a text, on the CIs a
// policy covers.
export type PackageLookup = (q: string) => Promise<PackageName[]>;

// packageMatch is the name, ignoring case, among names: what the server's
// pkg.<name> filter would match.
export function packageMatch(names: PackageName[], key: string): PackageName | undefined {
  const k = key.trim().toLowerCase();
  return names.find((n) => n.name.toLowerCase() === k);
}
