// SPDX-License-Identifier: AGPL-3.0-only

// The CI list's table: which columns it shows, how it sorts and its CSV.
// A column is a CI field (`ci.status`, `ci.owner`, …) or an attribute key
// (its effective value: intended, else observed). The default is chosen
// from the schema and the rows (at most six); the
// column chooser adds any field or attribute of the listed types. The
// view (cols, sort) lives in the URL, so a link shares it, and is kept per
// type in the browser, so a type's list opens as it was left.
import type { ReactNode } from 'react';
import { Time, scalarText } from '../format';
import { keyLabel, listColumnsOf, propsOf, typeLabel, type CIType } from '../schema';
import { Value } from '../ui/Value';
import { StatusBadge } from '../ui/parts';
import { effective, type CI } from '../ci/model';
import type { Column } from '../Explorer';

const MAX_COLUMNS = 6;

// FIELDS are the CI's own fields, offered before the attributes.
export const FIELDS: [string, string][] = [
  ['ci.type', 'Type'],
  ['ci.status', 'Status'],
  ['ci.owner', 'Owner'],
  ['ci.tags', 'Tags'],
  ['ci.drift', 'Drift'],
  ['ci.updated', 'Updated'],
  ['ci.created', 'Created'],
];
const FIELD_LABEL = new Map(FIELDS);

// View is a list's columns (null: the default) and sort (an id, '-id'
// descending, '' by name).
export interface View { cols: string[] | null; sort: string }

const attr = (c: CI, k: string) => effective((c.attributes || {})[k]);
const present = (v: unknown) => v !== undefined && v !== null && v !== '' && !(Array.isArray(v) && v.length === 0);

// attributeKeys are the attribute columns the chooser offers: every
// property of the listed types (one type: its own), sorted.
export function attributeKeys(rows: CI[], type: CIType | undefined, typeByName: Map<string, CIType>): string[] {
  const keys = new Set<string>();
  const types = type ? [type] : [...new Set(rows.map((c) => c.type))].map((t) => typeByName.get(t)).filter(Boolean) as CIType[];
  for (const t of types) for (const k of Object.keys(propsOf(t))) keys.add(k);
  return [...keys].sort();
}

// defaultColumns are the ids the list shows unless asked otherwise:
// environment and the type's own columns (x-ngcdb-columns, else its first
// two identity keys) when a listed CI has a value, the type when the list
// mixes types, status, drift when a listed CI drifts, and when it changed.
// Past six (with the name), Updated goes first, then Drift if the type
// chose its columns (the status cell has it then), else the second
// identity key.
export function defaultColumns(rows: CI[], type: CIType | undefined): string[] {
  const has = (k: string) => rows.some((c) => present(attr(c, k)));
  const ids: string[] = [];
  if (has('environment')) ids.push('environment');
  if (!type) ids.push('ci.type');
  ids.push('ci.status');
  const chosen = listColumnsOf(type);
  const ident = type && !chosen ? (type.identity_keys || []).filter((k) => k !== 'name' && k !== 'environment' && has(k)).slice(0, 2) : [];
  ids.push(...(chosen || ident).filter((k) => k !== 'environment' && has(k)));
  if (rows.some((c) => (c.drift || []).length)) ids.push('ci.drift');
  ids.push('ci.updated');
  const drop = ['ci.updated', chosen ? 'ci.drift' : ident[1]];
  for (const d of drop) if (ids.length + 1 > MAX_COLUMNS && d && ids.includes(d)) ids.splice(ids.indexOf(d), 1);
  return ids;
}

// columnLabel is a column's heading.
export function columnLabel(id: string, typeByName: Map<string, CIType>, type: CIType | undefined): string {
  const f = FIELD_LABEL.get(id);
  if (f) return f;
  const p = type ? propsOf(type)[id] : [...typeByName.values()].map((t) => propsOf(t)[id]).find(Boolean);
  return cap(keyLabel(id, p));
}

// columns turns ids into the Explorer's columns, the name first.
export function columns(ids: string[], typeByName: Map<string, CIType>, type: CIType | undefined): Column<CI>[] {
  const drift = (c: CI) => ((c.drift || []).length ? <span className="r-tag r-tag-warn">{c.drift!.length} drift</span> : null);
  const out: Column<CI>[] = [{
    id: 'ci.name',
    label: 'Name',
    cell: (c) => <><a href={'#/cis/' + c.id}>{c.name}</a>{c.owner && !ids.includes('ci.owner') ? <div className="sub">owner: {c.owner}</div> : null}</>,
  }];
  for (const id of ids) {
    const label = columnLabel(id, typeByName, type);
    let cell: (c: CI) => ReactNode;
    let className: string | undefined;
    switch (id) {
      case 'ci.type': cell = (c) => typeLabel(typeByName.get(c.type), c.type); break;
      // Drift shows under the status when it has no column of its own.
      case 'ci.status': cell = (c) => <><StatusBadge status={c.status} />{ids.includes('ci.drift') ? null : <div>{drift(c)}</div>}</>; className = 'r-col-status'; break;
      case 'ci.owner': cell = (c) => c.owner || null; break;
      case 'ci.tags': cell = (c) => (c.tags || []).map((t) => <span key={t} className="r-tag">{t}</span>); break;
      case 'ci.drift': cell = drift; break;
      case 'ci.updated': cell = (c) => <Time iso={c.updated_at} rel />; break;
      case 'ci.created': cell = (c) => <Time iso={c.created_at} rel />; break;
      default: cell = (c) => { const v = attr(c, id); return present(v) ? <Value v={v} p={propsOf(typeByName.get(c.type))[id]} /> : null; };
    }
    out.push({ id, label, cell, className, num: isNumber(id, typeByName, type) });
  }
  return out;
}

