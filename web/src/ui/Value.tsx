// SPDX-License-Identifier: AGPL-3.0-only

// Value shows one attribute value as its schema says:
// enum labels, times as relative with the exact time in a tooltip, lists
// as chips (folded past 20), lists of objects as a table (x-ngcdb-columns,
// folded past 3), objects as a key-value list. No raw JSON unless nothing
// else fits.
import { useState } from 'react';
import { relative, scalarText } from '../format';
import { itemsOf, labelOf, type Schema } from '../schema';
import { isIPSchema, resolveHref } from '../ipam/model';

// IPLink is an address that opens Resolve (what else uses it, its prefix).
function IPLink({ ip }: { ip: string }) {
  return <a href={resolveHref(ip)} title={'Resolve ' + ip}>{ip}</a>;
}

const FOLD_SCALARS = 20;
const FOLD_OBJECTS = 3;
const dtf = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

const isScalar = (x: unknown) => x === null || typeof x !== 'object';

function Fold({ n, children }: { n: number; children: React.ReactNode }) {
  const [open, setOpen] = useState(false);
  if (open) return <>{children}</>;
  return <button type="button" className="link-btn" onClick={() => setOpen(true)}>{n} items</button>;
}

function ObjectTable({ list, items }: { list: Record<string, unknown>[]; items?: Schema }) {
  const named = items && Array.isArray(items['x-ngcdb-columns']) ? (items['x-ngcdb-columns'] as string[]) : null;
  const cols = named || [...new Set(list.flatMap((o) => Object.keys(o)))].sort();
  return (
    <div className="table-wrap">
      <table className="value-table">
        <thead><tr>{cols.map((c) => <th key={c} scope="col">{c.replace(/_/g, ' ')}</th>)}</tr></thead>
        <tbody>
          {list.map((o, i) => <tr key={i}>{cols.map((c) => <td key={c}>{scalarText(o[c])}</td>)}</tr>)}
        </tbody>
      </table>
    </div>
  );
}

export function Value({ v, p }: { v: unknown; p?: Schema }) {
  if (v === undefined) return <span className="muted">—</span>;
  if (v === null) return <span className="muted">none</span>;
  if (typeof v === 'boolean') return <span>{v ? 'yes' : 'no'}</span>;
  if (Array.isArray(v)) {
    if (v.length === 0) return <span className="muted">none</span>;
    const items = itemsOf(p);
    if (v.every(isScalar)) {
      if (isIPSchema(items) || isIPSchema(p)) {
        const links = <span className="mono">{v.map((x, i) => <span key={i}>{i ? ', ' : ''}<IPLink ip={scalarText(x)} /></span>)}</span>;
        return v.length > FOLD_SCALARS ? <Fold n={v.length}>{links}</Fold> : links;
      }
      const text = v.map((x) => labelOf(items, x) || scalarText(x)).join(', ');
      const body = <span className={p?.format === 'ipv4' || items?.format === 'ipv4' || items?.format === 'ipv6' ? 'mono' : undefined}>{text}</span>;
      return v.length > FOLD_SCALARS ? <Fold n={v.length}>{body}</Fold> : body;
    }
    const flat = v.every((o) => o && typeof o === 'object' && !Array.isArray(o)
      && Object.values(o as object).every((x) => isScalar(x) || (Array.isArray(x) && x.every(isScalar))));
    const body = flat
      ? <ObjectTable list={v as Record<string, unknown>[]} items={items} />
      : <pre className="json">{JSON.stringify(v, null, 2)}</pre>;
    return v.length > FOLD_OBJECTS ? <Fold n={v.length}>{body}</Fold> : body;
  }
  if (typeof v === 'object') {
    const entries = Object.entries(v as Record<string, unknown>);
    if (entries.every(([, x]) => isScalar(x))) {
      return (
        <dl className="kv kv-inline">
          {entries.map(([k, x]) => [<dt key={k + ':k'}>{k.replace(/_/g, ' ')}</dt>, <dd key={k + ':v'}>{scalarText(x)}</dd>])}
        </dl>
      );
    }
    return <pre className="json">{JSON.stringify(v, null, 2)}</pre>;
  }
  if (typeof v === 'string') {
    if (p?.format === 'date-time' || p?.format === 'date') {
      const d = new Date(v);
      if (!Number.isNaN(d.getTime())) return <time dateTime={v} title={dtf.format(d) + ' (' + v + ')'}>{relative(d)}</time>;
    }
    const label = labelOf(p, v);
    if (label) return <span title={v}>{label}</span>;
    if (isIPSchema(p)) return <span className="mono"><IPLink ip={v} /></span>;
    if (p?.format === 'uri') return <span className="mono">{v}</span>;
    return <span>{v}</span>;
  }
  return <span>{String(v)}</span>;
}

// same reports whether two attribute values are equal as JSON.
export function same(a: unknown, b: unknown): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}