// isNumber is true for an attribute whose schema is a number or integer
// (right-aligned).
function isNumber(id: string, typeByName: Map<string, CIType>, type: CIType | undefined): boolean {
  const p = type ? propsOf(type)[id] : [...typeByName.values()].map((t) => propsOf(t)[id]).find(Boolean);
  return p?.type === 'integer' || p?.type === 'number';
}

// sortValue is what a column sorts by: text, a number, or a time.
function sortValue(c: CI, id: string, typeByName: Map<string, CIType>): string | number | undefined {
  switch (id) {
    case 'ci.name': return c.name;
    case 'ci.type': return typeLabel(typeByName.get(c.type), c.type);
    case 'ci.status': return c.status;
    case 'ci.owner': return c.owner || undefined;
    case 'ci.tags': return (c.tags || []).join(', ') || undefined;
    case 'ci.drift': return (c.drift || []).length || undefined;
    case 'ci.updated': return c.updated_at;
    case 'ci.created': return c.created_at;
  }
  const v = attr(c, id);
  if (!present(v)) return undefined;
  return typeof v === 'number' ? v : scalarText(v);
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

// sortRows sorts by one column, then by name; CIs without a value go last
// either way.
export function sortRows(rows: CI[], sort: string, typeByName: Map<string, CIType>): CI[] {
  const desc = sort.startsWith('-');
  const id = desc ? sort.slice(1) : sort || 'ci.name';
  const byName = (x: CI, y: CI) => collator.compare(x.name, y.name) || x.type.localeCompare(y.type);
  const keyed = rows.map((c) => ({ c, v: sortValue(c, id, typeByName) }));
  keyed.sort((a, b) => {
    if (a.v === undefined || b.v === undefined) {
      if (a.v === b.v) return byName(a.c, b.c);
      return a.v === undefined ? 1 : -1;
    }
    const d = typeof a.v === 'number' && typeof b.v === 'number' ? a.v - b.v : collator.compare(String(a.v), String(b.v));
    return (desc ? -d : d) || byName(a.c, b.c);
  });
  return keyed.map((k) => k.c);
}

// nextSort is the sort after clicking a column's heading: ascending, then
// descending, then back to by name.
export function nextSort(sort: string, id: string): string {
  if (sort === id) return '-' + id;
  if (sort === '-' + id) return '';
  return id;
}

function csvCell(v: unknown): string {
  let s: string;
  if (v === undefined || v === null) s = '';
  else if (typeof v === 'string') s = v;
  else if (Array.isArray(v) && v.every((x) => x === null || typeof x !== 'object')) s = v.join('; ');
  else if (typeof v === 'object') s = JSON.stringify(v);
  else s = String(v);
  // Quote when needed; a leading = + - @ would run as a formula in a
  // spreadsheet, so it gets a ' first.
  if (typeof v === 'string' && /^[=+\-@\t\r]/.test(s)) s = "'" + s;
  return /[",\n\r]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s;
}

// toCSV is the rows as CSV with the view's columns: the name first, the
// id last (for scripts; never shown on the page).
export function toCSV(rows: CI[], ids: string[], typeByName: Map<string, CIType>, type: CIType | undefined): string {
  const head = ['Name', ...ids.map((id) => columnLabel(id, typeByName, type)), 'ID'];
  const lines = [head.map(csvCell).join(',')];
  for (const c of rows) {
    const vals: unknown[] = [c.name];
    for (const id of ids) {
      switch (id) {
        case 'ci.type': vals.push(c.type); break;
        case 'ci.status': vals.push(c.status); break;
        case 'ci.owner': vals.push(c.owner || ''); break;
        case 'ci.tags': vals.push(c.tags || []); break;
        case 'ci.drift': vals.push((c.drift || []).map((d) => d.key)); break;
        case 'ci.updated': vals.push(c.updated_at); break;
        case 'ci.created': vals.push(c.created_at); break;
        default: vals.push(attr(c, id));
      }
    }
    vals.push(c.id);
    lines.push(vals.map(csvCell).join(','));
  }
  return lines.join('\r\n') + '\r\n';
}

// The view kept per type ('' for all types) in this browser.
const STORE_KEY = 'ngcdb.ciList.view.';

export function savedView(typeName: string): View | null {
  try {
    const raw = localStorage.getItem(STORE_KEY + typeName);
    const v = raw ? JSON.parse(raw) : null;
    if (!v || typeof v.sort !== 'string' || (v.cols !== null && !Array.isArray(v.cols))) return null;
    return { cols: v.cols === null ? null : v.cols.filter((c: unknown) => typeof c === 'string'), sort: v.sort };
  } catch {
    return null;
  }
}

export function saveView(typeName: string, v: View | null): void {
  try {
    if (v) localStorage.setItem(STORE_KEY + typeName, JSON.stringify(v));
    else localStorage.removeItem(STORE_KEY + typeName);
  } catch {
    // Private mode or full storage: the URL still holds the view.
  }
}

function cap(s: string): string {
  return s.replace(/^./, (c) => c.toUpperCase());
}
